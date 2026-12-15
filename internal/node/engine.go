// Package node coordinates the chain, transaction pool, miner and peer interfaces.
//
// node 包协调主链、交易池、矿工与邻居同步接口。
package node

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"utxochain/internal/chain"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
	"utxochain/internal/mining"
	"utxochain/internal/p2p"
	"utxochain/internal/storage"
)

// Status captures the active tip, pool size and miner state under one read lock.
//
// Status 记录在同一次读锁内取得的链头、交易池大小和挖矿状态。
type Status struct {
	Height          uint64
	Tip             ledger.Hash
	Pending         int
	Mining          bool
	LastMiningError string
}

// TxStatus includes a block reference for confirmed and side-branch transactions. A
// missing reference is normal while a payment is pending.
//
// TxStatus 为主链和侧链中的交易提供区块引用。待确认交易还没有区块引用，属于正常情况。
type TxStatus struct {
	State  string
	Block  *ledger.Hash
	Height uint64
}

// TransactionStatus prefers a pending payment over its old side-branch confirmation.
// A reorg can put the transaction back in the pool while the old block is still
// stored.
//
// TransactionStatus 优先报告重新入池的待确认状态。主链重组后，
// 原区块可能仍保存在侧链上，而交易已回到交易池。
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

// MineRequest uses the same reward address, policy and whole-block byte limit for
// preview and mining.
//
// MineRequest 为预览与挖矿提供统一的奖励地址、选择策略和整块字节上限。
type MineRequest struct {
	Address, Policy string
	Capacity        int
}

// Engine serializes writes to the chain and pool. Readers must see the tip and the
// pool reconciled against that tip together.
//
// Engine 串行处理主链和交易池的更新，保证读者看到的交易池与同一时刻的链头一致。
type Engine struct {
	mu      sync.RWMutex
	chain   *chain.Chain
	pool    *mempool.Pool
	store   *storage.Store
	cancel  context.CancelFunc
	workers sync.WaitGroup
	closed  bool
	lastErr string

	lastFunds atomic.Pointer[addressView]
}

// Open restores the chain first. Replaying pending payments in their saved order
// makes unconfirmed change available to later spends.
//
// Open 先恢复主链，再按保存的顺序逐笔恢复待确认交易，
// 使后续交易能花费前面产生的未确认找零。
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

// Close cancels mining and waits for the worker before closing the database.
//
// Close 先取消挖矿，等后台任务退出后再关闭数据库。
func (e *Engine) Close() error {
	e.mu.Lock()
	e.closed = true
	if e.cancel != nil {
		e.cancel()
	}
	// The miner needs this lock to finish. Waiting while holding it would deadlock.
	// 矿工退出前还要获取这把锁。若持锁等待矿工结束，双方就会死锁。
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

// Block returns a deep copy so callers can inspect transaction bytes after releasing
// the read lock.
//
// Block 返回深拷贝，调用方在读锁释放后也能独立读取交易数据。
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

// AcceptTx treats a transaction already in the pool as a successful retry. Only
// validation failures carry p2p.ErrTxRejected. Storage errors must reach the caller.
//
// AcceptTx 将重复提交池内交易视为重试成功。只有入池校验失败才标记为 p2p.ErrTxRejected，
// 存储错误必须传给调用方。
func (e *Engine) AcceptTx(tx ledger.Transaction) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return errors.New("node stopped")
	}
	// Adding one payment may evict several others. Stage both changes on a clone so
	// a failed save preserves the original pool.
	// 接收一笔付款可能同时驱逐多笔旧交易。先在副本上完成这两种变更，
	// 保存失败时原交易池仍然完整。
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

// acceptLocked requires the write lock. The chain invokes the callback before
// publishing its new tip, so the reconciled pool can commit in the same transaction.
//
// acceptLocked 要求调用方持有写锁。主链在公布新链头前执行回调，
// 使重建后的交易池能随区块一起提交。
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

// AcceptBlock accepts valid side branches too. Only a change of active tip
// invalidates the current mining job.
//
// AcceptBlock 也接收有效的侧链块。只有主链头发生变化，当前挖矿任务才会失效。
func (e *Engine) AcceptBlock(b ledger.Block) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.acceptLocked(cloneBlock(b))
}

// Locator samples recent blocks densely to find short forks, then doubles the stride
// to bound the request size on long chains.
//
// Locator 逐个列出近期区块以定位短分叉，再将间隔逐步加倍，限制长链同步时的请求大小。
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

// Inventory starts after the newest matching block on the active chain. Pending IDs
// appear only on the last page because their inputs may come from the missing
// blocks.
//
// Inventory 从主链上最新的匹配区块之后开始返回清单。
// 待确认交易的输入可能来自尚未同步的区块，因此只在末页附带交易编号。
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

// Preview takes a fresh snapshot. A subsequent mining request may select different
// transactions if the pool or tip changes.
//
// Preview 使用当前快照。若随后交易池或链头发生变化，实际挖矿选中的交易也可能不同。
func (e *Engine) Preview(q MineRequest) (mining.Preview, error) {
	return e.preview(context.Background(), q)
}
func (e *Engine) preview(ctx context.Context, q MineRequest) (mining.Preview, error) {
	parent, entries := e.templateSnapshot()
	return mining.PreviewContext(ctx, parent, entries, q.Address, q.Policy, q.Capacity)
}

// StartMine starts one asynchronous attempt. A nil error means the job started.
// Status reports completion and any mining error.
//
// StartMine 启动一轮异步挖矿。返回 nil 只表示任务已启动，
// 完成情况和挖矿错误可通过 Status 查询。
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
	// An empty template checks the request synchronously without running transaction
	// selection under the write lock.
	// 利用空模板同步检查请求参数，避免在写锁内执行交易选择算法。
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
		// A peer can advance the chain between finding a proof and acquiring the
		// lock. Recheck the parent before committing our result.
		// 找到有效证明后到重新获得锁之前，邻居可能已推进主链。
		// 提交本地结果前必须再次核对父块。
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
