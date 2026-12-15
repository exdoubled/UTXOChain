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

func (e *Engine) templateSnapshot() (ledger.Header, []mempool.Entry) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.chain.Tip().Header, e.pool.Entries()
}

func (e *Engine) Compare(q CompareRequest) (mining.Comparison, error) {
	return e.compare(context.Background(), q)
}
func (e *Engine) compare(ctx context.Context, q CompareRequest) (mining.Comparison, error) {
	tip, entries := e.templateSnapshot()
	return mining.CompareContext(ctx, tip, entries, q.Address, q.Capacity)
}

func (c Client) Compare(ctx context.Context, q CompareRequest) (v mining.Comparison, err error) {
	err = c.rpc.Request(ctx, "POST", "/api/compare", q, &v)
	return
}
