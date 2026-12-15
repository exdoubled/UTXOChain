package tests

import (
	"context"
	"github.com/btcsuite/btcd/btcec/v2"
	"sync"
	"testing"
	"time"
	"utxochain/internal/ledger"
	"utxochain/internal/node"
	"utxochain/internal/wallet"
)

// TestConcurrentAdmissionMiningAndReads permits different interleavings. An accepted
// payment must remain pending or confirmed regardless of which block arrives first.
//
// TestConcurrentAdmissionMiningAndReads 允许并发任务以不同顺序执行。无论哪个区块先到，
// 已接收的付款都必须仍在池内或已经确认。
func TestConcurrentAdmissionMiningAndReads(t *testing.T) {
	dir := t.TempDir()
	e, err := node.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	k, _ := btcec.NewPrivateKey()
	other, _ := btcec.NewPrivateKey()
	from := ledger.Address(k.PubKey().SerializeCompressed())
	to := ledger.Address(other.PubKey().SerializeCompressed())
	g := ledger.Genesis()
	funded := rewardBlock(t, g, from, g.Header.Timestamp+1)
	if err = e.AcceptBlock(funded); err != nil {
		t.Fatal(err)
	}
	funds, err := e.Funds(from)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := wallet.Pay(k, funds.Available, to, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	rival := rewardBlock(t, funded, from, funded.Header.Timestamp+1)
	q := node.MineRequest{Address: from, Policy: "cluster", Capacity: ledger.MaxBlockBytes}
	start := make(chan struct{})
	var wg sync.WaitGroup
	launch := func(f func()) { wg.Add(1); go func() { defer wg.Done(); <-start; f() }() }
	launch(func() {
		if err := e.AcceptTx(tx); err != nil {
			t.Error(err)
		}
	})
	launch(func() {
		if err := e.AcceptBlock(rival); err != nil {
			t.Error(err)
		}
	})
	launch(func() {
		if err := e.StartMine(q); err != nil {
			t.Error(err)
		}
	})
	for range 4 {
		launch(func() {
			for range 20 {
				st := e.Status()
				if _, ok := e.Block(st.Tip); !ok {
					t.Error("missing published tip")
				}
				if _, err := e.Funds(to); err != nil {
					t.Error(err)
				}
				e.TransactionStatus(tx.ID())
				if _, err := e.Inventory([]ledger.Hash{g.Header.Hash()}); err != nil {
					t.Error(err)
				}
				if _, err := e.Preview(q); err != nil {
					t.Error(err)
				}
			}
		})
	}
	close(start)
	wg.Wait()
	deadline := time.Now().Add(10 * time.Second)
	for e.Status().Mining {
		if time.Now().After(deadline) {
			t.Fatal("miner did not settle")
		}
		time.Sleep(time.Millisecond)
	}
	// Force a common winning branch so balances and restart behavior can be checked
	// independently of the goroutine schedule.
	// 构造确定胜出的分支，使余额与重启恢复的检查不依赖协程调度顺序。
	if state := e.TransactionStatus(tx.ID()).State; state != "pending" && state != "confirmed" {
		t.Fatal("accepted payment disappeared during concurrent updates", state)
	}
	if failure := e.Status().LastMiningError; failure != "" {
		t.Fatal("concurrent mining failed", failure)
	}
	third := rewardBlock(t, rival, from, rival.Header.Timestamp+1)
	third.Transactions[0] = ledger.Reward(3, from, ledger.Subsidy+1)
	third.Transactions = append(third.Transactions, tx)
	third.Header.MerkleRoot = ledger.MerkleRoot(third.Transactions)
	if err := ledger.Mine(context.Background(), &third); err != nil {
		t.Fatal(err)
	}
	last := rewardBlock(t, third, from, third.Header.Timestamp+1)
	for _, b := range []ledger.Block{third, last} {
		if err := e.AcceptBlock(b); err != nil {
			t.Fatal(err)
		}
	}
	verify := func(n *node.Engine) {
		t.Helper()
		if s := n.Status(); s.Height != 4 || s.Tip != last.Header.Hash() || s.Pending != 0 {
			t.Fatal(s)
		}
		if s := n.TransactionStatus(tx.ID()); s.State != "confirmed" || s.Height != 3 {
			t.Fatal(s)
		}
		for address, want := range map[string]int64{from: 190, to: 10} {
			balance, err := n.Funds(address)
			if err != nil || balance.Confirmed != want {
				t.Fatal(balance, err)
			}
		}
	}
	verify(e)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	restored, err := node.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	verify(restored)
}

// BenchmarkParallelNodeReads excludes chain construction from the timed region. Each
// reader queries both the tip and wallet outputs.
//
// BenchmarkParallelNodeReads 将建链过程排除在计时范围外。
// 每个并发读任务都会查询链头和钱包输出。
func BenchmarkParallelNodeReads(b *testing.B) {
	e, err := node.Open(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	defer e.Close()
	k, _ := btcec.NewPrivateKey()
	address := ledger.Address(k.PubKey().SerializeCompressed())
	parent := ledger.Genesis()
	for range 48 {
		next := ledger.Block{Header: ledger.Header{Height: parent.Header.Height + 1, Parent: parent.Header.Hash(), Timestamp: parent.Header.Timestamp + 1}, Transactions: []ledger.Transaction{ledger.Reward(parent.Header.Height+1, address, ledger.Subsidy)}}
		next.Header.MerkleRoot = ledger.MerkleRoot(next.Transactions)
		if err := ledger.Mine(context.Background(), &next); err != nil {
			b.Fatal(err)
		}
		if err := e.AcceptBlock(next); err != nil {
			b.Fatal(err)
		}
		parent = next
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			e.Status()
			if _, err := e.Funds(address); err != nil {
				b.Error(err)
			}
		}
	})
}
