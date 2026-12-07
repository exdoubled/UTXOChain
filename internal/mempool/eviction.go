package mempool

import (
	"errors"
	"math/big"
	"utxochain/internal/ledger"
)

// makeRoom removes the lowest-feerate transaction with all of its descendants.
// The incoming transaction has already validated against the current UTXO view.
func (p *Pool) makeRoom(incoming ledger.Transaction, fee int64) error {
	type member struct {
		parents   []int
		size      int
		fee       int64
		protected bool
	}
	members := make([]member, len(p.order))
	positions := make(map[ledger.Hash]int, len(p.order))
	for i, id := range p.order {
		entry := p.entries[id]
		m := &members[i]
		m.size, m.fee = entry.Tx.Size(), entry.Fee
		for _, in := range entry.Tx.Inputs {
			if parent, ok := positions[in.Previous.TxID]; ok {
				m.parents = append(m.parents, parent)
			}
		}
		positions[id] = i
	}
	for _, in := range incoming.Inputs {
		if i, ok := positions[in.Previous.TxID]; ok {
			members[i].protected = true
		}
	}
	// All ancestors needed by the incoming transaction must survive.
	for i := len(members) - 1; i >= 0; i-- {
		if members[i].protected {
			for _, parent := range members[i].parents {
				members[parent].protected = true
			}
		}
	}

	var best []int
	var bestRate *big.Rat
	for root := range members {
		if members[root].protected {
			continue
		}
		removed := make([]bool, len(members))
		removed[root] = true
		group := make([]int, 0, 1)
		var totalFee, addend big.Int
		var size int64
		for i := root; i < len(members); i++ {
			m := members[i]
			for _, parent := range m.parents {
				if removed[parent] {
					removed[i] = true
					break
				}
			}
			if !removed[i] {
				continue
			}
			group = append(group, i)
			totalFee.Add(&totalFee, addend.SetInt64(m.fee))
			size += int64(m.size)
		}
		rate := new(big.Rat).SetFrac(&totalFee, big.NewInt(size))
		if bestRate != nil {
			switch rate.Cmp(bestRate) {
			case 1:
				continue
			case 0:
				// Preserve more entries on a tie, then use a stable block-independent ID.
				if len(group) > len(best) || (len(group) == len(best) && !ledger.LessHash(p.order[root], p.order[best[0]])) {
					continue
				}
			}
		}
		best, bestRate = group, rate
	}
	if bestRate == nil || big.NewRat(fee, int64(incoming.Size())).Cmp(bestRate) <= 0 {
		return errors.New("transaction pool full: feerate must exceed an evictable package")
	}

	// Undo children before parents, so intermediate outputs disappear again.
	for j := len(best) - 1; j >= 0; j-- {
		id := p.order[best[j]]
		tx := p.entries[id].Tx
		for i := range tx.Outputs {
			delete(p.available, ledger.Outpoint{TxID: id, Index: uint32(i)})
		}
		for _, in := range tx.Inputs {
			p.available[in.Previous] = p.spent[in.Previous]
			delete(p.spent, in.Previous)
		}
		delete(p.entries, id)
	}
	kept := p.order[:0]
	for _, id := range p.order {
		if _, ok := p.entries[id]; ok {
			kept = append(kept, id)
		}
	}
	p.order = kept
	return nil
}
