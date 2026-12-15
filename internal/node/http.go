package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"utxochain/internal/ledger"
	"utxochain/internal/p2p"
)

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Accept a single JSON value per request. A second value would otherwise be ignored
// even though the caller sent more data.
//
// 每个请求只接受一个 JSON 值，避免解码器只处理第一个值而忽略调用方追加的内容。
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, p2p.MaxMessage)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), 400)
		return false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		http.Error(w, "expected one JSON value", 400)
		return false
	}
	return true
}
func requestHash(w http.ResponseWriter, r *http.Request) (ledger.Hash, bool) {
	var h ledger.Hash
	if err := h.UnmarshalText([]byte(r.PathValue("hash"))); err != nil {
		http.Error(w, "invalid hash", 400)
		return h, false
	}
	return h, true
}

// Handler exposes the node API without starting the background peer loops.
//
// Handler 提供节点的 HTTP 接口，不启动后台邻居同步任务。
func (e *Engine) Handler() http.Handler {
	return e.handler(nil)
}

func (e *Engine) handler(peers []p2p.Client) http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/peers", func(w http.ResponseWriter, r *http.Request) {
		list := make([]p2p.PeerStatus, 0, len(peers))
		for _, peer := range peers {
			list = append(list, peer.Status())
		}
		reply(w, http.StatusOK, list)
	})
	m.HandleFunc("GET /api/tx/{hash}", func(w http.ResponseWriter, r *http.Request) {
		id, ok := requestHash(w, r)
		if ok {
			reply(w, 200, e.TransactionStatus(id))
		}
	})
	m.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) { reply(w, 200, e.Status()) })
	m.HandleFunc("GET /api/funds", e.serveFunds)
	m.HandleFunc("GET /api/balance", func(w http.ResponseWriter, r *http.Request) {
		f, err := e.Balance(r.URL.Query().Get("address"))
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		reply(w, 200, f)
	})
	m.HandleFunc("POST /api/tx", func(w http.ResponseWriter, r *http.Request) {
		var tx ledger.Transaction
		if !decode(w, r, &tx) {
			return
		}
		if err := e.AcceptTx(tx); err != nil {
			// Clients may clear a new payment receipt on a definite rejection. A
			// local write failure must remain distinguishable from that case.
			// 新付款被明确拒绝时，客户端可以清除回执。本地写盘失败必须与这种情况区分开。
			if errors.Is(err, p2p.ErrTxRejected) {
				http.Error(w, err.Error(), http.StatusBadRequest)
			} else {
				slog.Error("accept transaction", "error", err)
				http.Error(w, "could not save transaction", http.StatusInternalServerError)
			}
			return
		}
		reply(w, 200, tx.ID())
	})
	m.HandleFunc("POST /api/compare", func(w http.ResponseWriter, r *http.Request) {
		var q CompareRequest
		if !decode(w, r, &q) {
			return
		}
		v, err := e.compare(r.Context(), q)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reply(w, http.StatusOK, v)
	})
	m.HandleFunc("POST /api/preview", func(w http.ResponseWriter, r *http.Request) {
		var q MineRequest
		if !decode(w, r, &q) {
			return
		}
		p, err := e.preview(r.Context(), q)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		reply(w, 200, p)
	})
	m.HandleFunc("POST /api/mine", func(w http.ResponseWriter, r *http.Request) {
		var q MineRequest
		if !decode(w, r, &q) {
			return
		}
		if err := e.StartMine(q); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		reply(w, 202, "mining started")
	})
	m.HandleFunc("POST /peer/inventory", func(w http.ResponseWriter, r *http.Request) {
		var loc []ledger.Hash
		if !decode(w, r, &loc) {
			return
		}
		if len(loc) > 128 {
			http.Error(w, "too many locator entries", 400)
			return
		}
		inv, err := e.Inventory(loc)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		reply(w, 200, inv)
	})
	m.HandleFunc("GET /peer/block/{hash}", func(w http.ResponseWriter, r *http.Request) {
		h, ok := requestHash(w, r)
		if !ok {
			return
		}
		b, ok := e.Block(h)
		if !ok {
			http.NotFound(w, r)
			return
		}
		reply(w, 200, b)
	})
	m.HandleFunc("GET /peer/tx/{hash}", func(w http.ResponseWriter, r *http.Request) {
		h, ok := requestHash(w, r)
		if !ok {
			return
		}
		tx, ok := e.Tx(h)
		if !ok {
			http.NotFound(w, r)
			return
		}
		reply(w, 200, tx)
	})
	return m
}

// Serve runs a loopback node. Each distinct neighbor has its own sequential sync
// loop so a slow peer cannot delay another peer's next round.
//
// Serve 启动回环地址上的节点。每个不同的邻居都有独立的串行同步循环，
// 慢邻居不会阻塞其他邻居的轮询。
func Serve(ctx context.Context, dir, listen string, peers []string) error {
	local, err := p2p.Connect(listen)
	if err != nil {
		return err
	}
	var targets []p2p.Client
	seen := map[string]bool{local.Base: true}
	for _, addr := range peers {
		c, err := p2p.Connect(addr)
		if err != nil {
			return err
		}
		if !seen[c.Base] {
			seen[c.Base] = true
			targets = append(targets, c)
		}
	}
	ln, err := net.Listen("tcp", strings.TrimPrefix(local.Base, "http://"))
	if err != nil {
		return err
	}
	defer ln.Close()
	e, err := Open(dir)
	if err != nil {
		return err
	}
	defer e.Close()
	server := &http.Server{Handler: e.handler(targets), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second}
	run, stop := context.WithCancel(ctx)
	defer stop()
	var wg sync.WaitGroup
	for _, peer := range targets {
		wg.Add(1)
		go func(c p2p.Client) {
			defer wg.Done()
			timer := time.NewTicker(time.Second)
			defer timer.Stop()
			for {
				call, cancel := context.WithTimeout(run, 12*time.Second)
				err := c.Sync(call, e)
				cancel()
				if err != nil && run.Err() == nil {
					slog.Debug("peer sync", "peer", c.Base, "error", err)
				}
				select {
				case <-run.Done():
					return
				case <-timer.C:
				}
			}
		}(peer)
	}
	result := make(chan error, 1)
	go func() { result <- server.Serve(ln) }()
	slog.Info("node ready", "address", listen, "data", dir, "peers", len(targets))
	select {
	case <-ctx.Done():
	case err = <-result:
	}
	// Stop outbound sync before closing the engine. In-flight requests may still
	// need the database while the server drains.
	// 关闭引擎前先停止向邻居发起同步。服务器等待在途请求结束时，
	// 这些请求仍可能需要访问数据库。
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if closeErr := server.Shutdown(shutdown); closeErr != nil {
		server.Close()
		wg.Wait()
		return fmt.Errorf("HTTP shutdown: %w", closeErr)
	}
	wg.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
