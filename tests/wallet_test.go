package tests

import (
	"testing"
	"utxochain/internal/ledger"
	"utxochain/internal/wallet"
)

// TestWallet checks that change excludes the fee and that listing the same output
// twice cannot increase the amount available.
//
// TestWallet 检查找零是否已扣除手续费，以及重复列出同一输出会不会虚增可用金额。
func TestWallet(t *testing.T) {
	dir := t.TempDir()
	a, e := wallet.Create(dir)
	if e != nil {
		t.Fatal(e)
	}
	k, e := wallet.Load(dir, a)
	if e != nil {
		t.Fatal(e)
	}
	b, e := wallet.Create(dir)
	if e != nil {
		t.Fatal(e)
	}
	c := wallet.Coin{Output: ledger.Output{Address: a, Amount: 50}}
	tx, e := wallet.Pay(k, []wallet.Coin{c}, b, 20, 2)
	if e != nil || len(tx.Outputs) != 2 || tx.Outputs[1].Amount != 28 {
		t.Fatal(tx, e)
	}
	if _, e = wallet.Pay(k, []wallet.Coin{c, c}, b, 51, 0); e == nil {
		t.Fatal("duplicate coin provided funds")
	}
}

// TestWalletManySmallCoins puts the largest coin last. Selection should use that one
// input even when a thousand small outputs come first.
//
// TestWalletManySmallCoins 把大额输出放在最后。即使前面有一千笔小额输出，
// 钱包也应只选择这一笔足额输入。
func TestWalletManySmallCoins(t *testing.T) {
	dir := t.TempDir()
	a, err := wallet.Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	key, err := wallet.Load(dir, a)
	if err != nil {
		t.Fatal(err)
	}
	var coins []wallet.Coin
	for i := 0; i < 1000; i++ {
		coins = append(coins, wallet.Coin{Point: ledger.Outpoint{Index: uint32(i)}, Output: ledger.Output{Address: a, Amount: 1}})
	}
	coins = append(coins, wallet.Coin{Point: ledger.Outpoint{Index: 1000}, Output: ledger.Output{Address: a, Amount: 1000}})
	tx, err := wallet.Pay(key, coins, a, 1000, 0)
	if err != nil || len(tx.Inputs) != 1 {
		t.Fatal(len(tx.Inputs), err)
	}
}
