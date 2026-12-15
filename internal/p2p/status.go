package p2p

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// PeerStatus separates the last contact from the last successful sync. Download
// counts include objects that pass the hash check even if local admission fails.
//
// PeerStatus 区分最近一次联系和最近一次成功同步。
// 下载计数包含通过哈希核对但未被本地接收的对象。
type PeerStatus struct {
	Address, State                           string
	LastContact, LastSync, LastSuccess       time.Time `json:",omitzero"`
	SuccessfulSyncs, FailedSyncs             uint64
	BlocksDownloaded, TransactionsDownloaded uint64
	LastError                                string `json:",omitempty"`
}

type peerStats struct {
	mu                   sync.Mutex
	view                 PeerStatus
	blocks, transactions atomic.Uint64
}

func (s *peerStats) observeResponse(reached bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if reached {
		s.view.State = "online"
		s.view.LastContact = time.Now().UTC()
	} else {
		s.view.State = "offline"
	}
}

// Shutdown cancellation is local. Counting it as a failed sync would misreport the
// peer's last result.
//
// 关闭节点引起的取消来自本地。把它计为失败会误报邻居最近一次同步的结果。
func (s *peerStats) finish(err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.view.LastSync = time.Now().UTC()
	if err != nil {
		s.view.FailedSyncs++
		s.view.LastError = err.Error()
	} else {
		s.view.SuccessfulSyncs++
		s.view.LastSuccess = s.view.LastSync
		s.view.LastError = ""
	}
}

// Status includes downloads from a round still in progress. Sync totals change only
// when the round ends.
//
// Status 包含当前轮次已经完成的下载，同步成功或失败的次数要等本轮结束才更新。
func (c Client) Status() PeerStatus {
	s := c.stats
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.view
	v.BlocksDownloaded = s.blocks.Load()
	v.TransactionsDownloaded = s.transactions.Load()
	return v
}
