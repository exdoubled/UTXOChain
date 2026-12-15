// Package wallet creates local keys and prepares signed UTXO payments.
package wallet

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/btcsuite/btcd/btcec/v2"
	"utxochain/internal/ledger"
)

type Coin struct {
	Point  ledger.Outpoint
	Output ledger.Output
}

func Create(dir string) (string, error) {
	key, err := btcec.NewPrivateKey()
	if err != nil {
		return "", err
	}
	address := ledger.Address(key.PubKey().SerializeCompressed())
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, address+".key")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(hex.EncodeToString(key.Serialize()) + "\n")
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
		return "", err
	}
	return address, nil
}
func Load(dir, address string) (*btcec.PrivateKey, error) {
	if !ledger.ValidAddress(address) {
		return nil, errors.New("invalid wallet address")
	}
	raw, err := os.ReadFile(filepath.Join(dir, address+".key"))
	if err != nil {
		return nil, err
	}
	secret, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(secret) != 32 {
		return nil, errors.New("invalid key file")
	}
	key, _ := btcec.PrivKeyFromBytes(secret)
	if key.Key.IsZero() || !bytes.Equal(key.Serialize(), secret) || ledger.Address(key.PubKey().SerializeCompressed()) != address {
		return nil, errors.New("key does not match address")
	}
	return key, nil
}
func PaymentTotal(to string, amount, fee int64) (int64, error) {
	if !ledger.ValidAddress(to) || amount <= 0 || fee < 0 || amount > math.MaxInt64-fee {
		return 0, errors.New("invalid payment")
	}
	return amount + fee, nil
}

// SortCoins keeps paged selection and local signing in the same largest-first order.
func SortCoins(coins []Coin) {
	sort.Slice(coins, func(i, j int) bool {
		if coins[i].Output.Amount != coins[j].Output.Amount {
			return coins[i].Output.Amount > coins[j].Output.Amount
		}
		a, b := coins[i].Point, coins[j].Point
		if a.TxID == b.TxID {
			return a.Index < b.Index
		}
		return ledger.LessHash(a.TxID, b.TxID)
	})
}

func Pay(key *btcec.PrivateKey, available []Coin, to string, amount, fee int64) (ledger.Transaction, error) {
	var tx ledger.Transaction
	need, err := PaymentTotal(to, amount, fee)
	if err != nil {
		return tx, err
	}
	public := key.PubKey().SerializeCompressed()
	from := ledger.Address(public)
	coins := append([]Coin(nil), available...)
	SortCoins(coins)
	view := ledger.Coins{}
	var total int64
	for _, c := range coins {
		if c.Output.Address != from {
			continue
		}
		if _, duplicate := view[c.Point]; duplicate {
			continue
		}
		if c.Output.Amount <= 0 || total > math.MaxInt64-c.Output.Amount {
			return tx, errors.New("invalid available value")
		}
		view[c.Point] = c.Output
		total += c.Output.Amount
		tx.Inputs = append(tx.Inputs, ledger.Input{Previous: c.Point, PublicKey: public})
		if total >= need {
			break
		}
	}
	if total < need {
		return tx, errors.New("insufficient funds")
	}
	tx.Outputs = []ledger.Output{{Address: to, Amount: amount}}
	if change := total - need; change > 0 {
		tx.Outputs = append(tx.Outputs, ledger.Output{Address: from, Amount: change})
	}
	tx.Sign(key)
	_, err = tx.Fee(view)
	return tx, err
}
