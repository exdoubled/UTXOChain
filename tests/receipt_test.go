package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"utxochain/internal/ledger"
	"utxochain/internal/node"
	"utxochain/internal/wallet"
)

func setupPayment(t *testing.T) (*node.Engine, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	from, err := wallet.Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	to, err := wallet.Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	n, err := node.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.Close() })
	g := ledger.Genesis()
	if err = n.AcceptBlock(rewardBlock(t, g, from, g.Header.Timestamp+1)); err != nil {
		t.Fatal(err)
	}
	return n, dir, from, to
}

// TestPaymentReceipt covers failures before and after acceptance. A lost response
// must not make a retry spend a new set of inputs.
//
// TestPaymentReceipt 覆盖接收前后发生的故障。即使响应丢失，
// 重试也不能重新选择另一组输入付款。
func TestPaymentReceipt(t *testing.T) {
	for _, mode := range []string{"commit", "drop", "wrong-id", "confirmed", "reject", "server-error"} {
		t.Run(mode, func(t *testing.T) {
			n, dir, from, to := setupPayment(t)
			h := n.Handler()
			var mu sync.Mutex
			var ids []ledger.Hash
			var funds int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if strings.HasPrefix(r.URL.Path, "/api/funds") {
					funds++
				}
				if r.URL.Path != "/api/tx" {
					h.ServeHTTP(w, r)
					return
				}
				var tx ledger.Transaction
				if err := json.NewDecoder(r.Body).Decode(&tx); err != nil {
					t.Error(err)
					return
				}
				ids = append(ids, tx.ID())
				if len(ids) == 1 && mode == "reject" {
					http.Error(w, "rejected", 400)
					return
				}
				if len(ids) == 1 && mode == "server-error" {
					http.Error(w, "write failed", 500)
					return
				}
				if len(ids) > 1 || mode != "drop" {
					if err := n.AcceptTx(tx); err != nil {
						t.Error(err)
					}
				}
				if len(ids) == 1 {
					if mode == "wrong-id" {
						json.NewEncoder(w).Encode(ledger.Hash{})
						return
					}
					c, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					c.Close()
					return
				}
				json.NewEncoder(w).Encode(tx.ID())
			}))
			defer srv.Close()
			send := func() (ledger.Hash, error) {
				c, err := node.Dial(srv.URL)
				if err != nil {
					t.Fatal(err)
				}
				return c.Send(context.Background(), dir, from, to, 10, 1)
			}
			first, err := send()
			if err == nil {
				t.Fatal("missing receipt error")
			}
			if mode == "reject" {
				if !strings.Contains(err.Error(), "rejected") {
					t.Fatal(err)
				}
				if _, err = send(); err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				defer mu.Unlock()
				if funds != 2 {
					t.Fatalf("new send blocked after rejection: %d", funds)
				}
				return
			}
			if first == (ledger.Hash{}) || !strings.Contains(err.Error(), first.String()) {
				t.Fatalf("lost original transaction ID: %v %v", first, err)
			}
			if mode == "confirmed" {
				if err := n.StartMine(node.MineRequest{Address: to, Policy: "cluster", Capacity: ledger.MaxBlockBytes}); err != nil {
					t.Fatal(err)
				}
				waitPaymentMining(t, n)
			}
			second, err := send()
			if err != nil || second != first {
				t.Fatalf("unsafe retry: %s %v", second, err)
			}
			mu.Lock()
			if funds != 1 || (mode == "drop" || mode == "server-error") && len(ids) != 2 {
				t.Errorf("reselected inputs or lost retry: funds=%d ids=%v", funds, ids)
			}
			for _, id := range ids {
				if id != first {
					t.Errorf("different signed transaction %s", id)
				}
			}
			mu.Unlock()
			if mode != "confirmed" && n.Status().Pending != 1 {
				t.Fatalf("pending %d", n.Status().Pending)
			}
			c, err := node.Dial(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			still, err := c.Submit(t.Context(), dir, wallet.Payment{From: from, To: to, Amount: 10, Fee: 1}, first)
			if err != nil || still != first {
				t.Fatalf("pinned retry after another client recovered: %v %v", still, err)
			}
			next, err := send()
			if err != nil || next == first {
				t.Fatalf("explicit new payment after success: %s %v", next, err)
			}
		})
	}
}

func waitPaymentMining(t *testing.T, n *node.Engine) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for n.Status().Mining {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	if s := n.Status(); s.Height != 2 || s.LastMiningError != "" {
		t.Fatal(s)
	}
}
