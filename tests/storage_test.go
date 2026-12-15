package tests

import (
	"github.com/btcsuite/btcd/btcec/v2"
	"testing"
	"utxochain/internal/ledger"
	"utxochain/internal/storage"
)

// TestRestart reopens a database containing competing branches. The winning tip and
// its UTXO count must both survive replay.
//
// TestRestart 重新打开包含竞争分支的数据库，验证重放后主链头和未花费输出数量都保持一致。
func TestRestart(t *testing.T) {
	dir := t.TempDir()
	s, c, e := storage.Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	g := c.Tip()
	key, _ := btcec.NewPrivateKey()
	address := ledger.Address(key.PubKey().SerializeCompressed())
	a := rewardBlock(t, g, address, g.Header.Timestamp)
	b := rewardBlock(t, g, address, g.Header.Timestamp+2)
	b2 := rewardBlock(t, b, address, b.Header.Timestamp)
	for _, block := range []ledger.Block{a, b, b2} {
		if _, e = c.Accept(block, s.Save); e != nil {
			t.Fatal(e)
		}
	}
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	s, c, e = storage.Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if c.Tip().Header != b2.Header || len(c.Coins()) != 2 {
		t.Fatal("bad restored chain")
	}
}
