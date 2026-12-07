// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/upflink"
)

type recordedRuns struct {
	mu     sync.Mutex
	active map[upflink.WorkerAddress]bool
}

func (r *recordedRuns) run(ctx context.Context, w upflink.WorkerAddress) error {
	r.mu.Lock()
	r.active[w] = true
	r.mu.Unlock()

	<-ctx.Done()

	r.mu.Lock()
	delete(r.active, w)
	r.mu.Unlock()

	return ctx.Err()
}

func (r *recordedRuns) connected() []upflink.WorkerAddress {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]upflink.WorkerAddress, 0, len(r.active))
	for w := range r.active {
		out = append(out, w)
	}

	return out
}

func TestWorkerRegistrationDrivesCoreConnections(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	store := newTestDB(t)

	core, err := upflink.LoadCore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	pool := newUPFPool(store, nil)
	pool.pin = core.Pin

	invitation, err := pool.inviter(core.Pin, nil)(ctx, "edge")
	if err != nil {
		t.Fatal(err)
	}

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(invitation.Token), 0o600); err != nil {
		t.Fatal(err)
	}

	worker := func() (*upflink.WorkerIdentity, *upflink.ControllerTrust) {
		t.Helper()

		trust := new(upflink.ControllerTrust)

		w, err := upflink.LoadWorker(&config.UPFLink{StateDir: t.TempDir()}, tokenFile, trust)
		if err != nil {
			t.Fatal(err)
		}

		return w, trust
	}
	edge, trust := worker()

	var lc net.ListenConfig

	l, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	served := make(chan error, 1)
	serveCtx, stopServing := context.WithCancel(ctx)

	go func() { served <- upflink.ServeEnrollment(serveCtx, l, core.EnrollmentTLS(), pool) }()

	defer func() {
		stopServing()

		if err := <-served; err != nil {
			t.Error(err)
		}
	}()

	endpoint := l.Addr().String()
	register := func(w *upflink.WorkerIdentity, address, token string) (upflink.ControllerSet, string, error) {
		return upflink.Register(ctx, endpoint, w.EnrollmentTLS(), w.Name, address, token)
	}

	if _, _, err := register(edge, "192.0.2.10:9443", ""); !errors.Is(err, upflink.ErrEnrollmentRequired) {
		t.Fatalf("registration before enrollment: %v", err)
	}

	set, pin, err := register(edge, "192.0.2.10:9443", invitation.Token)
	if err != nil || pin != core.Pin || !slices.Contains(set.Pins, core.Pin) {
		t.Fatalf("enrollment: %+v %q %v", set, pin, err)
	}

	if err := trust.Update(pin, set); err != nil {
		t.Fatalf("the worker could not adopt the controller set: %v", err)
	}

	enrolled := func(want ...upflink.WorkerAddress) {
		t.Helper()

		got, err := pool.enrolledWorkers(ctx)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("enrolled workers %+v %v, want %+v", got, err, want)
		}
	}
	at := func(address string) upflink.WorkerAddress {
		return upflink.WorkerAddress{Name: "edge", Pin: edge.Pin, Address: address}
	}

	enrolled(at("192.0.2.10:9443"))

	if _, _, err := register(edge, "192.0.2.11:9443", ""); err != nil {
		t.Fatal(err)
	}

	if _, _, err := register(edge, "192.0.2.12:9443", invitation.Token); err != nil {
		t.Fatalf("a retry after a lost reply was refused: %v", err)
	}

	enrolled(at("192.0.2.12:9443"))

	impostor, _ := worker()
	if _, _, err := register(impostor, "192.0.2.66:9443", invitation.Token); !errors.Is(err, upflink.ErrInvalidInvitation) {
		t.Fatalf("a second key reused the invitation: %v", err)
	}

	pool.allowed = []string{"other"}

	if _, _, err := register(edge, "192.0.2.12:9443", ""); !errors.Is(err, upflink.ErrNotAllowed) {
		t.Fatalf("registration outside allowed-upfs: %v", err)
	}

	enrolled()

	pool.allowed = nil

	runs := &recordedRuns{active: map[upflink.WorkerAddress]bool{}}
	watchCtx, stopWatching := context.WithCancel(ctx)
	watching := make(chan struct{})

	go func() {
		defer close(watching)

		pool.watchWorkers(watchCtx, upflink.NewSupervisor(watchCtx, runs.run), time.Hour)
	}()

	expect := func(what string, want ...upflink.WorkerAddress) {
		t.Helper()

		for !slices.Equal(runs.connected(), want) {
			select {
			case <-ctx.Done():
				t.Fatalf("%s: connected to %+v, want %+v", what, runs.connected(), want)
			case <-time.After(5 * time.Millisecond):
			}
		}
	}

	expect("connect to the enrolled worker", at("192.0.2.12:9443"))

	if _, _, err := register(edge, "[2001:db8::12]:9443", ""); err != nil {
		t.Fatal(err)
	}

	expect("follow the worker to its new address", at("[2001:db8::12]:9443"))

	if err := store.SetSharedUPF(ctx, "edge", "revoke"); err != nil {
		t.Fatal(err)
	}

	expect("disconnect the revoked worker")

	stopWatching()
	<-watching
}
