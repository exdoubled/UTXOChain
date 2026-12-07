package chain

import "utxochain/internal/ledger"

type txLocation struct {
	lowest ledger.Hash
	active []ledger.Hash // oldest to newest
}

// indexChange runs only after successful persistence, also during startup replay.
func (c *Chain) indexChange(id ledger.Hash, change Change) {
	for _, tx := range change.Block.Transactions {
		key := tx.ID()
		loc, seen := c.txIndex[key]
		if !seen || ledger.LessHash(id, loc.lowest) {
			loc.lowest = id
			c.txIndex[key] = loc
		}
	}
	for _, block := range change.Disconnected {
		for _, tx := range block.Transactions {
			key := tx.ID()
			loc := c.txIndex[key]
			loc.active = loc.active[:len(loc.active)-1]
			c.txIndex[key] = loc
		}
	}
	for _, block := range change.Connected {
		blockID := block.Header.Hash()
		for _, tx := range block.Transactions {
			key := tx.ID()
			loc := c.txIndex[key]
			loc.active = append(loc.active, blockID)
			c.txIndex[key] = loc
		}
	}
}

// FindTx prefers the latest active confirmation, then the lowest known block hash.
func (c *Chain) FindTx(id ledger.Hash) (block ledger.Header, active, found bool) {
	loc, ok := c.txIndex[id]
	if !ok {
		return ledger.Header{}, false, false
	}
	if n := len(loc.active); n != 0 {
		return c.blocks[loc.active[n-1]].block.Header, true, true
	}
	return c.blocks[loc.lowest].block.Header, false, true
}
