// Package p2p exchanges block and transaction inventories between local peers.
//
// p2p 包负责本机节点间的区块和交易清单交换。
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

// Inventory describes one page of missing blocks. A final page may also advertise
// pending transactions in dependency order.
//
// Inventory 表示一页待同步区块。最后一页还可以按依赖顺序列出待确认交易。
type Inventory struct {
	Blocks, Transactions []ledger.Hash
	More                 bool
}

// ErrTxRejected marks a payment that does not fit the local pool. Sync can skip it,
// but must propagate storage failures.
//
// ErrTxRejected 标记当前无法入池的付款。同步可以跳过这笔交易，但必须报告存储故障。
var ErrTxRejected = errors.New("transaction rejected")

// Local is the node state used by Sync. Downloaded objects go through the same
// admission rules as local submissions.
//
// Local 提供 Sync 所需的节点状态。下载的区块和交易与本地提交的对象遵循同一套接收规则。
type Local interface {
	Locator() []ledger.Hash
	HasBlock(ledger.Hash) bool
	HasTx(ledger.Hash) bool
	AcceptBlock(ledger.Block) error
	AcceptTx(ledger.Transaction) error
}

const MaxMessage = 1024 * 1024

// Client keeps a cursor and counters for one peer. Copies share this state across
// synchronization rounds.
//
// Client 为单个邻居维护游标和计数器。客户端副本共享这些状态，便于跨轮次续传。
type Client struct {
	Base   string
	http   *http.Client
	cursor *atomic.Pointer[ledger.Hash]
	stats  *peerStats
}

// Connect normalizes a numeric loopback endpoint so equivalent address forms can be
// deduplicated before polling.
//
// Connect 规范化数字形式的回环地址，便于轮询前合并同一端点的不同写法。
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

// HTTPError preserves the status code so callers can distinguish a missing object
// from a failed request.
//
// HTTPError 保留状态码，让调用方可以区分对象已消失和其他请求失败。
type HTTPError struct {
	StatusCode      int
	Status, Message string
}

func (e *HTTPError) Error() string { return e.Status + ": " + e.Message }

// Request records reachability separately from the operation result. Even an HTTP
// error response proves the peer answered.
//
// Request 分开记录连接状态与操作结果。即使 HTTP 状态码表示错误，收到响应也说明邻居可达。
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
		// Local cancellation tells us nothing about the peer. A timeout counts
		// as a failed request.
		// 本地主动取消请求时，无法据此判断邻居是否在线。请求超时则按失败处理。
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

// Sync follows the peer's active branch in bounded pages, then imports its pool in
// admission order. Each downloaded object is checked against its advertised hash.
//
// Sync 分页跟进邻居的主链，再按入池顺序同步待确认交易。
// 每个下载对象都要与清单中的哈希核对。
func (c Client) Sync(ctx context.Context, local Local) (result error) {
	defer func() { c.stats.finish(result) }()
	locator := local.Locator()
	// A downloaded fork may still be shorter than our main chain. Remember its last
	// block or the next round could request the same page again.
	// 刚下载的分支可能仍短于本地主链。记住该分支的最后一个块，避免下一轮重复请求同一页。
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
				// A transaction can be mined or evicted between listing and fetching
				// it. A missing entry must not hide the rest of the page.
				// 从获取清单到下载交易之间，交易可能已被打包或驱逐。
				// 单笔交易消失不应妨碍获取本页其余交易。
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
			// Different tips can make a valid peer transaction temporarily
			// inapplicable here.
			// 两端链头不同，邻居认可的交易在本地可能暂时无法入池。
			if err := local.AcceptTx(tx); err != nil && !errors.Is(err, ErrTxRejected) {
				return fmt.Errorf("accept peer transaction %s: %w", id, err)
			}
		}
		return nil
	}
}
