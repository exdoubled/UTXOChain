package tests

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
	"utxochain/internal/mining"
	"utxochain/internal/node"
	"utxochain/internal/p2p"
	"utxochain/internal/wallet"
)

func checkInv(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func freshInv(t *testing.T) *node.Engine {
	t.Helper()
	n, err := node.Open(t.TempDir())
	checkInv(t, err)
	t.Cleanup(func() { n.Close() })
	return n
}
func addrInv(t *testing.T, dir string) string {
	a, err := wallet.Create(dir)
	checkInv(t, err)
	return a
}
func mineInv(t *testing.T, n *node.Engine, addr string, txs ...ledger.Transaction) ledger.Block {
	t.Helper()
	status := n.Status()
	parent, has := n.Block(status.Tip)
	if !has {
		t.Fatal("missing tip")
	}
	var entries []mempool.Entry
	for _, tx := range txs {
		entries = append(entries, mempool.Entry{Tx: tx, Fee: 1})
	}
	b, _, err := mining.Build(parent.Header, entries, addr, "cluster", ledger.MaxBlockBytes)
	checkInv(t, err)
	checkInv(t, ledger.Mine(context.Background(), &b))
	return b
}

// TestDisappearingTx removes an advertised payment before download. Other
// transactions on the same page must arrive in this round.
//
// TestDisappearingTx 在下载前移除清单中已公布的付款。本页其他交易仍须在这一轮完成同步。
func TestDisappearingTx(t *testing.T) {
	dir := t.TempDir()
	from := addrInv(t, dir)
	other := addrInv(t, dir)
	to := addrInv(t, dir)
	a := freshInv(t)
	b := freshInv(t)
	for _, dest := range []string{from, other} {
		block := mineInv(t, a, dest)
		checkInv(t, a.AcceptBlock(block))
		checkInv(t, b.AcceptBlock(block))
	}
	create := func(sender string) ledger.Transaction {
		f, err := a.Funds(sender)
		checkInv(t, err)
		key, err := wallet.Load(dir, sender)
		checkInv(t, err)
		tx, err := wallet.Pay(key, f.Available, to, 10, 1)
		checkInv(t, err)
		checkInv(t, a.AcceptTx(tx))
		return tx
	}
	first := create(from)
	independent := create(other)
	block := mineInv(t, a, to, first)
	handler := a.Handler()
	var mined atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/peer/tx/"+first.ID().String() && mined.CompareAndSwap(false, true) {
			if err := a.AcceptBlock(block); err != nil {
				t.Error(err)
			}
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	peer, err := p2p.Connect(srv.URL)
	checkInv(t, err)
	e1 := peer.Sync(context.Background(), b)
	t.Logf("tx confirmed after inventory: attempt1 err=%v, independent present=%v, failed syncs=%d", e1, b.HasTx(independent.ID()), peer.Status().FailedSyncs)
	if e1 != nil || !b.HasTx(independent.ID()) || peer.Status().FailedSyncs != 0 || peer.Status().TransactionsDownloaded != 1 || peer.Status().SuccessfulSyncs != 1 {
		t.Fatalf("independent tx delayed or wrong counts: %v %+v", e1, peer.Status())
	}
	e2 := peer.Sync(context.Background(), b)
	if e2 != nil || b.TransactionStatus(first.ID()).State != "confirmed" || !b.HasTx(independent.ID()) {
		t.Fatal(e2)
	}
	t.Logf("attempt2 err=%v independent present=%v confirmed first=%v", e2, b.HasTx(independent.ID()), b.TransactionStatus(first.ID()).State)
}

// TestPeerFetchFailures limits the missing-object exception to transaction lookups.
// A missing block breaks the chain needed by later blocks.
//
// TestPeerFetchFailures 验证只有交易查询可以跳过已消失的对象。
// 缺失区块会使后续区块失去验证所需的父链。
func TestPeerFetchFailures(t *testing.T) {
	local := freshInv(t)
	for _, c := range []struct {
		kind    string
		status  int
		success bool
	}{
		{"inventory", 404, false}, {"block", 404, false}, {"tx", 404, true}, {"tx", 410, false}, {"tx", 500, false}, {"tx", 200, false},
	} {
		id := ledger.Digest([]byte("missing"))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/peer/inventory" && c.kind != "inventory" {
				inv := p2p.Inventory{}
				if c.kind == "block" {
					inv.Blocks = []ledger.Hash{id}
				} else {
					inv.Transactions = []ledger.Hash{id}
				}
				json.NewEncoder(w).Encode(inv)
				return
			}
			if c.status == 200 {
				json.NewEncoder(w).Encode(ledger.Transaction{})
				return
			}
			http.Error(w, "404 Not Found", c.status)
		}))
		peer, err := p2p.Connect(srv.URL)
		checkInv(t, err)
		err = peer.Sync(t.Context(), local)
		srv.Close()
		s := peer.Status()
		if (err == nil) != c.success || s.TransactionsDownloaded != 0 || s.BlocksDownloaded != 0 || (s.FailedSyncs == 0) != c.success {
			t.Fatal(c, err, s)
		}
		if !c.success && c.status != 200 {
			var httpErr *p2p.HTTPError
			if !errors.As(err, &httpErr) || httpErr.StatusCode != c.status {
				t.Fatal(c, err)
			}
		}
	}
}
