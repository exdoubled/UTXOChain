package node

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"

	"utxochain/internal/filelock"
	"utxochain/internal/ledger"
	"utxochain/internal/mining"
	"utxochain/internal/p2p"
	"utxochain/internal/wallet"
)

// Client is used by both the CLI and the terminal UI. Signing keys stay in the caller's wallet.
type Client struct{ rpc p2p.Client }

func Dial(address string) (Client, error) { c, err := p2p.Connect(address); return Client{c}, err }
func (c Client) Status(ctx context.Context) (v Status, err error) {
	err = c.rpc.Request(ctx, "GET", "/api/status", nil, &v)
	return
}
func (c Client) Peers(ctx context.Context) (v []p2p.PeerStatus, err error) {
	err = c.rpc.Request(ctx, "GET", "/api/peers", nil, &v)
	return
}
func (c Client) Funds(ctx context.Context, address string) (v Funds, err error) {
	err = c.rpc.Request(ctx, "GET", "/api/funds?address="+url.QueryEscape(address), nil, &v)
	return
}
func (c Client) Send(ctx context.Context, dir, from, to string, amount, fee int64) (ledger.Hash, error) {
	return c.Submit(ctx, dir, wallet.Payment{From: from, To: to, Amount: amount, Fee: fee}, ledger.Hash{})
}

// Submit resumes an unresolved payment before considering a new set of inputs.
// A UI retry pins the ID even if another process already cleared the receipt.
func (c Client) Submit(ctx context.Context, dir string, p wallet.Payment, retry ledger.Hash) (ledger.Hash, error) {
	key, err := wallet.Load(dir, p.From)
	if err != nil {
		return retry, err
	}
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
		f, err := c.Funds(ctx, p.From)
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
func (c Client) Mine(ctx context.Context, q MineRequest) error {
	return c.rpc.Request(ctx, "POST", "/api/mine", q, nil)
}
func (c Client) TxStatus(ctx context.Context, id ledger.Hash) (v TxStatus, err error) {
	err = c.rpc.Request(ctx, "GET", "/api/tx/"+id.String(), nil, &v)
	return
}
