package tests

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"utxochain/internal/ledger"
	"utxochain/internal/node"
	"utxochain/internal/p2p"
	"utxochain/internal/wallet"
)

func checkBulk(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

// TestFundsPageConsistency changes the pool between pages. The client must restart
// once and reject a second conflict without returning a mixed view.
//
// TestFundsPageConsistency 在翻页时改变交易池。客户端应重新读取一次，再遇到冲突就报错，
// 不能返回两个快照拼出的结果。
func TestFundsPageConsistency(t *testing.T) {
	n := freshInv(t)
	dir := t.TempDir()
	from := addrInv(t, dir)
	to := addrInv(t, dir)
	key, err := wallet.Load(dir, from)
	checkBulk(t, err)
	var split ledger.Transaction
	for range 6 {
		b := mineInv(t, n, from)
		checkBulk(t, n.AcceptBlock(b))
		split.Inputs = append(split.Inputs, ledger.Input{Previous: ledger.Outpoint{TxID: b.Transactions[0].ID()}, PublicKey: key.PubKey().SerializeCompressed()})
	}
	for range 300 {
		split.Outputs = append(split.Outputs, ledger.Output{Address: from, Amount: 1})
	}
	split.Sign(key)
	checkBulk(t, n.AcceptTx(split))
	m := mineInv(t, n, to)
	m.Transactions = append(m.Transactions, split)
	m.Header.MerkleRoot = ledger.MerkleRoot(m.Transactions)
	checkBulk(t, ledger.Mine(t.Context(), &m))
	checkBulk(t, n.AcceptBlock(m))
	before, err := n.Funds(from)
	checkBulk(t, err)
	first := before.Available[0]
	before.Available[0] = wallet.Coin{}
	before, err = n.Funds(from)
	checkBulk(t, err)
	if before.Available[0] != first {
		t.Fatal("mutable slice leaked into cached view")
	}
	raw := n.Handler()
	legacy := httptest.NewRecorder()
	raw.ServeHTTP(legacy, httptest.NewRequest("GET", "/api/funds?address="+from, nil))
	var full node.Funds
	checkBulk(t, json.Unmarshal(legacy.Body.Bytes(), &full))
	if legacy.Code != 200 || !reflect.DeepEqual(full, before) {
		t.Fatalf("legacy request silently truncated to %d outputs", len(full.Available))
	}
	rec := httptest.NewRecorder()
	raw.ServeHTTP(rec, httptest.NewRequest("GET", "/api/funds?address="+from+"&offset=0", nil))
	var page struct {
		Snapshot  ledger.Hash
		Available []wallet.Coin
		Total     int
	}
	checkBulk(t, json.Unmarshal(rec.Body.Bytes(), &page))
	if rec.Code != 200 || len(page.Available) != 256 || page.Total != 300 || rec.Body.Len() >= p2p.MaxMessage {
		t.Fatal("unexpected first page")
	}
	checkStale := func(addr string) {
		t.Helper()
		r := httptest.NewRecorder()
		raw.ServeHTTP(r, httptest.NewRequest("GET", "/api/funds?address="+addr+"&offset=256&snapshot="+page.Snapshot.String(), nil))
		if r.Code != 409 {
			t.Fatal("stale snapshot accepted", r.Code)
		}
	}
	checkStale(to)
	checkBulk(t, n.AcceptBlock(mineInv(t, n, to)))
	checkStale(from)
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for range 3 {
				copy, err := n.Funds(from)
				if err != nil || len(copy.Available) != 300 || copy.Available[0] != first {
					t.Errorf("invalid concurrent funds %v", err)
					return
				}
				copy.Available[0] = wallet.Coin{}
			}
		})
	}
	workers.Wait()
	tx, err := wallet.Pay(key, before.Available, to, 10, 1)
	checkBulk(t, err)
	var count atomic.Int64
	var changed, forceConflict atomic.Bool
	h := n.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/funds" {
			count.Add(1)
			if r.URL.Query().Get("offset") != "0" {
				if forceConflict.Load() {
					http.Error(w, "busy", http.StatusConflict)
					return
				}
				if changed.CompareAndSwap(false, true) {
					if err := n.AcceptTx(tx); err != nil {
						t.Error(err)
					}
				}
			}
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	remote, err := node.Dial(srv.URL)
	checkBulk(t, err)
	data, err := remote.Funds(t.Context(), from)
	checkBulk(t, err)
	want, err := n.Funds(from)
	checkBulk(t, err)
	if !reflect.DeepEqual(data, want) || len(data.Available) != 289 || count.Load() != 4 {
		t.Fatal("failed to restart with consistent pool", count.Load(), len(data.Available))
	}
	forceConflict.Store(true)
	count.Store(0)
	fail, err := remote.Funds(t.Context(), from)
	var problem *p2p.HTTPError
	if !errors.As(err, &problem) || problem.StatusCode != 409 || len(fail.Available) != 0 || count.Load() != 4 {
		t.Fatal("retry must be bounded and fail closed", count.Load(), err)
	}
	forceConflict.Store(false)
	count.Store(0)
	id, err := remote.Send(t.Context(), dir, from, to, 260, 1)
	checkBulk(t, err)
	sent, ok := n.Tx(id)
	if !ok || len(sent.Inputs) != 261 || count.Load() != 2 {
		t.Fatal("cross-page payment", len(sent.Inputs), count.Load())
	}
	for _, q := range []string{"&offset=256", "&offset=-1", "&offset=1&snapshot=" + id.String(), "&offset=256&snapshot=bogus", "&offset=9223372036854775808&snapshot=" + id.String()} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/funds?address="+from+q, nil))
		if w.Code != 400 {
			t.Fatalf("bad cursor %s: %d", q, w.Code)
		}
	}
}

// TestFragmentedBalance grows one wallet past the single-response limit. A small
// payment should still need only the page with the largest output.
//
// TestFragmentedBalance 将一个钱包的输出明细扩展到超过单次响应上限。
// 小额付款仍然只需获取包含最大输出的那一页。
func TestFragmentedBalance(t *testing.T) {
	n, err := node.Open(t.TempDir())
	checkBulk(t, err)
	defer n.Close()
	var requests atomic.Int64
	original := n.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/funds" {
			requests.Add(1)
		}
		original.ServeHTTP(w, r)
	}))
	defer srv.Close()
	remote, err := node.Dial(srv.URL)
	checkBulk(t, err)
	dir := t.TempDir()
	a, err := wallet.Create(dir)
	checkBulk(t, err)
	dest, err := wallet.Create(dir)
	checkBulk(t, err)
	key, err := wallet.Load(dir, a)
	checkBulk(t, err)
	parent := ledger.Genesis()
	for h := uint64(1); h <= 116; h++ {
		block := ledger.Block{Header: ledger.Header{Parent: parent.Header.Hash(), Height: h, Timestamp: parent.Header.Timestamp + 1}, Transactions: []ledger.Transaction{ledger.Reward(h, a, ledger.Subsidy)}}
		if h > 1 {
			pay := ledger.Transaction{Inputs: []ledger.Input{{Previous: ledger.Outpoint{TxID: parent.Transactions[0].ID()}, PublicKey: key.PubKey().SerializeCompressed()}}}
			for i := 0; i < 50; i++ {
				pay.Outputs = append(pay.Outputs, ledger.Output{Address: a, Amount: 1})
			}
			pay.Sign(key)
			block.Transactions = append(block.Transactions, pay)
		}
		block.Header.MerkleRoot = ledger.MerkleRoot(block.Transactions)
		checkBulk(t, ledger.Mine(context.Background(), &block))
		checkBulk(t, n.AcceptBlock(block))
		parent = block
		if h == 115 || h == 116 {
			f, err := n.Funds(a)
			checkBulk(t, err)
			raw, _ := json.Marshal(f)
			v, err := remote.Funds(context.Background(), a)
			if err != nil || !reflect.DeepEqual(v, f) {
				t.Fatal("paged and local results differ", err)
			}
			t.Logf("height=%d utxo=%d confirmed=%d, response=%d, limit=%d -> remote confirmed=%d err=%v", h, len(f.Available), f.Confirmed, len(raw)+1, p2p.MaxMessage, v.Confirmed, err)
			if h == 116 {
				legacy := httptest.NewRecorder()
				original.ServeHTTP(legacy, httptest.NewRequest("GET", "/api/funds?address="+a, nil))
				if legacy.Code != http.StatusRequestEntityTooLarge || legacy.Body.Len() > p2p.MaxMessage {
					t.Fatal("unbounded or partial legacy reply", legacy.Code)
				}
				if err != nil || v.Confirmed != 5800 || len(v.Available) != 5751 {
					t.Fatalf("incomplete funds: %d (%d) %v", v.Confirmed, len(v.Available), err)
				}
				requests.Store(0)
				summary, err := remote.Balance(t.Context(), a)
				if err != nil || summary.Confirmed != 5800 || summary.Spendable != 5800 || summary.UTXOs != 5751 || requests.Load() != 0 {
					t.Fatal(summary, err)
				}
				id, senderr := remote.Send(context.Background(), dir, a, dest, 1, 1)
				if senderr != nil || n.Status().Pending != 1 {
					t.Fatal("send", senderr, n.Status())
				}
				sent, ok := n.Tx(id)
				if !ok || len(sent.Inputs) != 1 || requests.Load() != 1 {
					t.Fatal("small payment fetched extra pages", requests.Load())
				}
				after, err := remote.Balance(t.Context(), a)
				if err != nil || after.Spendable != 5798 || after.Confirmed != 5800 {
					t.Fatal(after, err)
				}
			}
		}
	}
}
