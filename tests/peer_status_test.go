package tests

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
	"utxochain/internal/node"
	"utxochain/internal/p2p"
)

// TestPeerReachabilityAndSyncAreIndependent distinguishes a peer that replies with
// an error from a peer that never replies.
//
// TestPeerReachabilityAndSyncAreIndependent 区分邻居返回错误响应和邻居没有响应这两种情
// 况。
func TestPeerReachabilityAndSyncAreIndependent(t *testing.T) {
	n, err := node.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	slow, entered, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-slow:
			close(entered)
			<-release
		default:
			http.Error(w, "busy", http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	defer close(release)
	c, err := p2p.Connect(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	copy := c
	if copy.Status().State != "unknown" {
		t.Fatal(copy.Status())
	}
	if err = c.Sync(context.Background(), n); err == nil {
		t.Fatal("expected peer busy")
	}
	st := copy.Status()
	if st.State != "online" || st.FailedSyncs != 1 || st.LastContact.IsZero() || !st.LastSuccess.IsZero() {
		t.Fatal(st)
	}
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if err = c.Sync(canceled, n); !errors.Is(err, context.Canceled) || copy.Status() != st {
		t.Fatal("explicit cancellation changed peer status", err, copy.Status())
	}
	checkDeadline := func(ctx context.Context) {
		t.Helper()
		before := copy.Status()
		err := c.Sync(ctx, n)
		after := copy.Status()
		if !errors.Is(err, context.DeadlineExceeded) || after.State != "offline" || after.FailedSyncs != before.FailedSyncs+1 || after.LastError != err.Error() || !after.LastContact.Equal(before.LastContact) {
			t.Fatal("deadline was not recorded as an offline sync failure", err, after)
		}
	}
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Minute))
	defer cancel()
	checkDeadline(expired)
	// Restore the online state first so the timeout must cause a visible transition.
	// 先恢复在线状态，才能验证随后的超时确实触发了状态切换。
	if err = c.Sync(context.Background(), n); err == nil || copy.Status().State != "online" {
		t.Fatal("expected a reachable peer returning 503", err, copy.Status())
	}
	close(slow)
	live, end := context.WithTimeout(context.Background(), time.Second)
	defer end()
	checkDeadline(live)
	select {
	case <-entered:
	default:
		t.Fatal("timeout occurred before the request reached the peer")
	}
	v4, err := p2p.Connect("127.0.0.1:12345")
	if err != nil {
		t.Fatal(err)
	}
	mapped, err := p2p.Connect("[::ffff:127.0.0.1]:12345")
	if err != nil || mapped.Base != v4.Base {
		t.Fatal(mapped.Base, err)
	}
}
