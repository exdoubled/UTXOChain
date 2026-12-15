package tests

import (
	"errors"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"utxochain/internal/chain"
	"utxochain/internal/ledger"
	"utxochain/internal/mining"
	"utxochain/internal/storage"
)

// TestBlockClockWindow accepts a timestamp exactly at the limit. A timestamp one
// second beyond it must wait for the local clock to advance by one second.
//
// TestBlockClockWindow 验证时间上限包含边界值。
// 超出一秒的时间戳要等本机时间前进一秒才能通过检查。
func TestBlockClockWindow(t *testing.T) {
	now := time.Unix(1800000000, 0)
	h := ledger.Header{Timestamp: now.Add(2 * time.Hour).Unix()}
	if err := h.CheckFutureTime(now); err != nil {
		t.Fatal(err)
	}
	h.Timestamp++
	if !errors.Is(h.CheckFutureTime(now), ledger.ErrFutureBlock) {
		t.Fatal("accepted a header outside the window")
	}
	if err := h.CheckFutureTime(now.Add(time.Second)); err != nil {
		t.Fatal("header should become admissible when the clock advances", err)
	}
}

// TestAdmissionAndReplayUseDifferentClocks checks that a clock rollback preserves
// history without allowing a miner to extend a tip too far in the future.
//
// TestAdmissionAndReplayUseDifferentClocks 验证时钟回拨后仍能恢复历史，
// 同时禁止矿工在时间过于超前的链头上继续出块。
func TestAdmissionAndReplayUseDifferentClocks(t *testing.T) {
	dir := t.TempDir()
	s, c, err := storage.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	key, err := btcec.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	address := ledger.Address(key.PubKey().SerializeCompressed())
	genesis := c.Tip()
	b := rewardBlock(t, genesis, address, time.Now().Add(3*time.Hour).Unix())
	if _, err := c.Accept(b, func(chain.Change) error {
		t.Fatal("persistence called for rejected block")
		return nil
	}); !errors.Is(err, ledger.ErrFutureBlock) || c.Tip().Header != genesis.Header {
		t.Fatalf("live admission changed the chain or returned the wrong error: %v", err)
	}
	// Simulate a block stored while the local clock was ahead. Replay must still
	// verify the block's other consensus rules.
	// 模拟在本机时钟回拨前已经保存的区块。重放仍须验证其余共识规则。
	change, err := c.Replay(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(change); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, restored, err := storage.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if restored.Tip().Header != b.Header {
		t.Fatal("stored block lost on restart")
	}
	if _, err := restored.Accept(b, nil); !errors.Is(err, chain.ErrKnown) {
		t.Fatal("duplicate block should remain idempotent", err)
	}
	if _, _, err := mining.Build(b.Header, nil, address, "cluster", ledger.MaxBlockBytes); !errors.Is(err, ledger.ErrFutureBlock) {
		t.Fatal("miner should wait for its clock to catch up", err)
	}
}
