// Package chain validates branches and tracks the best chain at a fixed PoW target.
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

// Change describes one accepted block and, when it wins, the active branch transition.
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
type Chain struct {
	blocks  map[ledger.Hash]record
	tip     ledger.Hash
	coins   ledger.Coins
	txIndex map[ledger.Hash]txLocation
}

func New() *Chain {
	g := ledger.Genesis()
	id := g.Header.Hash()
	return &Chain{blocks: map[ledger.Hash]record{id: {block: g}}, tip: id, coins: ledger.Coins{}, txIndex: make(map[ledger.Hash]txLocation)}
}
func (c *Chain) Tip() ledger.Block                       { return c.blocks[c.tip].block }
func (c *Chain) Coins() ledger.Coins                     { return maps.Clone(c.coins) }
func (c *Chain) Get(id ledger.Hash) (ledger.Block, bool) { r, ok := c.blocks[id]; return r.block, ok }

// Unspent iterates by value while the caller holds the node's read lock.
func (c *Chain) Unspent() iter.Seq2[ledger.Outpoint, ledger.Output] { return maps.All(c.coins) }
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

// branches lists blocks to undo newest first, then blocks to apply oldest first.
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

// Accept validates against the block's parent. A persistence failure leaves all in-memory state untouched.
// The node serializes calls. Equal-work branches keep the current tip.
func (c *Chain) Accept(b ledger.Block, persist func(Change) error) (Change, error) {
	return c.accept(b, persist, true)
}

// Replay restores a stored block. Local clock changes must not alter historical validation.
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
	// Every block has the same target, hence work is proportional to height.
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
