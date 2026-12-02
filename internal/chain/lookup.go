package chain

import "utxochain/internal/ledger"

// FindTx prefers a confirmation on the active branch. For a side-branch-only
// transaction it returns the lowest block hash to keep lookups deterministic.
func (c *Chain) FindTx(id ledger.Hash) (block ledger.Header, active, found bool) {
	contains := func(b ledger.Block) bool {
		for _, tx := range b.Transactions {
			if tx.ID() == id {
				return true
			}
		}
		return false
	}
	for h := c.tip; ; {
		b := c.blocks[h].block
		if contains(b) {
			return b.Header, true, true
		}
		if b.Header.Height == 0 {
			break
		}
		h = b.Header.Parent
	}
	for h, r := range c.blocks {
		if contains(r.block) && (!found || ledger.LessHash(h, block.Hash())) {
			block = r.block.Header
			found = true
		}
	}
	return
}
