package node

import (
	"context"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
	"utxochain/internal/mining"
)

type CompareRequest struct {
	Address  string
	Capacity int
}

// Copy the tip and pool under one read lock. A reorg between two independent reads
// could pair transactions with the wrong UTXO set.
//
// 在同一次读锁内复制链头和交易池。分开读取时若发生重组，交易就可能与错误的 UTXO 集配对。
func (e *Engine) templateSnapshot() (ledger.Header, []mempool.Entry) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.chain.Tip().Header, e.pool.Entries()
}

// Compare releases the node lock before running either selector against the shared
// snapshot.
//
// Compare 取得同一份快照后就释放节点锁，再分别运行两种选择算法。
func (e *Engine) Compare(q CompareRequest) (mining.Comparison, error) {
	return e.compare(context.Background(), q)
}
func (e *Engine) compare(ctx context.Context, q CompareRequest) (mining.Comparison, error) {
	tip, entries := e.templateSnapshot()
	return mining.CompareContext(ctx, tip, entries, q.Address, q.Capacity)
}

// Compare requests both policy results in one call so a newly arrived transaction
// cannot skew the comparison.
//
// Compare 一次请求取回两种策略的结果，避免中途到达的新交易影响对比。
func (c Client) Compare(ctx context.Context, q CompareRequest) (v mining.Comparison, err error) {
	err = c.rpc.Request(ctx, "POST", "/api/compare", q, &v)
	return
}
