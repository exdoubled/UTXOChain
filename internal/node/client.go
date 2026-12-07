package node

import (
	"context"
	"net/url"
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
	key, err := wallet.Load(dir, from)
	if err != nil {
		return ledger.Hash{}, err
	}
	f, err := c.Funds(ctx, from)
	if err != nil {
		return ledger.Hash{}, err
	}
	tx, err := wallet.Pay(key, f.Available, to, amount, fee)
	if err != nil {
		return ledger.Hash{}, err
	}
	var id ledger.Hash
	err = c.rpc.Request(ctx, "POST", "/api/tx", tx, &id)
	return id, err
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
