package p2p

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// PeerStatus describes this process's pull traffic to one configured neighbor.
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

func (c Client) Status() PeerStatus {
	s := c.stats
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.view
	v.BlocksDownloaded = s.blocks.Load()
	v.TransactionsDownloaded = s.transactions.Load()
	return v
}
