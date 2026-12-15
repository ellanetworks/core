// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
)

type fakeSettingsStore struct {
	mu         sync.Mutex
	settings   BGPSettings
	peers      []BGPPeer
	natEnabled bool
	draining   bool

	settingsErr error
	peersErr    error
	natErr      error
	drainErr    error
}

func (f *fakeSettingsStore) GetSettings(_ context.Context) (BGPSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.settingsErr != nil {
		return BGPSettings{}, f.settingsErr
	}

	return f.settings, nil
}

func (f *fakeSettingsStore) ListPeers(_ context.Context) ([]BGPPeer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.peersErr != nil {
		return nil, f.peersErr
	}

	out := make([]BGPPeer, len(f.peers))
	copy(out, f.peers)

	return out, nil
}

func (f *fakeSettingsStore) NATOnEveryDataNetwork(_ context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.natErr != nil {
		return false, f.natErr
	}

	return f.natEnabled, nil
}

func (f *fakeSettingsStore) DrainEligible(_ context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.drainErr != nil {
		return false, f.drainErr
	}

	return !f.draining, nil
}

type fakeService struct {
	mu             sync.Mutex
	running        bool
	startCalls     int
	stopCalls      int
	reconfigCalls  int
	advertisingSet []bool
	filterUpdates  int
	filterAtStart  bool
	cleanupCalls   int
	startErr       error
}

func (f *fakeService) IsRunning() bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.running
}

func (f *fakeService) Start(_ context.Context, _ BGPSettings, _ []BGPPeer, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.startErr != nil {
		return f.startErr
	}

	f.startCalls++
	f.filterAtStart = f.filterUpdates > 0
	f.running = true

	return nil
}

func (f *fakeService) Stop() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.stopCalls++
	f.running = false

	return nil
}

func (f *fakeService) CleanupStoppedRoutes(context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if !f.running {
		f.cleanupCalls++
	}
}

func (f *fakeService) Reconfigure(_ context.Context, _ BGPSettings, _ []BGPPeer) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.reconfigCalls++

	return nil
}

func (f *fakeService) SetAdvertising(advertising bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.advertisingSet = append(f.advertisingSet, advertising)
}

func (f *fakeService) UpdateFilter(_ context.Context, _ *RouteFilter) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.filterUpdates++
}

func TestSettingsReconcile_StartsWhenEnabled(t *testing.T) {
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true, LocalAS: 65000}}
	svc := &fakeService{running: false}

	r := NewSettingsReconciler(svc, store, nil, nil)

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if svc.startCalls != 1 {
		t.Fatalf("expected 1 Start, got %d", svc.startCalls)
	}
}

func TestSettingsReconcile_RetriesCleanupWhileStopped(t *testing.T) {
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: false}}
	svc := &fakeService{}
	r := NewSettingsReconciler(svc, store, nil, nil)
	r.backstop = time.Hour
	r.cleanupInterval = time.Millisecond
	r.Start()
	t.Cleanup(r.Stop)

	deadline := time.Now().Add(2 * time.Second)

	for {
		svc.mu.Lock()
		calls := svc.cleanupCalls
		svc.mu.Unlock()

		if calls >= 2 {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("cleanup called %d times while stopped, want at least 2", calls)
		}

		time.Sleep(time.Millisecond)
	}
}

func TestSettingsReconcile_ReconnectsAfterTopologyWakeup(t *testing.T) {
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true, LocalAS: 65000}}
	svc := &fakeService{}
	r := NewSettingsReconciler(svc, store, nil, nil)
	r.backstop = time.Hour
	wakeup := make(chan struct{}, 1)
	r.SetTopologyWakeup(wakeup)
	r.Start()
	t.Cleanup(r.Stop)

	waitForStarts := func(want int) {
		t.Helper()

		deadline := time.Now().Add(2 * time.Second)

		for {
			svc.mu.Lock()
			starts := svc.startCalls
			svc.mu.Unlock()

			if starts >= want {
				return
			}

			if time.Now().After(deadline) {
				t.Fatalf("BGP started %d times, want %d", starts, want)
			}

			time.Sleep(time.Millisecond)
		}
	}

	waitForStarts(1)

	if err := svc.Stop(); err != nil {
		t.Fatal(err)
	}

	wakeup <- struct{}{}

	waitForStarts(2)
}

func TestSettingsReconcile_TriggersLeasePassOnStart(t *testing.T) {
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true, LocalAS: 65000}}
	svc := &fakeService{}
	r := NewSettingsReconciler(svc, store, nil, nil)
	r.MarkApplied(store.settings, nil, true)

	passes := 0

	r.SetAdvertisingReadyTrigger(func() {
		if !svc.IsRunning() {
			t.Fatal("lease pass triggered before BGP started")
		}

		passes++
	})

	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if passes != 1 {
		t.Fatalf("lease passes after start = %d, want 1", passes)
	}

	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if passes != 1 {
		t.Fatalf("lease passes without state change = %d, want 1", passes)
	}

	if err := svc.Stop(); err != nil {
		t.Fatal(err)
	}

	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if passes != 2 {
		t.Fatalf("lease passes after restart = %d, want 2", passes)
	}
}

func TestSettingsReconcile_TriggersLeasePassWhenAdvertisingResumes(t *testing.T) {
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true, LocalAS: 65000}, natEnabled: true}
	svc := &fakeService{running: true}
	r := NewSettingsReconciler(svc, store, nil, nil)
	r.MarkApplied(store.settings, nil, false)

	passes := 0

	r.SetAdvertisingReadyTrigger(func() {
		if len(svc.advertisingSet) == 0 || !svc.advertisingSet[len(svc.advertisingSet)-1] {
			t.Fatal("lease pass triggered before advertising was enabled")
		}

		passes++
	})

	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if passes != 0 {
		t.Fatalf("lease passes while advertising disabled = %d, want 0", passes)
	}

	store.mu.Lock()
	store.natEnabled = false
	store.mu.Unlock()

	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if passes != 1 {
		t.Fatalf("lease passes after advertising resumed = %d, want 1", passes)
	}

	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if passes != 1 {
		t.Fatalf("lease passes without state change = %d, want 1", passes)
	}
}

func TestSettingsReconcile_RebuildsRoutesFromCurrentLeasesOnRestart(t *testing.T) {
	svc := New(netip.MustParseAddr("10.0.0.1"), netip.Addr{}, zap.NewNop())
	svc.SetListenPort(-1)
	t.Cleanup(func() { _ = svc.Stop() })

	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "10.0.0.1"}}
	leases := &fakeLeaseStore{leases: []Lease{{Address: netip.MustParseAddr("10.45.0.1"), IMSI: "imsi-old"}}}
	leaseReconciler := NewReconciler(svc, leases, "1", nil)
	settingsReconciler := NewSettingsReconciler(svc, store, nil, nil)
	settingsReconciler.SetAdvertisingReadyTrigger(func() {
		if paths := svc.Paths(); len(paths) != 0 {
			t.Fatalf("paths replayed before reading current leases: %v", paths)
		}

		if err := leaseReconciler.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	})

	if err := settingsReconciler.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if got := svc.Paths()["10.45.0.1/32"]; got != "imsi-old" {
		t.Fatalf("initial lease owner = %q, want imsi-old", got)
	}

	store.mu.Lock()
	store.settings.Enabled = false
	store.mu.Unlock()

	if err := settingsReconciler.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	leases.set([]Lease{{Address: netip.MustParseAddr("10.45.0.2"), IMSI: "imsi-new"}})

	store.mu.Lock()
	store.settings.Enabled = true
	store.mu.Unlock()

	if err := settingsReconciler.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	paths := svc.Paths()
	if len(paths) != 1 || paths["10.45.0.2/32"] != "imsi-new" {
		t.Fatalf("restarted routes = %v, want only the current lease", paths)
	}

	routes, err := svc.GetRoutes()
	if err != nil {
		t.Fatal(err)
	}

	if len(routes) != 1 || routes[0].Prefix != "10.45.0.2/32" {
		t.Fatalf("advertised routes = %v, want only the current lease", routes)
	}
}

func TestSettingsReconcile_StaysStoppedWhileDraining(t *testing.T) {
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true, LocalAS: 65000}}
	svc := &fakeService{running: true}
	r := NewSettingsReconciler(svc, store, nil, nil)
	r.MarkApplied(store.settings, nil, true)

	store.mu.Lock()
	store.draining = true
	store.mu.Unlock()

	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if svc.IsRunning() || svc.stopCalls != 1 {
		t.Fatalf("draining did not stop BGP: running=%t stops=%d", svc.IsRunning(), svc.stopCalls)
	}

	store.mu.Lock()
	store.settings.LocalAS = 65001
	store.mu.Unlock()

	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if svc.IsRunning() || svc.startCalls != 0 || svc.stopCalls != 1 {
		t.Fatalf("settings reconciliation restarted BGP while draining: running=%t starts=%d stops=%d", svc.IsRunning(), svc.startCalls, svc.stopCalls)
	}

	store.mu.Lock()
	store.draining = false
	store.mu.Unlock()

	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if !svc.IsRunning() || svc.startCalls != 1 {
		t.Fatalf("BGP did not start after resume: running=%t starts=%d", svc.IsRunning(), svc.startCalls)
	}
}

func TestSettingsReconcile_DoesNotStartOnDrainedNode(t *testing.T) {
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true}, draining: true}
	svc := &fakeService{}
	r := NewSettingsReconciler(svc, store, nil, nil)

	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if svc.IsRunning() || svc.startCalls != 0 {
		t.Fatalf("started BGP on a drained node: running=%t starts=%d", svc.IsRunning(), svc.startCalls)
	}
}

func TestSettingsReconcile_DrainLookupFailureStopsBGP(t *testing.T) {
	wantErr := errors.New("drain state unavailable")
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true}, drainErr: wantErr}
	svc := &fakeService{running: true}
	r := NewSettingsReconciler(svc, store, nil, nil)

	if err := r.Reconcile(t.Context()); !errors.Is(err, wantErr) {
		t.Fatalf("reconcile error = %v, want %v", err, wantErr)
	}

	if svc.IsRunning() || svc.startCalls != 0 || svc.stopCalls != 1 {
		t.Fatalf("BGP stayed active without drain eligibility: running=%t starts=%d stops=%d", svc.IsRunning(), svc.startCalls, svc.stopCalls)
	}
}

func TestSettingsReconcile_DrainStopsBGPWhenSettingsLookupFails(t *testing.T) {
	store := &fakeSettingsStore{settingsErr: errors.New("settings unavailable"), draining: true}
	svc := &fakeService{running: true}
	r := NewSettingsReconciler(svc, store, nil, nil)

	if err := r.Reconcile(t.Context()); !errors.Is(err, store.settingsErr) {
		t.Fatalf("reconcile error = %v, want %v", err, store.settingsErr)
	}

	if svc.IsRunning() || svc.stopCalls != 1 {
		t.Fatalf("BGP stayed active while draining: running=%t stops=%d", svc.IsRunning(), svc.stopCalls)
	}
}

func TestSettingsReconcile_StopsWhenDisabledAndRunning(t *testing.T) {
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: false}}
	svc := &fakeService{running: true}

	r := NewSettingsReconciler(svc, store, nil, nil)
	r.MarkApplied(BGPSettings{Enabled: true, LocalAS: 65000}, nil, true)

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if svc.stopCalls != 1 {
		t.Fatalf("expected 1 Stop, got %d", svc.stopCalls)
	}
}

func TestSettingsReconcile_ReconfiguresOnSettingsChange(t *testing.T) {
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "1.1.1.1"}}
	svc := &fakeService{running: true}

	r := NewSettingsReconciler(svc, store, nil, nil)
	r.MarkApplied(BGPSettings{Enabled: true, LocalAS: 65000, RouterID: "1.1.1.1"}, nil, true)

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("first reconcile: %v", err)
	}

	if svc.reconfigCalls != 0 {
		t.Fatalf("Reconfigure should not fire when settings unchanged, got %d calls", svc.reconfigCalls)
	}

	store.mu.Lock()
	store.settings.RouterID = "2.2.2.2"
	store.mu.Unlock()

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}

	if svc.reconfigCalls != 1 {
		t.Fatalf("expected Reconfigure on settings change, got %d", svc.reconfigCalls)
	}
}

func TestSettingsReconcile_ReconfiguresOnPeerChange(t *testing.T) {
	peers := []BGPPeer{{ID: 1, Address: "10.0.0.1", RemoteAS: 100}}
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true, LocalAS: 65000}, peers: peers}
	svc := &fakeService{running: true}

	r := NewSettingsReconciler(svc, store, nil, nil)
	r.MarkApplied(BGPSettings{Enabled: true, LocalAS: 65000}, peers, true)

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("first reconcile: %v", err)
	}

	if svc.reconfigCalls != 0 {
		t.Fatalf("Reconfigure should not fire when peers unchanged, got %d", svc.reconfigCalls)
	}

	store.mu.Lock()
	store.peers = append(store.peers, BGPPeer{ID: 2, Address: "10.0.0.2", RemoteAS: 200})
	store.mu.Unlock()

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}

	if svc.reconfigCalls != 1 {
		t.Fatalf("expected Reconfigure on peer change, got %d", svc.reconfigCalls)
	}
}

func TestSettingsReconcile_AdvertisingFollowsNAT(t *testing.T) {
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true, LocalAS: 65000}, natEnabled: false}
	svc := &fakeService{running: true}

	r := NewSettingsReconciler(svc, store, nil, nil)
	r.MarkApplied(BGPSettings{Enabled: true, LocalAS: 65000}, nil, true)

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("first reconcile: %v", err)
	}

	if got := len(svc.advertisingSet); got != 0 {
		t.Fatalf("SetAdvertising should not fire when unchanged, got %d", got)
	}

	store.mu.Lock()
	store.natEnabled = true
	store.mu.Unlock()

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}

	if !equalBoolSlices(svc.advertisingSet, []bool{false}) {
		t.Fatalf("expected SetAdvertising(false) when NAT enabled, got %v", svc.advertisingSet)
	}
}

func TestSettingsReconcile_FilterRebuiltOnDiff(t *testing.T) {
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true, LocalAS: 65000}}
	svc := &fakeService{running: true}

	currentFilter := &RouteFilter{
		RejectPrefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
	}
	called := 0
	builder := func(_ context.Context) (*RouteFilter, error) {
		called++

		return currentFilter, nil
	}

	r := NewSettingsReconciler(svc, store, builder, nil)
	r.MarkApplied(BGPSettings{Enabled: true, LocalAS: 65000}, nil, true)

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("first reconcile: %v", err)
	}

	if svc.filterUpdates != 1 {
		t.Fatalf("expected first filter apply, got %d", svc.filterUpdates)
	}

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}

	if svc.filterUpdates != 1 {
		t.Fatalf("filter should not re-apply when unchanged, got %d", svc.filterUpdates)
	}

	currentFilter = &RouteFilter{
		RejectPrefixes: []netip.Prefix{netip.MustParsePrefix("172.16.0.0/12")},
	}

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("third reconcile: %v", err)
	}

	if svc.filterUpdates != 2 {
		t.Fatalf("expected filter re-apply on change, got %d", svc.filterUpdates)
	}
}

func TestSettingsReconcile_DoesNotStartWithIncompleteFilter(t *testing.T) {
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true, LocalAS: 65000}}
	svc := &fakeService{}
	wantErr := errors.New("unable to list UE pools")
	failed := true
	build := func(context.Context) (*RouteFilter, error) {
		if failed {
			return nil, wantErr
		}

		return &RouteFilter{RejectPrefixes: []netip.Prefix{netip.MustParsePrefix("10.45.0.0/16")}}, nil
	}

	r := NewSettingsReconciler(svc, store, build, nil)
	if err := r.Reconcile(t.Context()); !errors.Is(err, wantErr) {
		t.Fatalf("reconcile error = %v, want %v", err, wantErr)
	}

	if svc.IsRunning() || svc.startCalls != 0 || svc.filterUpdates != 0 {
		t.Fatal("BGP started without a complete safety filter")
	}

	failed = false

	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if !svc.IsRunning() || !svc.filterAtStart {
		t.Fatal("BGP did not apply the safety filter before starting")
	}

	failed = true

	if err := r.Reconcile(t.Context()); !errors.Is(err, wantErr) {
		t.Fatalf("running reconciliation error = %v, want %v", err, wantErr)
	}

	if !svc.IsRunning() || svc.filterUpdates != 1 {
		t.Fatal("failed filter refresh discarded the last good filter")
	}
}

func TestSettingsReconcile_StorePropagatesError(t *testing.T) {
	wantErr := errors.New("db down")
	store := &fakeSettingsStore{settingsErr: wantErr}
	svc := &fakeService{}

	r := NewSettingsReconciler(svc, store, nil, nil)

	if err := r.Reconcile(context.Background()); err == nil {
		t.Fatal("expected store error to surface")
	}
}

func equalBoolSlices(a, b []bool) bool {
	if len(a) != len(b) {
		return false
	}

	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}

	return true
}

func TestSettingsReconcile_ReconfiguresWhenAPasswordBecomesAvailable(t *testing.T) {
	locked := []BGPPeer{{ID: 1, Address: "10.0.0.1", RemoteAS: 100, PasswordUnavailable: true}}
	store := &fakeSettingsStore{settings: BGPSettings{Enabled: true, LocalAS: 65000}, peers: locked}
	svc := &fakeService{running: true}

	r := NewSettingsReconciler(svc, store, nil, nil)
	r.MarkApplied(BGPSettings{Enabled: true, LocalAS: 65000}, locked, true)

	store.mu.Lock()
	store.peers = []BGPPeer{{ID: 1, Address: "10.0.0.1", RemoteAS: 100, Password: "pw"}}
	store.mu.Unlock()

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}

	if svc.reconfigCalls != 1 {
		t.Fatalf("Reconfigure calls after the password became available = %d, want 1", svc.reconfigCalls)
	}
}
