package mempool

import (
	"errors"
	"math/big"
	"utxochain/internal/ledger"
)

// makeRoom compares each candidate together with all its descendants. Removing a
// parent would also invalidate every spend that depends on it.
//
// makeRoom 把候选交易与全部后代作为一组比较费率。
// 移除父交易会让所有依赖它的后续花费失去输入。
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
	// Walk backwards so protection reaches every ancestor in one pass. The incoming
	// transaction has already been checked against these outputs.
	// 按入池顺序反向遍历，一趟就能标记所有需要保留的祖先。新交易已基于这些输出通过校验。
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
				// On equal rates, evict fewer entries. The root ID breaks any
				// remaining tie consistently across pool rebuilds.
				// 费率相同时，优先选择需要移除的交易较少的一组。若仍相同，
				// 按根交易编号决定，保证重建前后选择一致。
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

	// Undo children first. Restoring a child input after removing its parent would
	// leave a spendable output with no producer.
	// 先撤销子交易。如果先移除父交易，再恢复子交易的输入，
	// 池中就会留下来源已经消失的可用输出。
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
