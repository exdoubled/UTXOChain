package tests

import (
	"context"
	"github.com/btcsuite/btcd/btcec/v2"
	"testing"
	"utxochain/internal/ledger"
)

// TestLedger alters a signed payment and a mined reward independently. Both changes
// must be detected using the original signature or block header.
//
// TestLedger 分别改动已签名付款和已出块的奖励。
// 节点必须能根据原签名或原区块头识别这两种改动。
func TestLedger(t *testing.T) {
	k, _ := btcec.NewPrivateKey()
	pub := k.PubKey().SerializeCompressed()
	address := ledger.Address(pub)
	g := ledger.Genesis()
	first := ledger.Block{Header: ledger.Header{Height: 1, Parent: g.Header.Hash(), Timestamp: g.Header.Timestamp}, Transactions: []ledger.Transaction{ledger.Reward(1, address, 50)}}
	first.Header.MerkleRoot = ledger.MerkleRoot(first.Transactions)
	if err := ledger.Mine(context.Background(), &first); err != nil {
		t.Fatal(err)
	}
	coins, err := first.Validate(g.Header, nil)
	if err != nil {
		t.Fatal(err)
	}
	tx := ledger.Transaction{Inputs: []ledger.Input{{Previous: ledger.Outpoint{TxID: first.Transactions[0].ID()}, PublicKey: pub}}, Outputs: []ledger.Output{{Address: address, Amount: 48}}}
	tx.Sign(k)
	fee, err := tx.Fee(coins)
	if err != nil || fee != 2 {
		t.Fatal(fee, err)
	}
	tx.Outputs[0].Amount--
	if _, err = tx.Fee(coins); err == nil {
		t.Fatal("tampered transaction accepted")
	}
	first.Transactions[0].Outputs[0].Amount++
	if _, err = first.Validate(g.Header, nil); err == nil {
		t.Fatal("tampered block accepted")
	}
}
