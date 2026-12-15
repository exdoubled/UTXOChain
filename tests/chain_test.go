package tests

import (
	"context"
	"errors"
	"github.com/btcsuite/btcd/btcec/v2"
	"testing"
	"utxochain/internal/chain"
	"utxochain/internal/ledger"
)

func rewardBlock(t *testing.T, parent ledger.Block, addr string, stamp int64) ledger.Block {
	t.Helper()
	b := ledger.Block{Header: ledger.Header{Height: parent.Header.Height + 1, Parent: parent.Header.Hash(), Timestamp: stamp}, Transactions: []ledger.Transaction{ledger.Reward(parent.Header.Height+1, addr, ledger.Subsidy)}}
	b.Header.MerkleRoot = ledger.MerkleRoot(b.Transactions)
	if e := ledger.Mine(context.Background(), &b); e != nil {
		t.Fatal(e)
	}
	return b
}

// TestChainFork retries the same winning block after a failed write. The first
// attempt must leave the old tip intact and the new block eligible for retry.
//
// TestChainFork 在写盘失败后重试同一个胜出的区块。首次失败必须保留原链头，
// 并允许再次接收该块。
func TestChainFork(t *testing.T) {
	c := chain.New()
	g := c.Tip()
	k, _ := btcec.NewPrivateKey()
	addr := ledger.Address(k.PubKey().SerializeCompressed())
	stamp := g.Header.Timestamp + 1
	a := rewardBlock(t, g, addr, stamp)
	b := rewardBlock(t, g, addr, stamp+1)
	for _, x := range []ledger.Block{a, b} {
		if _, e := c.Accept(x, nil); e != nil {
			t.Fatal(e)
		}
	}
	if c.Tip().Header != a.Header {
		t.Fatal("tie changed tip")
	}
	b2 := rewardBlock(t, b, addr, stamp+2)
	if _, e := c.Accept(b2, func(chain.Change) error { return errors.New("disk") }); e == nil || c.Tip().Header != a.Header {
		t.Fatal("failed write changed tip")
	}
	change, e := c.Accept(b2, nil)
	if e != nil || len(change.Disconnected) != 1 || len(change.Connected) != 2 || len(c.Coins()) != 2 {
		t.Fatal(change, e)
	}
}
