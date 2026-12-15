package tests

import (
	"context"
	"errors"
	"github.com/btcsuite/btcd/btcec/v2"
	"sync/atomic"
	"testing"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
	"utxochain/internal/mining"
)

// BenchmarkFullLine uses a full pool with one long dependency chain to expose the
// cost of repeatedly visiting shared ancestors.
//
// BenchmarkFullLine 用一条长依赖链填满交易池，测量反复遍历共同祖先带来的开销。
func BenchmarkFullLine(b *testing.B) {
	k, _ := btcec.PrivKeyFromBytes([]byte{4})
	pub := k.PubKey().SerializeCompressed()
	owner := ledger.Address(pub)
	p := ledger.Outpoint{TxID: ledger.Digest([]byte("0"))}
	coins := ledger.Coins{p: ledger.Output{Address: owner, Amount: 50}}
	pool := mempool.New(coins)
	for range 256 {
		tx := ledger.Transaction{Inputs: []ledger.Input{{Previous: p, PublicKey: pub}}, Outputs: []ledger.Output{{Address: owner, Amount: 50}}}
		tx.Sign(k)
		if err := pool.Add(tx); err != nil {
			b.Fatal(err)
		}
		p = ledger.Outpoint{TxID: tx.ID()}
	}
	entries := pool.Entries()
	tip := ledger.Genesis().Header
	b.ReportAllocs()
	for b.Loop() {
		c, err := mining.Compare(tip, entries, owner, ledger.MaxBlockBytes)
		if err != nil || len(c.Selected.Transactions) != 239 || len(c.Ancestor.Transactions) != 239 || c.Selected.Fees != 0 {
			b.Fatal(err, c.Selected)
		}
	}
}

// Count context checks instead of sleeping so cancellation can interrupt selection
// at reproducible points.
//
// 按上下文检查次数触发取消，避免依赖休眠时长，使打包过程的中断位置可以复现。
type cancelAfter struct {
	context.Context
	calls  atomic.Int32
	cancel context.CancelFunc
	limit  int32
}

func (c *cancelAfter) Err() error {
	if c.calls.Add(1) >= c.limit {
		c.cancel()
	}
	return c.Context.Err()
}

// TestSelectionCancellation checks that both selectors, comparison and preview all
// propagate cancellation to their caller.
//
// TestSelectionCancellation 验证两种打包策略、策略比较和预览都能把取消结果传给调用方。
func TestSelectionCancellation(t *testing.T) {
	f := comparisonFixture(t, "shared")
	tip := ledger.Genesis().Header
	for _, limit := range []int32{1, 3, 15, 16} {
		for _, mode := range []string{"ancestor", "cluster", "compare", "preview"} {
			ctx, cancel := context.WithCancel(t.Context())
			c := &cancelAfter{Context: ctx, limit: limit, cancel: cancel}
			var err error
			if mode == "preview" {
				_, err = mining.PreviewContext(c, tip, f.entries, f.address, "cluster", f.cap)
			} else if mode == "compare" {
				_, err = mining.CompareContext(c, tip, f.entries, f.address, f.cap)
			} else {
				_, _, err = mining.BuildContext(c, tip, f.entries, f.address, mode, f.cap)
			}
			cancel()
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel at check %d, %s: %v", limit, mode, err)
			}
		}
	}
}
