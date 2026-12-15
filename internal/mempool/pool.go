// Package mempool maintains pending transactions and a spendable view including their outputs.
package mempool

import (
	"errors"
	"iter"
	"maps"
	"slices"
	"utxochain/internal/ledger"
)

const Capacity = 256

var ErrKnown = errors.New("transaction already in pool")

type Entry struct {
	Tx  ledger.Transaction
	Fee int64
}
type Pool struct {
	entries   map[ledger.Hash]Entry
	order     []ledger.Hash
	available ledger.Coins
	spent     ledger.Coins // inputs consumed by current entries, restored on eviction
}

func New(confirmed ledger.Coins) *Pool {
	available := maps.Clone(confirmed)
	if available == nil {
		available = ledger.Coins{}
	}
	return &Pool{entries: map[ledger.Hash]Entry{}, available: available, spent: ledger.Coins{}}
}
func (p *Pool) Available() ledger.Coins { return maps.Clone(p.available) }

// Spendable includes unconfirmed change. Iterate under the node's read lock.
func (p *Pool) Spendable() iter.Seq2[ledger.Outpoint, ledger.Output] { return maps.All(p.available) }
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

// Rebuild considers disconnected transactions in chain order before existing children.
// Repeated passes also handle candidate sets received in arbitrary order.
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
		if len(left) == len(pending) {
			break
		}
		pending = left
	}
	*p = *next
}

// IDs snapshots admission order so peers receive parents before their children.
func (p *Pool) IDs() []ledger.Hash {
	return slices.Clone(p.order)
}
func (p *Pool) Get(id ledger.Hash) (ledger.Transaction, bool) {
	e, ok := p.entries[id]
	return e.Tx.Clone(), ok
}
