// Package mempool maintains pending transactions and a spendable view including their outputs.
package mempool

import (
	"errors"
	"maps"
	"sort"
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
}

func New(confirmed ledger.Coins) *Pool {
	available := maps.Clone(confirmed)
	if available == nil {
		available = ledger.Coins{}
	}
	return &Pool{entries: map[ledger.Hash]Entry{}, available: available}
}
func (p *Pool) Available() ledger.Coins { return maps.Clone(p.available) }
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
	return &Pool{entries: maps.Clone(p.entries), order: append([]ledger.Hash(nil), p.order...), available: maps.Clone(p.available)}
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
	if len(p.entries) >= Capacity {
		return errors.New("transaction pool full")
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
	for len(pending) > 0 && next.Len() < Capacity {
		left := make([]ledger.Transaction, 0)
		before := next.Len()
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
		if next.Len() == before {
			break
		}
		pending = left
	}
	*p = *next
}

// IDs gives peers a deterministic list independent of message arrival order.
func (p *Pool) IDs() []ledger.Hash {
	ids := append([]ledger.Hash(nil), p.order...)
	sort.Slice(ids, func(i, j int) bool { return ledger.LessHash(ids[i], ids[j]) })
	return ids
}
func (p *Pool) Get(id ledger.Hash) (ledger.Transaction, bool) {
	e, ok := p.entries[id]
	return e.Tx.Clone(), ok
}
