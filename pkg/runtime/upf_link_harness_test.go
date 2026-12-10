// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/upflink"
)

type linkCore struct {
	pool       *upfPool
	core       *upflink.CoreIdentity
	enrollment string
	stop       func()
}

func startLinkCore(t *testing.T, store *db.Database, dir string, reports poolReports, grace time.Duration, allowed []string, epoch string) *linkCore {
	t.Helper()

	core, err := upflink.LoadCore(dir)
	if err != nil {
		t.Fatal(err)
	}

	pool := newUPFPool(store, reports)
	pool.pin, pool.core, pool.epoch, pool.allowed, pool.grace = core.Pin, core, epoch, allowed, grace

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())

	var wg sync.WaitGroup

	wg.Go(func() {
		if err := upflink.ServeEnrollment(ctx, ln, core.EnrollmentTLS(), pool); err != nil {
			t.Error(err)
		}
	})
	wg.Go(func() { pool.watchWorkers(ctx, upflink.NewSupervisor(ctx, pool.connect), 50*time.Millisecond) })

	stop := sync.OnceFunc(func() {
		cancel()
		wg.Wait()
	})
	t.Cleanup(stop)

	return &linkCore{pool: pool, core: core, enrollment: ln.Addr().String(), stop: stop}
}

func workerIdentity(t *testing.T, stateDir, token string) (*upflink.WorkerIdentity, *upflink.ControllerTrust) {
	t.Helper()

	file := ""
	if token != "" {
		file = filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	trust := new(upflink.ControllerTrust)

	identity, err := upflink.LoadWorker(&config.UPFLink{StateDir: stateDir}, file, trust)
	if err != nil {
		t.Fatal(err)
	}

	return identity, trust
}

type linkWorker struct {
	t        *testing.T
	identity *upflink.WorkerIdentity
	trust    *upflink.ControllerTrust
	shared   *sharedWorker
	address  string
	changes  chan struct{}
	mu       sync.Mutex
	halt     func()
}

func startLinkWorker(t *testing.T, identity *upflink.WorkerIdentity, trust *upflink.ControllerTrust, shared *sharedWorker) *linkWorker {
	t.Helper()

	w := &linkWorker{t: t, identity: identity, trust: trust, shared: shared, changes: make(chan struct{}, 1)}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		shared.maintain(ctx, w.changes)
	}()

	t.Cleanup(func() {
		w.stopServing()
		cancel()
		<-done
	})

	w.serve("127.0.0.1:0")

	return w
}

func (w *linkWorker) serve(address string) {
	w.t.Helper()

	var lc net.ListenConfig

	ln, err := lc.Listen(w.t.Context(), "tcp", address)
	if err != nil {
		w.t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(w.t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		if err := upflink.ServeUserPlane(ctx, ln, w.identity.ServerTLS(), w.shared); err != nil {
			w.t.Error(err)
		}
	}()

	w.mu.Lock()
	w.address = ln.Addr().String()
	w.halt = sync.OnceFunc(func() {
		cancel()
		<-done
	})
	w.mu.Unlock()
}

func (w *linkWorker) stopServing() {
	w.mu.Lock()
	halt := w.halt
	w.mu.Unlock()

	if halt != nil {
		halt()
	}
}

func (w *linkWorker) restart() {
	w.stopServing()
	w.serve(w.address)
}

func (w *linkWorker) register(ctx context.Context, cores ...string) {
	registerWorker(ctx, cores, w.identity, w.address, w.trust)
}

func (w *linkWorker) announce() {
	select {
	case w.changes <- struct{}{}:
	default:
	}
}

func waitUntil(t *testing.T, ctx context.Context, what string, ok func() bool) {
	t.Helper()

	for !ok() {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out: %s", what)
		case <-time.After(5 * time.Millisecond):
		}
	}
}
