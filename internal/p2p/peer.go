// Package p2p exchanges validated block and transaction inventories between local peers.
package p2p

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"utxochain/internal/ledger"
)

type Inventory struct {
	Blocks, Transactions []ledger.Hash
	More                 bool
}

// ErrTxRejected marks a transaction the local mempool cannot currently admit.
// Other AcceptTx failures indicate a failed sync and must reach the caller.
var ErrTxRejected = errors.New("transaction rejected")

type Local interface {
	Locator() []ledger.Hash
	HasBlock(ledger.Hash) bool
	HasTx(ledger.Hash) bool
	AcceptBlock(ledger.Block) error
	AcceptTx(ledger.Transaction) error
}

const MaxMessage = 1024 * 1024

type Client struct {
	Base   string
	http   *http.Client
	cursor *atomic.Pointer[ledger.Hash]
	stats  *peerStats
}

func Connect(address string) (Client, error) {
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return Client{}, errors.New("expected a loopback HTTP address with port")
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || !ip.IsLoopback() || ip.Zone() != "" {
		return Client{}, errors.New("use a numeric loopback address")
	}
	endpoint, err := netip.ParseAddrPort(u.Host)
	if err != nil || endpoint.Port() == 0 {
		return Client{}, errors.New("invalid port")
	}
	base := "http://" + netip.AddrPortFrom(ip.Unmap(), endpoint.Port()).String()
	return Client{Base: base, http: &http.Client{Timeout: 5 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, cursor: new(atomic.Pointer[ledger.Hash]), stats: &peerStats{view: PeerStatus{Address: base, State: "unknown"}}}, nil
}

var transport = &http.Transport{DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext, IdleConnTimeout: 30 * time.Second}

type HTTPError struct {
	StatusCode      int
	Status, Message string
}

func (e *HTTPError) Error() string { return e.Status + ": " + e.Message }

func (c Client) Request(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) {
			c.stats.observeResponse(false)
		}
		return err
	}
	c.stats.observeResponse(true)
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return &HTTPError{resp.StatusCode, resp.Status, strings.TrimSpace(string(msg))}
	}
	if out == nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxMessage+1))
	if err != nil {
		return err
	}
	if len(data) > MaxMessage {
		return errors.New("oversized peer response")
	}
	return json.Unmarshal(data, out)
}

const PageSize = 32

// Sync follows the peer's active branch in bounded pages, then imports its pool in admission order.
func (c Client) Sync(ctx context.Context, local Local) (result error) {
	defer func() { c.stats.finish(result) }()
	locator := local.Locator()
	if last := c.cursor.Load(); last != nil && local.HasBlock(*last) {
		locator = append([]ledger.Hash{*last}, locator...)
	}
	for {
		var inv Inventory
		if err := c.Request(ctx, "POST", "/peer/inventory", locator, &inv); err != nil {
			return err
		}
		if len(inv.Blocks) > PageSize || len(inv.Transactions) > 256 || (inv.More && len(inv.Blocks) == 0) {
			return errors.New("invalid inventory")
		}
		for _, id := range inv.Blocks {
			if local.HasBlock(id) {
				c.cursor.Store(&id)
				continue
			}
			var b ledger.Block
			if err := c.Request(ctx, "GET", "/peer/block/"+id.String(), nil, &b); err != nil {
				return err
			}
			if b.Header.Hash() != id {
				return errors.New("wrong block in response")
			}
			c.stats.blocks.Add(1)
			if err := local.AcceptBlock(b); err != nil {
				return err
			}
			c.cursor.Store(&id)
		}
		if inv.More {
			cursor := inv.Blocks[len(inv.Blocks)-1]
			if len(locator) > 0 && locator[0] == cursor {
				return errors.New("peer sync stalled")
			}
			locator = append([]ledger.Hash{cursor}, local.Locator()...)
			continue
		}
		for _, id := range inv.Transactions {
			if local.HasTx(id) {
				continue
			}
			var tx ledger.Transaction
			if err := c.Request(ctx, "GET", "/peer/tx/"+id.String(), nil, &tx); err != nil {
				// Confirmation or eviction can invalidate an advertised pool entry.
				var response *HTTPError
				if errors.As(err, &response) && response.StatusCode == http.StatusNotFound {
					continue
				}
				return err
			}
			if tx.ID() != id {
				return errors.New("wrong transaction in response")
			}
			c.stats.transactions.Add(1)
			// Different chain tips may legitimately make a neighbor's transaction inapplicable.
			if err := local.AcceptTx(tx); err != nil && !errors.Is(err, ErrTxRejected) {
				return fmt.Errorf("accept peer transaction %s: %w", id, err)
			}
		}
		return nil
	}
}
