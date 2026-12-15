package wallet

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"utxochain/internal/ledger"
)

// Payment identifies an unresolved request by sender, recipient, amount and fee.
// Once the receipt is cleared, the same details can describe a new payment.
//
// Payment 用付款人、收款人、金额和手续费定位结果未明的请求。回执清除后，
// 相同参数可以用于一笔新付款。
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

// Pending checks both the original request and the signed transaction ID before
// allowing a client to reuse a receipt.
//
// Pending 同时核对原始付款参数和已签名交易的编号，通过后客户端才能复用回执。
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

// Save records the signed transaction before its first submission. Sync and close
// the temporary file before renaming it so an interrupted write cannot expose
// partial JSON.
//
// Save 在首次提交前记录签名交易。先将临时文件同步到磁盘并关闭，再重命名，
// 避免写入中断时读到残缺的 JSON。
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

// Clear ends recovery for this request. Keep the receipt when the node may already
// have accepted the payment.
//
// Clear 结束本次请求的恢复流程。若节点可能已经接收付款但结果尚未核实，应保留回执。
func (p Payment) Clear(dir string) error { return os.Remove(p.path(dir)) }
