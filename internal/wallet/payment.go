package wallet

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"utxochain/internal/ledger"
)

// Payment identifies one unresolved user request across client restarts.
type Payment struct {
	From, To    string
	Amount, Fee int64
}

func (p Payment) path(dir string) string {
	id := ledger.Digest(fmt.Appendf(nil, "%s/%s/%d/%d", p.From, p.To, p.Amount, p.Fee))
	return filepath.Join(dir, id.String()+".pending")
}

type receipt struct {
	Payment Payment
	ID      ledger.Hash
	Tx      ledger.Transaction
}

func (p Payment) Pending(dir string) (ledger.Transaction, bool, error) {
	data, err := os.ReadFile(p.path(dir))
	if errors.Is(err, os.ErrNotExist) {
		return ledger.Transaction{}, false, nil
	}
	if err != nil {
		return ledger.Transaction{}, false, err
	}
	var saved receipt
	if err := json.Unmarshal(data, &saved); err != nil {
		return ledger.Transaction{}, false, fmt.Errorf("read pending payment: %w", err)
	}
	if saved.Payment != p || saved.Tx.ID() != saved.ID {
		return ledger.Transaction{}, false, errors.New("pending payment does not match request")
	}
	return saved.Tx, true, nil
}

// Save the signed transaction before the first POST. An interrupted write
// must never replace a complete record with a partial JSON document.
func (p Payment) Save(dir string, tx ledger.Transaction) error {
	f, err := os.CreateTemp(dir, ".payment-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(receipt{p, tx.ID(), tx})
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), p.path(dir))
}

func (p Payment) Clear(dir string) error { return os.Remove(p.path(dir)) }
