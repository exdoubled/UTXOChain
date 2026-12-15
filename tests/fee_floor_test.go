package tests

import (
	"context"
	"github.com/btcsuite/btcd/btcec/v2"
	"reflect"
	"testing"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
	"utxochain/internal/mining"
)

// TestClusterFeeFloor crosses the exact-search limit by one transaction. The raw
// cluster result may lose fees, but the default block and reward must reflect the
// better policy.
//
// TestClusterFeeFloor 只增加一笔交易就越过精确枚举上限。分簇策略的原始收益可能下降，
// 但默认区块与奖励必须采用收益更高的方案。
func TestClusterFeeFloor(t *testing.T) {
	k, _ := btcec.PrivKeyFromBytes([]byte{23})
	pub := k.PubKey().SerializeCompressed()
	a := ledger.Address(pub)
	left := ledger.Outpoint{TxID: ledger.Digest([]byte("left"))}
	right := ledger.Outpoint{TxID: ledger.Digest([]byte("right"))}
	coins := ledger.Coins{left: {Address: a, Amount: 50}, right: {Address: a, Amount: 50}}
	pool := mempool.New(coins)
	add := func(prev ledger.Outpoint, vals ...int64) ledger.Transaction {
		tx := ledger.Transaction{Inputs: []ledger.Input{{Previous: prev, PublicKey: pub}}}
		for _, value := range vals {
			tx.Outputs = append(tx.Outputs, ledger.Output{Address: a, Amount: value})
		}
		tx.Sign(k)
		if err := pool.Add(tx); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	first := add(left, 45)
	head := add(ledger.Outpoint{TxID: first.ID()}, 33)
	for i := 2; i <= 7; i++ {
		head = add(ledger.Outpoint{TxID: head.ID()}, int64(34-i))
	}
	single := add(right, 20, 10)
	tip := ledger.Genesis().Header
	for _, size := range []int{8, 9} {
		if size == 9 {
			add(ledger.Outpoint{TxID: head.ID()}, 26)
		}
		entries := pool.Entries()
		for _, limit := range []int{900, 550, 1200, 1460, 4096, ledger.MaxBlockBytes} {
			c, err := mining.Compare(tip, entries, a, limit)
			if err != nil {
				t.Fatal(err)
			}
			block, selected, err := mining.Build(tip, entries, a, "cluster", limit)
			if err != nil {
				t.Fatal(err)
			}
			baseline, original, err := mining.Build(tip, entries, a, "ancestor", limit)
			if err != nil || !reflect.DeepEqual(original, c.Ancestor) {
				t.Fatal(original, err)
			}
			if limit == 900 {
				if c.Ancestor.Fees != 25 || c.Cluster.Fees != map[int]int64{8: 25, 9: 20}[size] {
					t.Fatal(c)
				}
				if selected.Fees != 25 || !reflect.DeepEqual(selected.Transactions, []ledger.Hash{first.ID(), single.ID()}) {
					t.Fatalf("%d transactions: expected 25, got %+v", size, selected)
				}
				if baseline.Transactions[0].Outputs[0].Amount != 75 {
					t.Fatal("wrong ancestor reward")
				}
			}
			winner := c.Cluster
			if c.Ancestor.Fees > winner.Fees {
				winner = c.Ancestor
			}
			if !reflect.DeepEqual(winner, c.Selected) || !reflect.DeepEqual(winner, selected) || selected.Bytes > limit || block.Transactions[0].Outputs[0].Amount != ledger.Subsidy+winner.Fees {
				t.Fatal(c, selected)
			}
			if err := ledger.Mine(context.Background(), &block); err != nil {
				t.Fatal(err)
			}
			if _, err := block.Validate(tip, coins); err != nil {
				t.Fatal(err)
			}
		}
	}
}
