package tests

import (
	"context"
	"fmt"
	"github.com/btcsuite/btcd/btcec/v2"
	"math"
	"testing"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
	"utxochain/internal/mining"
)

// TestSharedParent gives both policies room for the entire family. Sharing the
// parent's cost should make the two children worth more together.
//
// TestSharedParent 给两种策略相同的容量，恰好容纳整组父子交易。
// 两笔子交易共同分摊父交易的空间成本，合并打包收益更高。
func TestSharedParent(t *testing.T) {
	key, _ := btcec.NewPrivateKey()
	pub := key.PubKey().SerializeCompressed()
	a := ledger.Address(pub)
	var points []ledger.Outpoint
	coins := ledger.Coins{}
	for i := 0; i < 4; i++ {
		p := ledger.Outpoint{TxID: ledger.Digest([]byte(fmt.Sprint(i)))}
		points = append(points, p)
		coins[p] = ledger.Output{Address: a, Amount: 100}
	}
	makeTx := func(p ledger.Outpoint, values ...int64) ledger.Transaction {
		tx := ledger.Transaction{Inputs: []ledger.Input{{Previous: p, PublicKey: pub}}}
		for _, v := range values {
			tx.Outputs = append(tx.Outputs, ledger.Output{Address: a, Amount: v})
		}
		tx.Sign(key)
		return tx
	}
	parent := makeTx(points[0], 50, 49)
	c1 := makeTx(ledger.Outpoint{TxID: parent.ID()}, 40)
	c2 := makeTx(ledger.Outpoint{TxID: parent.ID(), Index: 1}, 39)
	pool := mempool.New(coins)
	for _, tx := range []ledger.Transaction{parent, c1, c2, makeTx(points[1], 94), makeTx(points[2], 94), makeTx(points[3], 94)} {
		if err := pool.Add(tx); err != nil {
			t.Fatal(err)
		}
	}
	g := ledger.Genesis()
	cap := (ledger.Block{Transactions: []ledger.Transaction{ledger.Reward(1, a, 71), parent, c1, c2}}).Size()
	for policy, fee := range map[string]int64{"ancestor": 18, "cluster": 21} {
		b, info, err := mining.Build(g.Header, pool.Entries(), a, policy, cap)
		if err != nil || info.Fees != fee || info.Bytes > cap {
			t.Fatal(policy, info, err)
		}
		if err = ledger.Mine(context.Background(), &b); err != nil {
			t.Fatal(err)
		}
		if _, err = b.Validate(g.Header, coins); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := mining.Build(g.Header, pool.Entries(), a, "cluster", math.MinInt); err == nil {
		t.Fatal("bad capacity")
	}
}
