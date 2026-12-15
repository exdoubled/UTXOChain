package tests

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	"utxochain/internal/ledger"
	"utxochain/internal/node"
	"utxochain/internal/p2p"
	"utxochain/internal/wallet"
)

// TestPeerAdmissionDuringDatabaseContention distinguishes a local write failure from
// an input conflict. A retry must still import the independent payment.
//
// TestPeerAdmissionDuringDatabaseContention 区分本地写入故障与输入冲突。重试同步时，
// 独立付款仍须正常入池。
func TestPeerAdmissionDuringDatabaseContention(t *testing.T) {
	openNode := func(dir string) *node.Engine {
		n, err := node.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { n.Close() })
		return n
	}
	dir := t.TempDir()
	receiver, sender := openNode(dir), openNode(t.TempDir())
	key, err := btcec.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	address := ledger.Address(key.PubKey().SerializeCompressed())
	g := ledger.Genesis()
	a := rewardBlock(t, g, address, g.Header.Timestamp+1)
	b := rewardBlock(t, a, address, a.Header.Timestamp+1)
	for _, n := range []*node.Engine{receiver, sender} {
		for _, block := range []ledger.Block{a, b} {
			if err := n.AcceptBlock(block); err != nil {
				t.Fatal(err)
			}
		}
	}
	pay := func(block ledger.Block, amount int64) ledger.Transaction {
		reward := block.Transactions[0]
		coin := wallet.Coin{Point: ledger.Outpoint{TxID: reward.ID()}, Output: reward.Outputs[0]}
		tx, err := wallet.Pay(key, []wallet.Coin{coin}, address, amount, 1)
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
	local, conflict, independent := pay(a, 4), pay(a, 5), pay(b, 6)
	if err := receiver.AcceptTx(local); err != nil {
		t.Fatal(err)
	}
	for _, tx := range []ledger.Transaction{conflict, independent} {
		if err := sender.AcceptTx(tx); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(sender.Handler())
	defer srv.Close()
	peer, err := p2p.Connect(srv.URL)
	if err != nil {
		t.Fatal(err)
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
	if _, err := lock.Exec("UPDATE pending SET revision=revision WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	handler := receiver.Handler()
	submit := func(tx ledger.Transaction) int {
		body, err := json.Marshal(tx)
		if err != nil {
			t.Fatal(err)
		}
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, httptest.NewRequest(http.MethodPost, "/api/tx", bytes.NewReader(body)))
		return reply.Code
	}
	if a, b := submit(conflict), submit(independent); a != 400 || b != 500 {
		t.Errorf("conflict HTTP %d, unavailable storage HTTP %d", a, b)
	}
	if err := peer.Sync(context.Background(), receiver); err == nil || receiver.HasTx(independent.ID()) {
		t.Errorf("failed persistence: sync error %v, transaction present %t", err, receiver.HasTx(independent.ID()))
	}
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := peer.Sync(context.Background(), receiver); err != nil {
		t.Fatal(err)
	}
	if !receiver.HasTx(local.ID()) || receiver.HasTx(conflict.ID()) || !receiver.HasTx(independent.ID()) {
		t.Fatal("retry should skip the conflict and admit the independent transaction")
	}
}
