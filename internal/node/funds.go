package node

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"utxochain/internal/ledger"
	"utxochain/internal/p2p"
	"utxochain/internal/wallet"
)

type Balance struct {
	Confirmed int64
	Spendable int64
	UTXOs     int
}

type Funds struct {
	Confirmed int64
	Available []wallet.Coin
}

const fundsPageSize = 256

type fundsPage struct {
	Funds
	Snapshot ledger.Hash
	Total    int
}

type addressView struct {
	Balance
	coins    []wallet.Coin
	snapshot ledger.Hash
}

// The caller holds e.mu for both balances. Summaries neither copy nor sort outputs.
func (e *Engine) addressViewLocked(address string, details bool) (addressView, error) {
	var v addressView
	for _, o := range e.chain.Unspent() {
		if o.Address != address {
			continue
		}
		if v.Confirmed > math.MaxInt64-o.Amount {
			return addressView{}, errors.New("balance overflow")
		}
		v.Confirmed += o.Amount
	}
	for p, o := range e.pool.Spendable() {
		if o.Address != address {
			continue
		}
		if v.Spendable > math.MaxInt64-o.Amount {
			return addressView{}, errors.New("balance overflow")
		}
		v.Spendable += o.Amount
		v.UTXOs++
		if details {
			v.coins = append(v.coins, wallet.Coin{Point: p, Output: o})
		}
	}
	return v, nil
}

func (e *Engine) Balance(address string) (Balance, error) {
	if !ledger.ValidAddress(address) {
		return Balance{}, errors.New("invalid address")
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	v, err := e.addressViewLocked(address, false)
	return v.Balance, err
}

// Retain just one immutable multi-page view. Validate its identity under
// the read lock even on a cache hit, then sort new copies outside the lock.
func (e *Engine) outputs(address string) (*addressView, error) {
	if !ledger.ValidAddress(address) {
		return nil, errors.New("invalid address")
	}
	e.mu.RLock()
	tip := e.chain.Tip().Header.Hash()
	key := append([]byte(address), tip[:]...)
	for _, id := range e.pool.IDs() {
		key = append(key, id[:]...)
	}
	snapshot := ledger.Digest(key)
	if cached := e.lastFunds.Load(); cached != nil && cached.snapshot == snapshot {
		e.mu.RUnlock()
		return cached, nil
	}
	v, err := e.addressViewLocked(address, true)
	e.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	v.snapshot = snapshot
	wallet.SortCoins(v.coins)
	if v.UTXOs > fundsPageSize {
		e.lastFunds.Store(&v)
	}
	return &v, nil
}

func (e *Engine) Funds(address string) (Funds, error) {
	v, err := e.outputs(address)
	if err != nil {
		return Funds{}, err
	}
	return Funds{Confirmed: v.Confirmed, Available: slices.Clone(v.coins)}, nil
}

// Old clients do not send an offset and cannot tell a page from a complete list.
func (v *addressView) replyLegacy(w http.ResponseWriter) {
	// A hex transaction ID alone takes 64 bytes. Bound the encoding work
	// before checking the exact JSON size for smaller wallets.
	if v.UTXOs <= p2p.MaxMessage/64 {
		data, err := json.Marshal(Funds{Confirmed: v.Confirmed, Available: v.coins})
		if err != nil {
			http.Error(w, "cannot encode funds", http.StatusInternalServerError)
			return
		}
		if len(data) <= p2p.MaxMessage {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(data)
			return
		}
	}
	http.Error(w, "update the client to paginate this large wallet", http.StatusRequestEntityTooLarge)
}

func (e *Engine) serveFunds(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	offset := 0
	var snapshot ledger.Hash
	if q.Has("offset") || q.Has("snapshot") {
		var err error
		offset, err = strconv.Atoi(q.Get("offset"))
		if err != nil || offset < 0 || offset%fundsPageSize != 0 ||
			(offset == 0 && q.Has("snapshot")) ||
			(offset > 0 && snapshot.UnmarshalText([]byte(q.Get("snapshot"))) != nil) {
			http.Error(w, "invalid funds cursor", http.StatusBadRequest)
			return
		}
	}
	v, err := e.outputs(q.Get("address"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !q.Has("offset") {
		v.replyLegacy(w)
		return
	}
	if offset > 0 && snapshot != v.snapshot {
		http.Error(w, "funds changed during pagination", http.StatusConflict)
		return
	}
	if offset > 0 && offset >= v.UTXOs {
		http.Error(w, "funds offset out of range", http.StatusBadRequest)
		return
	}
	items := v.coins[offset:min(offset+fundsPageSize, v.UTXOs)]
	reply(w, http.StatusOK, fundsPage{Funds: Funds{Confirmed: v.Confirmed, Available: items}, Snapshot: v.snapshot, Total: v.UTXOs})
}

func (c Client) Balance(ctx context.Context, address string) (v Balance, err error) {
	err = c.rpc.Request(ctx, "GET", "/api/balance?address="+url.QueryEscape(address), nil, &v)
	return
}

func (c Client) Funds(ctx context.Context, address string) (Funds, error) {
	return c.funds(ctx, address, 0)
}

// A zero target requests all pages. Signing can stop once the largest outputs cover the payment.
func (c Client) funds(ctx context.Context, address string, target int64) (Funds, error) {
	base := "/api/funds?address=" + url.QueryEscape(address)
	var f Funds
	var snapshot ledger.Hash
	var total int
	need := target
	restarted := false
	for {
		offset := len(f.Available)
		path := base + "&offset=" + strconv.Itoa(offset)
		if offset > 0 {
			path += "&snapshot=" + snapshot.String()
		}
		var page fundsPage
		if err := c.rpc.Request(ctx, "GET", path, nil, &page); err != nil {
			var response *p2p.HTTPError
			if !restarted && offset > 0 && errors.As(err, &response) && response.StatusCode == http.StatusConflict {
				f = Funds{}
				need = target
				restarted = true
				continue
			}
			return Funds{}, err
		}
		if offset == 0 {
			snapshot, total, f.Confirmed = page.Snapshot, page.Total, page.Confirmed
		}
		if page.Snapshot != snapshot || page.Total != total || page.Confirmed != f.Confirmed || len(page.Available) != min(fundsPageSize, total-offset) {
			return Funds{}, errors.New("invalid funds page")
		}
		for _, coin := range page.Available {
			if coin.Output.Amount <= 0 || coin.Output.Address != address {
				return Funds{}, errors.New("invalid spendable output")
			}
			f.Available = append(f.Available, coin)
			if target > 0 {
				need -= coin.Output.Amount
				if need <= 0 {
					return f, nil
				}
			}
		}
		if len(f.Available) == total {
			return f, nil
		}
	}
}
