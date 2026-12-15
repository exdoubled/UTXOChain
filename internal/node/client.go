package node

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"

	"utxochain/internal/filelock"
	"utxochain/internal/ledger"
	"utxochain/internal/mining"
	"utxochain/internal/p2p"
	"utxochain/internal/wallet"
)

// Client serves both the CLI and the terminal UI. Only signed transactions cross the
// node interface. Signing keys stay in the local wallet.
//
// Client 供命令行和终端界面共用。付款时只把已签名交易发给节点，
// 签名密钥始终保留在本地钱包中。
type Client struct{ rpc p2p.Client }

// Dial prepares an HTTP client for a loopback address. The first request establishes
// reachability.
//
// Dial 为回环地址创建 HTTP 客户端，实际能否连接要到首次请求时才知道。
func Dial(address string) (Client, error) { c, err := p2p.Connect(address); return Client{c}, err }
func (c Client) Status(ctx context.Context) (v Status, err error) {
	err = c.rpc.Request(ctx, "GET", "/api/status", nil, &v)
	return
}
func (c Client) Peers(ctx context.Context) (v []p2p.PeerStatus, err error) {
	err = c.rpc.Request(ctx, "GET", "/api/peers", nil, &v)
	return
}

// Send resumes an unresolved request with the same payment details. Repeating a
// payment after its receipt is cleared starts a new transfer.
//
// Send 会恢复付款参数相同且结果未明的请求。回执清理后再执行相同操作，会发起新的转账。
func (c Client) Send(ctx context.Context, dir, from, to string, amount, fee int64) (ledger.Hash, error) {
	return c.Submit(ctx, dir, wallet.Payment{From: from, To: to, Amount: amount, Fee: fee}, ledger.Hash{})
}

// Submit reuses a saved signed transaction before selecting inputs. A UI retry pins
// the original ID even if another process has cleared the receipt.
//
// Submit 优先复用已保存的签名交易，避免重新选取输入。即使其他进程已清除回执，
// 界面重试仍会核对原交易编号。
func (c Client) Submit(ctx context.Context, dir string, p wallet.Payment, retry ledger.Hash) (ledger.Hash, error) {
	key, err := wallet.Load(dir, p.From)
	if err != nil {
		return retry, err
	}
	// Payments to different recipients can still compete for the same inputs, so the
	// lock belongs to the sender.
	// 付给不同收款人的交易也可能选中同一笔输入，因此按付款地址加锁。
	lock, err := filelock.Acquire(filepath.Join(dir, p.From+".lock"))
	if err != nil {
		return retry, err
	}
	defer lock.Close()
	tx, saved, err := p.Pending(dir)
	if err != nil {
		return retry, err
	}
	if retry != (ledger.Hash{}) && (!saved || tx.ID() != retry) {
		status, err := c.TxStatus(ctx, retry)
		if err != nil {
			return retry, err
		}
		if status.State == "pending" || status.State == "confirmed" {
			return retry, nil
		}
		return retry, fmt.Errorf("payment %s is %s and its original receipt is unavailable", retry, status.State)
	}
	if !saved {
		need, err := wallet.PaymentTotal(p.To, p.Amount, p.Fee)
		if err != nil {
			return ledger.Hash{}, err
		}
		f, err := c.funds(ctx, p.From, need)
		if err != nil {
			return ledger.Hash{}, err
		}
		tx, err = wallet.Pay(key, f.Available, p.To, p.Amount, p.Fee)
		if err != nil {
			return ledger.Hash{}, err
		}
		if err = p.Save(dir, tx); err != nil {
			return ledger.Hash{}, err
		}
	}
	id := tx.ID()
	if err = c.broadcast(ctx, tx, saved); err != nil {
		var response *p2p.HTTPError
		// A rejection on retry cannot tell us whether the first submission
		// succeeded. Keep that receipt until the original transaction is accounted
		// for.
		// 重试被拒绝无法证明首次提交也失败了。在查清原交易状态前，需要保留回执。
		if !saved && errors.As(err, &response) && response.StatusCode == http.StatusBadRequest {
			return ledger.Hash{}, errors.Join(err, p.Clear(dir))
		}
		return id, fmt.Errorf("payment result uncertain, check tx status %s or repeat the same request: %w", id, err)
	}
	if err = p.Clear(dir); err != nil {
		return id, fmt.Errorf("payment %s accepted but cannot clear receipt: %w", id, err)
	}
	return id, nil
}

func (c Client) broadcast(ctx context.Context, tx ledger.Transaction, resume bool) error {
	id := tx.ID()
	if resume {
		status, err := c.TxStatus(ctx, id)
		if err != nil {
			return err
		}
		if status.State == "confirmed" || status.State == "pending" {
			return nil
		}
	}
	var ack ledger.Hash
	if err := c.rpc.Request(ctx, "POST", "/api/tx", tx, &ack); err != nil {
		return err
	}
	if ack != id {
		return errors.New("wrong transaction ID in receipt")
	}
	return nil
}
func (c Client) Preview(ctx context.Context, q MineRequest) (v mining.Preview, err error) {
	err = c.rpc.Request(ctx, "POST", "/api/preview", q, &v)
	return
}

// Mine acknowledges the start of a background job. Check node status for its
// eventual result.
//
// Mine 仅确认后台任务已启动，最终结果需要查询节点状态。
func (c Client) Mine(ctx context.Context, q MineRequest) error {
	return c.rpc.Request(ctx, "POST", "/api/mine", q, nil)
}
func (c Client) TxStatus(ctx context.Context, id ledger.Hash) (v TxStatus, err error) {
	err = c.rpc.Request(ctx, "GET", "/api/tx/"+id.String(), nil, &v)
	return
}
