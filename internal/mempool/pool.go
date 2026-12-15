// Package mempool tracks pending transactions and the outputs available after
// applying them.
//
// mempool 包管理待确认交易，以及执行这些交易后仍可花费的输出。
package mempool

import (
	"errors"
	"iter"
	"maps"
	"slices"
	"utxochain/internal/ledger"
)

// Capacity bounds the number of pending transactions. Block capacity uses encoded
// bytes instead.
//
// Capacity 限制待确认交易的笔数。区块容量则按编码后的字节数计算。
const Capacity = 256

var ErrKnown = errors.New("transaction already in pool")

type Entry struct {
	Tx  ledger.Transaction
	Fee int64
}

// Pool keeps parents before their children in admission order. Miners rely on that
// order to build ancestor sets in one pass, and peers use it to replay pending
// spends.
//
// Pool 保证父交易比子交易先入池。矿工据此一次遍历就能构建祖先集合，
// 邻居也可以按此顺序重放待确认交易。
type Pool struct {
	entries   map[ledger.Hash]Entry
	order     []ledger.Hash
	available ledger.Coins
	// Eviction needs the full previous output to restore its owner and amount.
	// 驱逐交易时需要恢复输入的归属和金额，因此保留被花费的完整输出。
	spent ledger.Coins
}

func New(confirmed ledger.Coins) *Pool {
	available := maps.Clone(confirmed)
	if available == nil {
		available = ledger.Coins{}
	}
	return &Pool{entries: map[ledger.Hash]Entry{}, available: available, spent: ledger.Coins{}}
}
func (p *Pool) Available() ledger.Coins { return maps.Clone(p.available) }

// Spendable includes unconfirmed change. Hold the node's read lock until iteration
// finishes.
//
// Spendable 包含尚未确认的找零。遍历结束前必须一直持有节点读锁。
func (p *Pool) Spendable() iter.Seq2[ledger.Outpoint, ledger.Output] { return maps.All(p.available) }

// Entries copies each transaction so mining can safely continue after the node
// releases its read lock.
//
// Entries 复制每笔交易，节点释放读锁后，矿工仍可独立使用这份快照。
func (p *Pool) Entries() []Entry {
	entries := make([]Entry, 0, len(p.order))
	for _, id := range p.order {
		e := p.entries[id]
		e.Tx = e.Tx.Clone()
		entries = append(entries, e)
	}
	return entries
}
func (p *Pool) Len() int { return len(p.entries) }

// Clone shares the transaction slices inside each entry. Keep admitted transactions
// immutable so discarding a failed update leaves the original pool intact.
//
// Clone 共享条目内部的交易切片。已入池交易必须保持只读，
// 才能在更新失败时丢弃副本而不影响原池。
func (p *Pool) Clone() *Pool {
	return &Pool{entries: maps.Clone(p.entries), order: slices.Clone(p.order), available: maps.Clone(p.available), spent: maps.Clone(p.spent)}
}
func (p *Pool) Transactions() []ledger.Transaction {
	items := make([]ledger.Transaction, 0, len(p.order))
	for _, id := range p.order {
		items = append(items, p.entries[id].Tx.Clone())
	}
	return items
}

// Add checks the current spendable view before making room. An invalid transaction
// must never evict a valid one.
//
// Add 先按当前可用输出校验交易，再考虑腾出空间，防止无效交易挤掉有效交易。
func (p *Pool) Add(tx ledger.Transaction) error {
	id := tx.ID()
	if _, ok := p.entries[id]; ok {
		return ErrKnown
	}
	fee, err := tx.Fee(p.available)
	if err != nil {
		return err
	}
	minimum := ledger.Block{Transactions: []ledger.Transaction{
		ledger.Reward(1, tx.Outputs[0].Address, ledger.Subsidy), tx,
	}}
	if minimum.Size() > ledger.MaxBlockBytes {
		return errors.New("transaction exceeds available block capacity")
	}
	if len(p.entries) >= Capacity {
		if err := p.makeRoom(tx, fee); err != nil {
			return err
		}
	}
	for _, input := range tx.Inputs {
		p.spent[input.Previous] = p.available[input.Previous]
	}
	p.entries[id] = Entry{tx.Clone(), fee}
	p.order = append(p.order, id)
	tx.Apply(p.available)
	return nil
}

// Rebuild rechecks pending spends against the new tip. Disconnected blocks arrive
// newest first, so walk them backwards to restore parents before children. Detached
// rewards cannot reenter the pool.
//
// Rebuild 按新链头重新校验待确认交易。断开的区块按从新到旧排列，
// 反向遍历才能先恢复父交易。旧分支的奖励交易不得重新入池。
func (p *Pool) Rebuild(coins ledger.Coins, disconnected, connected []ledger.Block) {
	confirmed := map[ledger.Hash]bool{}
	for _, b := range connected {
		for _, tx := range b.Transactions {
			confirmed[tx.ID()] = true
		}
	}
	var pending []ledger.Transaction
	for i := len(disconnected) - 1; i >= 0; i-- {
		pending = append(pending, disconnected[i].Transactions[1:]...)
	}
	for _, entry := range p.Entries() {
		pending = append(pending, entry.Tx)
	}
	next := New(coins)
	for len(pending) > 0 {
		left := make([]ledger.Transaction, 0)
		for _, tx := range pending {
			id := tx.ID()
			if confirmed[id] {
				continue
			}
			if _, ok := next.entries[id]; ok {
				continue
			}
			if err := next.Add(tx); err != nil {
				left = append(left, tx)
			}
		}
		// A later admission may supply a missing input. A pass with no progress
		// leaves no new inputs to try.
		// 后续入池的交易可能补上缺失的输入。整轮都没有进展时，再试也不会得到新输入。
		if len(left) == len(pending) {
			break
		}
		pending = left
	}
	*p = *next
}

// IDs snapshots admission order so peers receive parents before children.
//
// IDs 按入池顺序返回交易编号快照，保证邻居先收到父交易。
func (p *Pool) IDs() []ledger.Hash {
	return slices.Clone(p.order)
}
func (p *Pool) Get(id ledger.Hash) (ledger.Transaction, bool) {
	e, ok := p.entries[id]
	return e.Tx.Clone(), ok
}
