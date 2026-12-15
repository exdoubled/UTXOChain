package chain

import "utxochain/internal/ledger"

type txLocation struct {
	lowest ledger.Hash
	// Keep active confirmations in height order so a reorg can remove them from the
	// end.
	// 主链确认记录按高度升序存放，重组时可以从末尾依次移除。
	active []ledger.Hash
}

// indexChange runs after persistence succeeds and during replay. Remove old
// confirmations first because a transaction may appear on both branches.
//
// indexChange 在持久化成功后以及重放时更新索引。同一笔交易可能同时出现在两条分支上，
// 因此要先移除旧分支的确认记录。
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

// FindTx prefers the latest active confirmation. If only side branches contain the
// transaction, the smallest block hash breaks the tie deterministically.
//
// FindTx 优先返回最近一次主链确认。交易只出现在侧链时，选取哈希最小的区块，
// 保证查询结果稳定。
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
