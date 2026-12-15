package tests

import (
	"fmt"
	"github.com/btcsuite/btcd/btcec/v2"
	"reflect"
	"testing"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
	"utxochain/internal/mining"
)

type compareFixture struct {
	address string
	entries []mempool.Entry
	cap     int
}

func comparisonFixture(t testing.TB, scenario string) compareFixture {
	t.Helper()
	k, _ := btcec.PrivKeyFromBytes([]byte{1})
	public := k.PubKey().SerializeCompressed()
	addr := ledger.Address(public)
	var coins = ledger.Coins{}
	var seed []ledger.Outpoint
	for i := range 4 {
		p := ledger.Outpoint{TxID: ledger.Digest([]byte(fmt.Sprint(i)))}
		coins[p] = ledger.Output{Address: addr, Amount: 1000}
		seed = append(seed, p)
	}
	pool := mempool.New(coins)
	add := func(point ledger.Outpoint, values ...int64) ledger.Transaction {
		tx := ledger.Transaction{Inputs: []ledger.Input{{Previous: point, PublicKey: public}}}
		for _, v := range values {
			tx.Outputs = append(tx.Outputs, ledger.Output{Address: addr, Amount: v})
		}
		tx.Sign(k)
		if err := pool.Add(tx); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	out := func(tx ledger.Transaction, index uint32) ledger.Outpoint {
		return ledger.Outpoint{TxID: tx.ID(), Index: index}
	}
	selected := []ledger.Transaction{ledger.Reward(1, addr, ledger.Subsidy)}
	switch scenario {
	case "shared":
		p := add(seed[0], 500, 499)
		a := add(out(p, 0), 490)
		b := add(out(p, 1), 489)
		for _, point := range seed[1:] {
			add(point, 994)
		}
		selected = append(selected, p, a, b)
	case "mixed":
		p := add(seed[0], 999)
		child := add(out(p, 0), 986)
		q := add(seed[1], 997)
		add(out(q, 0), 994)
		single := add(seed[2], 992)
		selected = append(selected, p, child, single)
	case "large":
		point := seed[0]
		value := int64(1000)
		for i := 1; i <= 9; i++ {
			value -= int64(i)
			tx := add(point, value)
			if i <= 5 {
				selected = append(selected, tx)
			}
			point = out(tx, 0)
		}
	default:
		t.Fatal("unknown scenario")
	}
	return compareFixture{addr, pool.Entries(), (ledger.Block{Transactions: selected}).Size()}
}

// TestPolicyComparison checks that both previews match block construction on the
// same inputs, with both tight and generous capacities.
//
// TestPolicyComparison 分别在容量紧张和充足时，
// 检查两种策略的预览是否与相同输入下的实际组块结果一致。
func TestPolicyComparison(t *testing.T) {
	for _, tl := range []struct {
		name   string
		fees   [2]int64
		groups int
	}{{"shared", [2]int64{18, 21}, 4}, {"mixed", [2]int64{22, 22}, 3}, {"large", [2]int64{15, 15}, 1}} {
		t.Run(tl.name, func(t *testing.T) {
			f := comparisonFixture(t, tl.name)
			tip := ledger.Genesis().Header
			for _, cap := range []int{f.cap, ledger.MaxBlockBytes} {
				c, err := mining.Compare(tip, f.entries, f.address, cap)
				if err != nil {
					t.Fatal(err)
				}
				if c.Capacity != cap || c.Tip != tip.Hash() || len(c.Clusters) != tl.groups {
					t.Fatal(c)
				}
				for _, group := range c.Clusters {
					fallback := group.Method == "ancestor-fallback"
					if fallback != (len(group.Transactions) > 8) {
						t.Fatal(group)
					}
				}
				for i, preview := range []mining.Preview{c.Ancestor, c.Cluster} {
					_, want, err := mining.Build(tip, f.entries, f.address, preview.Policy, cap)
					if err != nil || !reflect.DeepEqual(want, preview) || preview.Bytes > cap {
						t.Fatal(want, preview, err)
					}
					if cap == f.cap && preview.Fees != tl.fees[i] {
						t.Fatal(preview)
					}
				}
				t.Logf("capacity=%d  ancestor=%d fees/%d bytes  cluster=%d fees/%d bytes", cap, c.Ancestor.Fees, c.Ancestor.Bytes, c.Cluster.Fees, c.Cluster.Bytes)
			}
		})
	}
}

// BenchmarkPolicySelection prepares the signed inputs before timing so each
// iteration measures candidate construction.
//
// BenchmarkPolicySelection 在计时前准备好签名交易，使每轮计时只覆盖候选块构造。
func BenchmarkPolicySelection(b *testing.B) {
	for _, scenario := range []string{"shared", "mixed", "large"} {
		f := comparisonFixture(b, scenario)
		for _, policy := range []string{"ancestor", "cluster"} {
			b.Run(scenario+"/"+policy, func(b *testing.B) {
				for b.Loop() {
					_, preview, err := mining.Build(ledger.Genesis().Header, f.entries, f.address, policy, f.cap)
					if err != nil {
						b.Fatal(err)
					}
					b.ReportMetric(float64(preview.Fees), "fee/block")
				}
			})
		}
	}
}
