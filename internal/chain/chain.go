// Package chain validates branches and tracks the active chain at a fixed PoW
// target.
//
// chain 包在固定的工作量证明难度下验证各条分支并维护主链。
package chain

import (
	"errors"
	"iter"
	"maps"
	"slices"
	"time"
	"utxochain/internal/ledger"
)

type Entry struct {
	Point  ledger.Outpoint
	Output ledger.Output
}

// Delta records the net change between two UTXO sets. Outputs created and spent
// within one block disappear from both sides.
//
// Delta 记录两个 UTXO 集的净变化。同一区块内创建后又被花掉的输出不会出现在差量中。
type Delta struct{ Spent, Created []Entry }

func difference(before, after ledger.Coins) Delta {
	var d Delta
	for k, v := range before {
		if w, ok := after[k]; !ok || v != w {
			d.Spent = append(d.Spent, Entry{k, v})
		}
	}
	for k, v := range after {
		if w, ok := before[k]; !ok || v != w {
			d.Created = append(d.Created, Entry{k, v})
		}
	}
	return d
}
func apply(coins ledger.Coins, remove, add []Entry) {
	for _, e := range remove {
		delete(coins, e.Point)
	}
	for _, e := range add {
		coins[e.Point] = e.Output
	}
}

// Change describes an accepted block. Delta measures the change from its parent.
// ActiveDelta covers the entire switch from the old tip to the new one and stays
// empty for a side block.
//
// Change 描述一次区块接收结果。Delta 以该块的父块为起点。
// ActiveDelta 覆盖从旧链头到新链头的全部变化，接收未胜出的侧链块时为空。
type Change struct {
	Block                   ledger.Block
	Delta                   Delta
	Disconnected, Connected []ledger.Block
	ActiveDelta             Delta
}
type record struct {
	block ledger.Block
	delta Delta
}

// Chain retains validated side branches but keeps a live UTXO set only for the
// active tip. Callers must synchronize access and treat stored blocks as immutable.
//
// Chain 保留已验证的侧链，只为当前主链维护一份可直接使用的 UTXO 集。
// 调用方负责并发同步，不得修改已存储的区块。
type Chain struct {
	blocks  map[ledger.Hash]record
	tip     ledger.Hash
	coins   ledger.Coins
	txIndex map[ledger.Hash]txLocation
}

// New starts at the shared genesis block with no spendable outputs.
//
// New 从所有节点共用的创世块开始，初始可用输出为空。
func New() *Chain {
	g := ledger.Genesis()
	id := g.Header.Hash()
	return &Chain{blocks: map[ledger.Hash]record{id: {block: g}}, tip: id, coins: ledger.Coins{}, txIndex: make(map[ledger.Hash]txLocation)}
}
func (c *Chain) Tip() ledger.Block                       { return c.blocks[c.tip].block }
func (c *Chain) Coins() ledger.Coins                     { return maps.Clone(c.coins) }
func (c *Chain) Get(id ledger.Hash) (ledger.Block, bool) { r, ok := c.blocks[id]; return r.block, ok }

// Unspent iterates over the live UTXO set. Hold the node's read lock for the entire
// iteration.
//
// Unspent 直接遍历当前 UTXO 集。调用方在整个遍历期间都要持有节点读锁。
func (c *Chain) Unspent() iter.Seq2[ledger.Outpoint, ledger.Output] { return maps.All(c.coins) }

// Path returns hashes from genesis through tip, or nil if the branch is unknown.
//
// Path 按从创世块到指定链头的顺序返回区块哈希。找不到该分支时返回 nil。
func (c *Chain) Path(tip ledger.Hash) []ledger.Hash {
	var path []ledger.Hash
	for {
		r, ok := c.blocks[tip]
		if !ok {
			return nil
		}
		path = append(path, tip)
		if r.block.Header.Height == 0 {
			break
		}
		tip = r.block.Header.Parent
	}
	slices.Reverse(path)
	return path
}

// Undo children before their parents, then apply the replacement branch in the
// opposite order so each spend sees its input.
//
// 先撤销子块，再撤销父块。接入新分支时顺序相反，保证每笔交易执行时都能找到所依赖的输入。
func (c *Chain) branches(to ledger.Hash) (undo, redo []ledger.Block) {
	a, b := c.Tip(), c.blocks[to].block
	for a.Header.Height > b.Header.Height {
		undo = append(undo, a)
		a = c.blocks[a.Header.Parent].block
	}
	for b.Header.Height > a.Header.Height {
		redo = append(redo, b)
		b = c.blocks[b.Header.Parent].block
	}
	for a.Header.Hash() != b.Header.Hash() {
		undo = append(undo, a)
		redo = append(redo, b)
		a = c.blocks[a.Header.Parent].block
		b = c.blocks[b.Header.Parent].block
	}
	slices.Reverse(redo)
	return
}

var ErrParent = errors.New("unknown parent")
var ErrKnown = errors.New("known block")

// Accept validates a block against its parent. The persistence callback sees the old
// tip. If it fails, the chain and its indexes remain unchanged. Equal work keeps the
// current tip.
//
// Accept 依据父块状态验证新区块。持久化回调执行时仍可读到旧链头，
// 回调失败则链和索引都保持原状。累计工作量相等时保留原链头。
func (c *Chain) Accept(b ledger.Block, persist func(Change) error) (Change, error) {
	return c.accept(b, persist, true)
}

// Replay skips the local clock check so a clock rollback cannot prevent reopening
// the chain. Parent and child timestamps must still be ordered.
//
// Replay 跳过本机时钟检查，避免时钟回拨导致历史账本无法重新打开。子块时间仍不得早于父块。
func (c *Chain) Replay(b ledger.Block) (Change, error) {
	return c.accept(b, nil, false)
}

func (c *Chain) accept(b ledger.Block, persist func(Change) error, checkWallClock bool) (Change, error) {
	var change Change
	id := b.Header.Hash()
	if _, ok := c.blocks[id]; ok {
		return change, ErrKnown
	}
	if checkWallClock {
		if err := b.Header.CheckFutureTime(time.Now()); err != nil {
			return change, err
		}
	}
	parent, ok := c.blocks[b.Header.Parent]
	if !ok {
		return change, ErrParent
	}
	undo, redo := c.branches(b.Header.Parent)
	before := c.coins
	if len(undo)+len(redo) > 0 {
		before = maps.Clone(before)
		for _, block := range undo {
			d := c.blocks[block.Header.Hash()].delta
			apply(before, d.Created, d.Spent)
		}
		for _, block := range redo {
			d := c.blocks[block.Header.Hash()].delta
			apply(before, d.Spent, d.Created)
		}
	}
	after, err := b.Validate(parent.block.Header, before)
	if err != nil {
		return change, err
	}
	change = Change{Block: b, Delta: difference(before, after)}
	// Height measures cumulative work only because every block has the same target.
	// 所有区块的难度目标相同，因此可以用高度比较累计工作量。
	wins := b.Header.Height > c.Tip().Header.Height
	if wins {
		change.Disconnected = undo
		change.Connected = append(redo, b)
		change.ActiveDelta = difference(c.coins, after)
	}
	if persist != nil {
		if err = persist(change); err != nil {
			return Change{}, err
		}
	}
	c.blocks[id] = record{b, change.Delta}
	c.indexChange(id, change)
	if wins {
		c.tip = id
		c.coins = after
	}
	return change, nil
}
