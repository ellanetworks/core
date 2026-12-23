// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package raft

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/cluster/listener"
)

type removedPeerKey struct{}

func wireRemovalFence(t *testing.T, tc *TestCluster) {
	t.Helper()

	tc.WireHandlers([]string{listener.ALPNHTTP}, func(_ int, _ *Manager, ln *listener.Listener) {
		cl := newTestConnListener()
		srv := &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if removed, _ := r.Context().Value(removedPeerKey{}).(bool); removed {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusGone)
					_, _ = w.Write([]byte(`{"error":"this node was removed from the cluster","code":"removed"}`))

					return
				}

				w.WriteHeader(http.StatusOK)
			}),
			ConnContext: func(ctx context.Context, c net.Conn) context.Context {
				if oc, ok := c.(*testOpaqueConn); ok {
					return context.WithValue(ctx, removedPeerKey{}, listener.Removed(oc.Conn))
				}

				return ctx
			},
		}

		ln.Register(listener.ALPNHTTP, cl.enqueue)

		go func() { _ = srv.Serve(cl) }()

		t.Cleanup(func() {
			_ = cl.Close()
			_ = srv.Close()
		})
	})
}

func followerIndex(tc *TestCluster) int {
	for i, m := range tc.Nodes {
		if !m.IsLeader() {
			return i
		}
	}

	return -1
}

func TestRemovedNodeThatMissedItsRemovalLearnsItFromAPeer(t *testing.T) {
	tc := SetupTestClusterWithAppliers(t, 3, func() Applier { return newTestApplier(t) })
	wireRemovalFence(t, tc)

	leader := tc.Leader()
	if leader == nil {
		t.Fatal("no leader")
	}

	victimIdx := followerIndex(tc)
	victim := tc.Nodes[victimIdx]

	if err := leader.DemoteVoter(victim.RaftID()); err != nil {
		t.Fatalf("demote: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)

	for {
		servers := victim.Servers()
		if slices.ContainsFunc(servers, func(s Server) bool {
			return s.NodeID == victim.RaftID() && s.Suffrage == "nonvoter"
		}) {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("the victim never learned it was demoted: servers = %+v", servers)
		}

		time.Sleep(10 * time.Millisecond)
	}

	tc.Isolate(victimIdx)

	if err := leader.RemoveServer(victim.RaftID()); err != nil {
		t.Fatalf("remove: %v", err)
	}

	tc.Tombstone(victimIdx)
	tc.Heal()

	select {
	case <-victim.Removed():
	case <-time.After(3 * removalProbeInterval):
		t.Fatal("the removed node never learned it was removed")
	}

	if err := CheckNotRemoved(tc.DataDir(victimIdx)); !errors.Is(err, ErrRemoved) {
		t.Fatalf("CheckNotRemoved after removal = %v, want ErrRemoved", err)
	}

	for i, m := range tc.Nodes {
		if i == victimIdx {
			continue
		}

		select {
		case <-m.Removed():
			t.Fatalf("node %s was fenced but was never removed", m.RaftID())
		default:
		}
	}
}

func TestMarkRemovedPersistsAndIsIdempotent(t *testing.T) {
	m := &Manager{dataDir: t.TempDir(), removed: make(chan struct{})}

	if err := CheckNotRemoved(m.dataDir); err != nil {
		t.Fatalf("CheckNotRemoved before removal = %v", err)
	}

	m.MarkRemoved("test")
	m.MarkRemoved("test again")

	select {
	case <-m.Removed():
	default:
		t.Fatal("MarkRemoved did not signal Removed")
	}

	if err := CheckNotRemoved(m.dataDir); !errors.Is(err, ErrRemoved) {
		t.Fatalf("CheckNotRemoved after removal = %v, want ErrRemoved", err)
	}
}

func TestOnlyAGoneAnswerWithTheRemovedCodeMeansRemoved(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   bool
	}{
		{http.StatusGone, `{"error":"removed","code":"removed"}`, true},
		{http.StatusGone, `{"error":"gone"}`, false},
		{http.StatusNotFound, `{"error":"removed","code":"removed"}`, false},
		{http.StatusGone, `not json`, false},
	}

	for _, c := range cases {
		if got := removedAnswer(c.status, []byte(c.body)); got != c.want {
			t.Errorf("removedAnswer(%d, %s) = %v, want %v", c.status, c.body, got, c.want)
		}
	}
}
