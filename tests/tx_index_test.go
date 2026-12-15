package tests

import (
	"errors"
	"github.com/btcsuite/btcd/btcec/v2"
	"testing"
	"utxochain/internal/chain"
	"utxochain/internal/ledger"
	"utxochain/internal/storage"
)

// TestTxIndexAcrossForksAndReplay checks that failed writes never enter the index
// and that branch changes and replay preserve lookup precedence.
//
// TestTxIndexAcrossForksAndReplay 验证写入失败的区块不会进入索引，
// 并检查分支切换和重放后的查询优先级。
func TestTxIndexAcrossForksAndReplay(t *testing.T) {
	dir := t.TempDir()
	s, c, err := storage.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	key, _ := btcec.NewPrivateKey()
	other, _ := btcec.NewPrivateKey()
	address := ledger.Address(key.PubKey().SerializeCompressed())
	g := c.Tip()
	tip := rewardBlock(t, g, ledger.Address(other.PubKey().SerializeCompressed()), g.Header.Timestamp+1)
	// Different timestamps give these blocks distinct hashes while their identical
	// rewards share one transaction ID.
	// 不同时间戳使两个区块具有不同哈希，而相同的奖励交易共用一个交易编号。
	b := rewardBlock(t, g, address, g.Header.Timestamp+2)
	a := rewardBlock(t, g, address, g.Header.Timestamp+3)
	query := a.Transactions[0].ID()
	check := func(c *chain.Chain, block ledger.Block, active bool) {
		t.Helper()
		header, onChain, found := c.FindTx(query)
		if !found || onChain != active || header != block.Header {
			t.Fatal("wrong transaction location", header, onChain, found)
		}
	}
	add := func(v ledger.Block) {
		t.Helper()
		if _, e := c.Accept(v, s.Save); e != nil {
			t.Fatal(e)
		}
	}
	if _, err = c.Accept(a, func(chain.Change) error { return errors.New("disk") }); err == nil {
		t.Fatal("expected failed persistence")
	}
	if _, _, ok := c.FindTx(query); ok {
		t.Fatal("failed block indexed")
	}
	add(tip)
	add(a)
	add(b)
	lowest := a
	if ledger.LessHash(b.Header.Hash(), a.Header.Hash()) {
		lowest = b
	}
	check(c, lowest, false)
	add(rewardBlock(t, b, address, b.Header.Timestamp+1))
	check(c, b, true)
	second := rewardBlock(t, tip, address, tip.Header.Timestamp+1)
	add(second)
	add(rewardBlock(t, second, address, second.Header.Timestamp+1))
	check(c, lowest, false)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	restored, replay, err := storage.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	check(replay, lowest, false)
}
