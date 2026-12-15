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

// Balance separates confirmed value from spendable value, which includes pending
// change and excludes inputs reserved by pending payments.
//
// Balance 区分已确认余额和可用余额。可用余额计入未确认找零，
// 并扣除待确认付款已经占用的输入。
type Balance struct {
	Confirmed int64
	Spendable int64
	UTXOs     int
}

// Funds pairs a confirmed balance with the spendable outputs from the same snapshot.
//
// Funds 提供同一快照下的已确认余额和可用输出列表。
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

// Hold one read lock across both scans so a newly mined payment cannot affect only
// one of the two totals.
//
// 两次遍历必须共用一次读锁，防止付款恰好被确认时只有一项余额反映了变化。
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

// Balance computes totals without copying or sorting individual outputs.
//
// Balance 只计算汇总值，避免复制和排序每笔输出。
func (e *Engine) Balance(address string) (Balance, error) {
	if !ledger.ValidAddress(address) {
		return Balance{}, errors.New("invalid address")
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	v, err := e.addressViewLocked(address, false)
	return v.Balance, err
}

// A payment can change spendable outputs without moving the tip. Include ordered
// pool IDs in the cache key and check it under the same lock as the tip.
//
// 新付款即使没有改变链头，也可能改变可用输出。缓存键必须包含有序的池内交易编号，
// 并在读取链头的同一把锁下核对。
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

// Funds returns a private copy of the sorted outputs so callers cannot change a
// cached page.
//
// Funds 返回有序输出的独立副本，防止调用方改动缓存中的分页数据。
func (e *Engine) Funds(address string) (Funds, error) {
	v, err := e.outputs(address)
	if err != nil {
		return Funds{}, err
	}
	return Funds{Confirmed: v.Confirmed, Available: slices.Clone(v.coins)}, nil
}

// Older clients have no cursor and would treat the first page as the entire wallet.
// Reject oversized replies rather than silently truncating the balance details.
//
// 旧客户端没有分页游标，会把第一页误当作完整钱包。响应过大时要明确报错，
// 避免静默截断余额明细。
func (v *addressView) replyLegacy(w http.ResponseWriter) {
	// Each transaction ID alone takes 64 hex digits. This lower bound avoids a large
	// allocation just to measure a reply we cannot send.
	// 仅交易编号就占 64 个十六进制字符。先用这个下界排除必然超限的响应，
	// 避免为了测量长度而分配大块内存。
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

// Funds fetches every page from one snapshot. If the snapshot changes twice during
// pagination the caller receives an error.
//
// Funds 从同一快照读取全部分页。若分页过程中快照连续两次发生变化，调用方会收到错误。
func (c Client) Funds(ctx context.Context, address string) (Funds, error) {
	return c.funds(ctx, address, 0)
}

// A zero target requests all outputs. A payment can stop once the largest outputs
// cover its amount and fee.
//
// 目标金额为零表示读取所有输出。付款时按金额从大到小取数，
// 达到付款额与手续费之和后即可停止。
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
			// Offsets refer to one sorted snapshot. A change may shift an output
			// across page boundaries, so discard every earlier page before retrying.
			// 偏移量只对原排序快照有效。输出可能因变化而跨页移动，
			// 重试前必须丢弃所有旧页。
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
