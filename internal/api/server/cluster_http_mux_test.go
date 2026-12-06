// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/ellanetworks/core/internal/db"
	ellaraft "github.com/ellanetworks/core/internal/raft"
)

// newTestDB creates a real SQLite-backed *db.Database for in-package tests.
func newTestDB(t *testing.T) *db.Database {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "test.db")

	testDB, err := db.NewDatabase(context.Background(), dbPath, ellaraft.FastTestConfig())
	if err != nil {
		t.Fatalf("create test db: %v", err)
	}

	if err := testDB.WaitUntilReady(t.Context()); err != nil {
		t.Fatalf("database never became ready: %v", err)
	}

	t.Cleanup(func() { _ = testDB.Close() })

	return testDB
}

// ctxWithPeerNodeID injects a peer node-id into the request context using
// the same key that peerNodeIDConnContext uses in production. Exists so
// in-package tests do not need to stand up a TLS connection.
func ctxWithPeerNodeID(ctx context.Context, nodeID string) context.Context {
	return context.WithValue(ctx, peerNodeIDCtxKey{}, nodeID)
}

func TestRemovedNodeFence_RejectsUnknownPeer(t *testing.T) {
	testDB := newTestDB(t)

	nextCalled := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nextCalled = true

		w.WriteHeader(http.StatusOK)
	})

	handler := removedNodeFence(testDB, next)

	req := httptest.NewRequestWithContext(
		ctxWithPeerNodeID(context.Background(), "42"),
		http.MethodPost, "/api/v1/subscribers", nil)
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)

	if w.Code != http.StatusGone {
		t.Fatalf("expected 410, got %d", w.Code)
	}

	if nextCalled {
		t.Fatal("next handler must not be called when peer is fenced")
	}
}

func TestRemovedNodeFence_AllowsCurrentMember(t *testing.T) {
	testDB := newTestDB(t)

	if err := testDB.UpsertClusterMember(context.Background(), &db.ClusterMember{
		NodeID:     "7",
		APIAddress: "127.0.0.1:9001",
	}); err != nil {
		t.Fatalf("seed cluster member: %v", err)
	}

	nextCalled := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nextCalled = true

		w.WriteHeader(http.StatusOK)
	})

	handler := removedNodeFence(testDB, next)

	req := httptest.NewRequestWithContext(
		ctxWithPeerNodeID(context.Background(), "7"),
		http.MethodPost, "/api/v1/subscribers", nil)
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	if !nextCalled {
		t.Fatal("expected next handler to be called for current member")
	}
}

func TestRemovedNodeFence_MissingPeerIdentity(t *testing.T) {
	testDB := newTestDB(t)

	nextCalled := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nextCalled = true

		w.WriteHeader(http.StatusOK)
	})

	handler := removedNodeFence(testDB, next)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/subscribers", nil)
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when peer identity missing, got %d", w.Code)
	}

	if nextCalled {
		t.Fatal("next handler must not be called without peer identity")
	}
}

func TestFenceRemovedPeers_AnswersGoneWithTheRemovedCode(t *testing.T) {
	nextCalled := false
	handler := fenceRemovedPeers(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nextCalled = true

		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequestWithContext(context.WithValue(context.Background(), removedPeerCtxKey{}, true), http.MethodGet, "/cluster/status", nil)
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)

	if w.Code != http.StatusGone {
		t.Fatalf("expected 410, got %d", w.Code)
	}

	var body ellaraft.ProposeForwardErrorBody
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatalf("decode body: %v", err)
	}

	if body.Code != ellaraft.ForwardCodeRemoved {
		t.Fatalf("code = %q, want %q", body.Code, ellaraft.ForwardCodeRemoved)
	}

	if nextCalled {
		t.Fatal("a removed peer must not reach the cluster handlers")
	}

	nextCalled = false
	w = httptest.NewRecorder()

	handler.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/cluster/status", nil))

	if w.Code != http.StatusOK || !nextCalled {
		t.Fatalf("a member must reach the cluster handlers, got %d", w.Code)
	}
}
