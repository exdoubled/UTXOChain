package tests

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/btcsuite/btcd/btcec/v2"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
	"utxochain/internal/node"
)

// TestDependencyAwareEviction uses the same parent and child in two roles. An
// independent payment may displace them, but a grandchild needs both to stay.
//
// TestDependencyAwareEviction 让同一对父子交易参与两种场景。独立付款可以挤掉它们，
// 而孙交易入池时必须保留这两笔祖先。
func TestDependencyAwareEviction(t *testing.T) {
	key, _ := btcec.PrivKeyFromBytes([]byte{3})
	pub := key.PubKey().SerializeCompressed()
	addr := ledger.Address(pub)
	coins := ledger.Coins{}
	points := make([]ledger.Outpoint, mempool.Capacity+1)
	for i := range points {
		points[i] = ledger.Outpoint{TxID: ledger.Digest([]byte(fmt.Sprint(i)))}
		coins[points[i]] = ledger.Output{Address: addr, Amount: 1000}
	}
	pay := func(p ledger.Outpoint, amount int64) ledger.Transaction {
		tx := ledger.Transaction{Inputs: []ledger.Input{{Previous: p, PublicKey: pub}}, Outputs: []ledger.Output{{Address: addr, Amount: amount}}}
		tx.Sign(key)
		return tx
	}
	out := func(tx ledger.Transaction) ledger.Outpoint { return ledger.Outpoint{TxID: tx.ID()} }
	p := mempool.New(coins)
	add := func(p *mempool.Pool, tx ledger.Transaction) {
		t.Helper()
		if err := p.Add(tx); err != nil {
			t.Fatal(err)
		}
	}
	parent := pay(points[0], 1000)
	child := pay(out(parent), 998)
	add(p, parent)
	add(p, child)
	for i := 1; i <= mempool.Capacity-2; i++ {
		add(p, pay(points[i], 990))
	}
	before := p.IDs()
	available := p.Available()
	zeroFee := pay(points[mempool.Capacity], 1000)
	if err := p.Add(zeroFee); err == nil {
		t.Fatal("zero-fee entry displaced a better package")
	}
	if err := p.Add(pay(points[0], 1)); err == nil {
		t.Fatal("admitted conflicting input")
	}
	if !slices.Equal(before, p.IDs()) || !maps.Equal(available, p.Available()) {
		t.Fatal("rejection changed pool")
	}
	clone := p.Clone()
	high := pay(points[mempool.Capacity], 975)
	add(clone, high)
	reorg := mempool.New(coins)
	add(reorg, high)
	disconnected := ledger.Block{Transactions: append([]ledger.Transaction{ledger.Reward(1, addr, ledger.Subsidy)}, p.Transactions()...)}
	reorg.Rebuild(coins, []ledger.Block{disconnected}, nil)
	if !slices.Equal(clone.IDs(), reorg.IDs()) || !maps.Equal(clone.Available(), reorg.Available()) {
		t.Fatal("reorg stopped processing candidates at capacity")
	}
	if clone.Len() != mempool.Capacity-1 {
		t.Fatal("expected to remove the parent and child")
	}
	for _, tx := range []ledger.Transaction{parent, child} {
		if _, exists := clone.Get(tx.ID()); exists {
			t.Fatal("evicted package still present")
		}
		if _, ok := clone.Available()[out(tx)]; ok {
			t.Fatal("dangling output")
		}
	}
	if clone.Available()[points[0]] != coins[points[0]] {
		t.Fatal("confirmed input was not restored")
	}
	grandchild := pay(out(child), 950)
	add(p, grandchild)
	if p.Len() != mempool.Capacity {
		t.Fatal(p.Len())
	}
	for _, tx := range []ledger.Transaction{parent, child, grandchild} {
		if _, ok := p.Get(tx.ID()); !ok {
			t.Fatal("lost a protected ancestor")
		}
	}
	replayed := mempool.New(coins)
	for _, tx := range p.Transactions() {
		add(replayed, tx)
	}
	if !maps.Equal(p.Available(), replayed.Available()) {
		t.Fatal("eviction view differs from replay")
	}
}

// TestFullPoolPersistsAtomically holds a competing database lock during eviction. A
// failed replacement must keep the old entry, and a successful retry must survive
// restart.
//
// TestFullPoolPersistsAtomically 在驱逐期间使用另一连接占用数据库写锁。
// 替换失败时旧交易必须保留，重试成功后重启仍应看到新交易。
func TestFullPoolPersistsAtomically(t *testing.T) {
	dir := t.TempDir()
	n, err := node.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	key, _ := btcec.PrivKeyFromBytes([]byte{4})
	pub := key.PubKey().SerializeCompressed()
	addr := ledger.Address(pub)
	head := ledger.Genesis()
	var split ledger.Transaction
	for range 12 {
		head = rewardBlock(t, head, addr, head.Header.Timestamp+1)
		if err := n.AcceptBlock(head); err != nil {
			t.Fatal(err)
		}
		split.Inputs = append(split.Inputs, ledger.Input{Previous: ledger.Outpoint{TxID: head.Transactions[0].ID()}, PublicKey: pub})
	}
	for range mempool.Capacity {
		split.Outputs = append(split.Outputs, ledger.Output{Address: addr, Amount: 2})
	}
	split.Outputs = append(split.Outputs, ledger.Output{Address: addr, Amount: 12*ledger.Subsidy - 2*mempool.Capacity})
	split.Sign(key)
	block := rewardBlock(t, head, addr, head.Header.Timestamp+1)
	block.Transactions = append(block.Transactions, split)
	block.Header.MerkleRoot = ledger.MerkleRoot(block.Transactions)
	if err := ledger.Mine(context.Background(), &block); err != nil {
		t.Fatal(err)
	}
	if err := n.AcceptBlock(block); err != nil {
		t.Fatal(err)
	}
	splitID := split.ID()
	var firstVictim ledger.Hash
	for i, o := range split.Outputs {
		tx := ledger.Transaction{Inputs: []ledger.Input{{Previous: ledger.Outpoint{TxID: splitID, Index: uint32(i)}, PublicKey: pub}}, Outputs: []ledger.Output{{Address: addr, Amount: 2}}}
		tx.Sign(key)
		if i < mempool.Capacity {
			if err := n.AcceptTx(tx); err != nil {
				t.Fatal(err)
			}
			if i == 0 || ledger.LessHash(tx.ID(), firstVictim) {
				firstVictim = tx.ID()
			}
			continue
		}
		if o.Amount <= 2 {
			t.Fatal("invalid fixture")
		}
		equalFee := tx.Clone()
		equalFee.Outputs[0].Amount = o.Amount
		equalFee.Sign(key)
		if err := n.AcceptTx(equalFee); err == nil || !n.HasTx(firstVictim) {
			t.Fatal("equal rate should preserve existing entries")
		}
		db, err := sql.Open("sqlite", filepath.Join(dir, "chain.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		lock, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Rollback()
		if _, err = lock.Exec("UPDATE pending SET revision=revision WHERE id=1"); err != nil {
			t.Fatal(err)
		}
		if err := n.AcceptTx(tx); err == nil || n.HasTx(tx.ID()) || !n.HasTx(firstVictim) {
			t.Fatal("failed save published eviction")
		}
		if err = lock.Rollback(); err != nil {
			t.Fatal(err)
		}
		if err := n.AcceptTx(tx); err != nil {
			t.Fatal(err)
		}
		if err := n.Close(); err != nil {
			t.Fatal(err)
		}
		reopened, err := node.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		if reopened.HasTx(firstVictim) || !reopened.HasTx(tx.ID()) || reopened.Status().Pending != mempool.Capacity {
			t.Fatal("unexpected restored pool")
		}
	}
}
