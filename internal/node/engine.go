// Package node coordinates the chain, transaction pool, miner and peer interfaces.
package node

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"sync"

	"utxochain/internal/chain"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
	"utxochain/internal/mining"
	"utxochain/internal/p2p"
	"utxochain/internal/storage"
	"utxochain/internal/wallet"
)

type Status struct {
	Height          uint64
	Tip             ledger.Hash
	Pending         int
	Mining          bool
	LastMiningError string
}
type Funds struct {
	Confirmed int64
	Available []wallet.Coin
}
type TxStatus struct {
	State  string
	Block  *ledger.Hash
	Height uint64
}

func (e *Engine) TransactionStatus(id ledger.Hash) TxStatus {
	e.mu.RLock()
	defer e.mu.RUnlock()
	h, active, found := e.chain.FindTx(id)
	if active {
		b := h.Hash()
		return TxStatus{"confirmed", &b, h.Height}
	}
	if _, ok := e.pool.Get(id); ok {
		return TxStatus{State: "pending"}
	}
	if found {
		b := h.Hash()
		return TxStatus{"side-branch", &b, h.Height}
	}
	return TxStatus{State: "unknown"}
}

type MineRequest struct {
	Address, Policy string
	Capacity        int
}
type Engine struct {
	mu      sync.RWMutex
	chain   *chain.Chain
	pool    *mempool.Pool
	store   *storage.Store
	cancel  context.CancelFunc
	workers sync.WaitGroup
	closed  bool
	lastErr string
}

func Open(dir string) (*Engine, error) {
	store, c, err := storage.Open(dir)
	if err != nil {
		return nil, err
	}
	pool := mempool.New(c.Coins())
	pending, err := store.Pending()
	if err == nil {
		for _, tx := range pending {
			if err = pool.Add(tx); err != nil {
				break
			}
		}
	}
	if err != nil {
		store.Close()
		return nil, fmt.Errorf("load pending transactions: %w", err)
	}
	return &Engine{store: store, chain: c, pool: pool}, nil
}
func (e *Engine) Close() error {
	e.mu.Lock()
	e.closed = true
	if e.cancel != nil {
		e.cancel()
	}
	e.mu.Unlock()
	e.workers.Wait()
	return e.store.Close()
}
func (e *Engine) Status() Status {
	e.mu.RLock()
	defer e.mu.RUnlock()
	tip := e.chain.Tip().Header
	return Status{tip.Height, tip.Hash(), e.pool.Len(), e.cancel != nil, e.lastErr}
}
func (e *Engine) Funds(address string) (Funds, error) {
	var f Funds
	if !ledger.ValidAddress(address) {
		return f, errors.New("invalid address")
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	for _, o := range e.chain.Coins() {
		if o.Address == address {
			if f.Confirmed > math.MaxInt64-o.Amount {
				return f, errors.New("balance overflow")
			}
			f.Confirmed += o.Amount
		}
	}
	for p, o := range e.pool.Available() {
		if o.Address == address {
			f.Available = append(f.Available, wallet.Coin{Point: p, Output: o})
		}
	}
	sort.Slice(f.Available, func(i, j int) bool {
		a, b := f.Available[i].Point, f.Available[j].Point
		if a.TxID == b.TxID {
			return a.Index < b.Index
		}
		return ledger.LessHash(a.TxID, b.TxID)
	})
	return f, nil
}
func cloneBlock(b ledger.Block) ledger.Block {
	b.Transactions = slices.Clone(b.Transactions)
	for i := range b.Transactions {
		b.Transactions[i] = b.Transactions[i].Clone()
	}
	return b
}
func (e *Engine) HasBlock(h ledger.Hash) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	_, ok := e.chain.Get(h)
	return ok
}
func (e *Engine) Block(h ledger.Hash) (ledger.Block, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	b, ok := e.chain.Get(h)
	return cloneBlock(b), ok
}
func (e *Engine) HasTx(h ledger.Hash) bool { _, ok := e.Tx(h); return ok }
func (e *Engine) Tx(h ledger.Hash) (ledger.Transaction, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.pool.Get(h)
}
func (e *Engine) AcceptTx(tx ledger.Transaction) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return errors.New("node stopped")
	}
	next := e.pool.Clone()
	err := next.Add(tx)
	if errors.Is(err, mempool.ErrKnown) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: %w", p2p.ErrTxRejected, err)
	}
	if err = e.store.SavePending(next.Transactions()); err != nil {
		return err
	}
	e.pool = next
	return nil
}
func (e *Engine) acceptLocked(b ledger.Block) error {
	if e.closed {
		return errors.New("node stopped")
	}
	var next *mempool.Pool
	change, err := e.chain.Accept(b, func(change chain.Change) error {
		if len(change.Connected) == 0 {
			return e.store.Save(change)
		}
		coins := e.chain.Coins()
		for _, v := range change.ActiveDelta.Spent {
			delete(coins, v.Point)
		}
		for _, v := range change.ActiveDelta.Created {
			coins[v.Point] = v.Output
		}
		next = e.pool.Clone()
		next.Rebuild(coins, change.Disconnected, change.Connected)
		items := next.Transactions()
		return e.store.SaveBlock(change, &items)
	})
	if errors.Is(err, chain.ErrKnown) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(change.Connected) > 0 {
		if e.cancel != nil {
			e.cancel()
		}
		e.pool = next
	}
	return nil
}
func (e *Engine) AcceptBlock(b ledger.Block) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.acceptLocked(cloneBlock(b))
}
func (e *Engine) Locator() []ledger.Hash {
	e.mu.RLock()
	defer e.mu.RUnlock()
	path := e.chain.Path(e.chain.Tip().Header.Hash())
	out := []ledger.Hash{}
	for i, step := len(path)-1, 1; i > 0; i -= step {
		out = append(out, path[i])
		if len(out) >= 8 {
			step *= 2
		}
	}
	return append(out, path[0])
}
func (e *Engine) Inventory(locator []ledger.Hash) (p2p.Inventory, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	known := map[ledger.Hash]bool{}
	for _, h := range locator {
		known[h] = true
	}
	path := e.chain.Path(e.chain.Tip().Header.Hash())
	i := len(path) - 1
	for i >= 0 && !known[path[i]] {
		i--
	}
	if i < 0 {
		return p2p.Inventory{}, errors.New("no common genesis")
	}
	next := i + 1
	end := min(next+p2p.PageSize, len(path))
	v := p2p.Inventory{Blocks: path[next:end], More: end < len(path)}
	if !v.More {
		v.Transactions = e.pool.IDs()
	}
	return v, nil
}
func (e *Engine) Preview(q MineRequest) (mining.Preview, error) {
	return e.preview(context.Background(), q)
}
func (e *Engine) preview(ctx context.Context, q MineRequest) (mining.Preview, error) {
	parent, entries := e.templateSnapshot()
	return mining.PreviewContext(ctx, parent, entries, q.Address, q.Policy, q.Capacity)
}
func (e *Engine) StartMine(q MineRequest) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return errors.New("node stopped")
	}
	if e.cancel != nil {
		return errors.New("miner busy")
	}
	parent := e.chain.Tip().Header
	entries := e.pool.Entries()
	// Validate policy, address and capacity before starting the asynchronous job.
	if _, _, err := mining.Build(parent, nil, q.Address, q.Policy, q.Capacity); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.lastErr = ""
	e.workers.Add(1)
	go func() {
		defer e.workers.Done()
		defer cancel()
		b, _, err := mining.BuildContext(ctx, parent, entries, q.Address, q.Policy, q.Capacity)
		if err == nil {
			err = ledger.Mine(ctx, &b)
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		if err == nil && ctx.Err() == nil && e.chain.Tip().Header == parent {
			err = e.acceptLocked(b)
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			e.lastErr = err.Error()
		}
		e.cancel = nil
	}()
	return nil
}
