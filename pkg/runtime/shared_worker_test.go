// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"context"
	"errors"
	"maps"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/upflink"
)

type sharedReports struct {
	linkTestReports
	flows chan string
	lost  chan uint64
}

func (r *sharedReports) UserPlaneSessionLost(_ context.Context, seid uint64) {
	r.lost <- seid
}

func (r *sharedReports) SendFlowReports(_ context.Context, f []*models.FlowReportRequest) error {
	for _, flow := range f {
		r.flows <- flow.SourceIP
	}

	return nil
}

func TestSharedUPFTwoControllers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	store := newTestDB(t)
	aDir, bDir := t.TempDir(), t.TempDir()

	aID, err := upflink.LoadCore(aDir)
	if err != nil {
		t.Fatal(err)
	}

	bID, err := upflink.LoadCore(bDir)
	if err != nil {
		t.Fatal(err)
	}

	aPin, bPin := aID.Pin, bID.Pin

	const name = "shared-edge"

	token, err := upflink.NewToken(name, aPin, upflink.ControllerSet{Version: 1, Pins: []string{aPin, bPin}})
	if err != nil {
		t.Fatal(err)
	}

	if err := store.CreateUPFInvitation(ctx, name, upflink.TokenDigest(token), time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	identity, trust := workerIdentity(t, stateDir, token)

	start := func(dir, epoch string, grace time.Duration) (*linkCore, *sharedReports) {
		r := &sharedReports{flows: make(chan string, 4), lost: make(chan uint64, 4)}
		return startLinkCore(t, store, dir, r, grace, nil, epoch), r
	}

	bCore, br := start(bDir, "epoch-b", 300*time.Millisecond)
	b := bCore.pool

	w := newSharedWorker(3, trust)
	w.status = func() upflink.Status {
		return upflink.Status{Name: name, Boot: "worker", Capacity: 3, Instances: []string{"default"}}
	}
	w.engine = new(fakeEngine)

	worker := startLinkWorker(t, identity, trust, w)
	worker.register(ctx, bCore.enrollment)

	wait := func(what string, ok func() bool) {
		t.Helper()
		waitUntil(t, ctx, what, ok)
	}
	ready := func(p *upfPool) bool { v := p.list(); return len(v) == 1 && v[0].State == "ready" }

	wait("redeem on B while issuer offline", func() bool { return ready(b) })

	aCore, ar := start(aDir, "epoch-a", 5*time.Second)
	a := aCore.pool

	wait("ready A", func() bool { return ready(a) })

	request := func(addr string, id uint64) *models.EstablishRequest {
		return &models.EstablishRequest{SEID: id, IMSI: "101", PDRs: []models.PDR{{PDI: models.PDI{UEIPAddress: netip.MustParseAddr(addr)}}}}
	}
	ra, rb := request("10.0.0.1", 1), request("10.0.0.2", 1)
	create := func(p *upfPool, r *models.EstablishRequest) uint32 {
		t.Helper()

		res, err := p.EstablishSession(ctx, r)
		if err != nil {
			t.Fatal(err)
		}

		return res.N3TEID
	}

	ia, ib := create(a, ra), create(b, rb)
	if ia == ib || create(a, ra) != ia {
		t.Fatal("colliding or unstable internal session IDs")
	}

	if _, err := a.EstablishSession(ctx, rb); err == nil {
		t.Fatal("conflicting replay replaced session")
	}

	getLink := func(id controllerID) upflink.ControllerLink {
		w.mu.Lock()
		defer w.mu.Unlock()

		if o := w.owners[id]; o != nil {
			return o.link
		}

		return nil
	}
	aOwner := controllerID{Pin: aPin, Epoch: "epoch-a"}
	old := getLink(aOwner)
	old.Close()
	wait("same core reconnects", func() bool { l := getLink(aOwner); return l != nil && l != old && ready(a) })

	if create(a, ra) != ia {
		t.Fatal("reconnect replaced a live binding")
	}

	if err := a.RegisterIPv6Session(ctx, &models.IPv6SessionRegistration{SEID: 1, UplinkTEID: ia}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		p  *upfPool
		id uint32
	}{{a, ia}, {b, ib}} {
		r, err := tc.p.ModifySession(ctx, &models.ModifyRequest{SEID: 1})
		if err != nil || r.ChosenTEIDs[1] != tc.id {
			t.Fatal("modify routed to wrong owner", r, err)
		}

		v, err := tc.p.QueryUsage(ctx, 1, models.UsageTriggerQuery)
		if err != nil || v[0].UplinkVolume != uint64(tc.id) {
			t.Fatal("usage routed to wrong owner", v, err)
		}
	}

	if err := w.HandleDownlinkDataReport(ctx, &models.DownlinkDataReport{SEID: uint64(ib)}); err != nil || br.last.Load() != 1 || ar.last.Load() != 0 {
		t.Fatal("downlink report went to wrong SMF", err)
	}

	if err := a.RegisterIPv6Session(ctx, &models.IPv6SessionRegistration{SEID: 1, UplinkTEID: ib}); err == nil {
		t.Fatal("A could register B's tunnel")
	}

	now := time.Now().UnixMilli()
	if err := w.SendFlowReports(ctx, []*models.FlowReportRequest{{IMSI: "101", SourceIP: "10.0.0.1", StartTime: now, EndTime: now}, {IMSI: "101", SourceIP: "10.0.0.2", StartTime: now, EndTime: now}}); err != nil {
		t.Fatal(err)
	}

	if <-ar.flows != "10.0.0.1" || <-br.flows != "10.0.0.2" {
		t.Fatal("flow owner mismatch")
	}

	wait("shared occupancy", func() bool { return a.list()[0].Sessions == 2 && b.list()[0].Sessions == 2 })

	_ = create(a, request("10.0.0.3", 2))
	if _, err := b.EstablishSession(ctx, request("10.0.0.4", 2)); !errors.Is(err, models.ErrDatapathCapacity) {
		t.Fatal("worker overbooked", err)
	}

	b.mu.Lock()
	held := slices.Sorted(maps.Keys(b.bySEID))
	b.mu.Unlock()

	bCore.stop()
	wait("only B's sessions expired", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()

		return w.bindings[uint64(ib)] == nil && len(w.bindings) == 2
	})

	var released []uint64

	for len(released) < len(held) {
		select {
		case seid := <-br.lost:
			released = append(released, seid)
		case <-ctx.Done():
			t.Fatalf("B released %v of %v after its worker expired them", released, held)
		}
	}

	if slices.Sort(released); !slices.Equal(released, held) || !slices.Contains(held, rb.SEID) {
		t.Fatalf("B released %v, held %v", released, held)
	}

	v, err := a.QueryUsage(ctx, 1, models.UsageTriggerQuery)
	if err != nil || v[0].UplinkVolume != uint64(ia) {
		t.Fatal("lost A's session on disconnect B", err)
	}

	if _, err := a.DeleteSession(ctx, 1); err != nil {
		t.Fatal(err)
	}

	client := func(p *upfPool) *upflink.Client {
		p.mu.Lock()
		defer p.mu.Unlock()

		c, _ := p.members[name].link.(*upflink.Client)

		return c
	}

	if err := client(a).UpdateControllers(ctx, upflink.ControllerSet{Version: 2, Pins: []string{aPin}}); err != nil {
		t.Fatal(err)
	}

	restored := new(upflink.ControllerTrust)
	if _, err := upflink.LoadWorker(&config.UPFLink{StateDir: stateDir}, "", restored); err != nil || restored.Allows(bPin) || !restored.Allows(aPin) {
		t.Fatalf("restart lost controller membership: %v", err)
	}

	aCore.stop()

	rebootCore, _ := start(aDir, "epoch-a-new", time.Second)
	reboot := rebootCore.pool

	wait("new core boot connects", func() bool { return ready(reboot) })

	if _, err := client(reboot).QueryUsage(ctx, 2, models.UsageTriggerQuery); !errors.Is(err, models.ErrSessionNotFound) {
		t.Fatalf("new core inherited session: %v", err)
	}

	if newID := create(reboot, request("10.0.0.4", 2)); newID == ia || newID == ib {
		t.Fatal("reboot reused internal ID")
	}

	create(reboot, request("10.0.0.3", 3))

	wait("the previous core boot released", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()

		_, kept := w.owners[aOwner]

		return !kept
	})
}

type fakeEngine struct {
	mu          sync.Mutex
	established []uint64
	modified    []uint64
	queried     []uint64
	deleted     []uint64
	hold        map[string]chan struct{}
}

func (e *fakeEngine) EstablishSession(_ context.Context, r *models.EstablishRequest) (*models.EstablishResponse, error) {
	e.mu.Lock()
	gate := e.hold[r.IMSI]
	e.mu.Unlock()

	if gate != nil {
		<-gate
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	e.established = append(e.established, r.SEID)

	return &models.EstablishResponse{N3TEID: uint32(r.SEID)}, nil
}

func (e *fakeEngine) ModifySession(_ context.Context, r *models.ModifyRequest) (*models.ModifyResponse, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.modified = append(e.modified, r.SEID)

	return &models.ModifyResponse{ChosenTEIDs: map[uint8]uint32{1: uint32(r.SEID)}}, nil
}

func (e *fakeEngine) DeleteSession(_ context.Context, seid uint64) ([]models.UsageReport, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.deleted = append(e.deleted, seid)

	return nil, nil
}

func (e *fakeEngine) QueryUsage(_ context.Context, seid uint64, trigger models.UsageReportTrigger) ([]models.UsageReport, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.queried = append(e.queried, seid)

	return []models.UsageReport{{UplinkVolume: seid, Trigger: trigger}}, nil
}

func (e *fakeEngine) SuppressDownlinkDataNotification(context.Context, uint64) {}
func (e *fakeEngine) ClearDownlinkDataNotification(context.Context, uint64)    {}
func (e *fakeEngine) RegisterIPv6Session(context.Context, *models.IPv6SessionRegistration) error {
	return nil
}
func (e *fakeEngine) UnregisterIPv6Session(context.Context, uint64, uint32) error { return nil }
func (e *fakeEngine) UpdateFilters(context.Context, string, models.Direction, []models.FilterRule) error {
	return nil
}
func (e *fakeEngine) ApplyDatapathSettings(bool, bool) error { return nil }
func (e *fakeEngine) HasSession(uint64) bool                 { return false }

func (e *fakeEngine) calls() (established, modified, queried, deleted []uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()

	return slices.Clone(e.established), slices.Clone(e.modified), slices.Clone(e.queried), slices.Clone(e.deleted)
}

type fakeLink struct{ upflink.Reporter }

func (*fakeLink) Close() {}

func newTestWorker(t *testing.T) (*sharedWorker, *fakeEngine) {
	t.Helper()

	const capacity = 4

	engine := &fakeEngine{hold: map[string]chan struct{}{}}
	w := newSharedWorker(capacity, upflink.TrustControllers("pin"))
	w.engine = engine
	w.configured = true
	w.status = func() upflink.Status { return upflink.Status{Name: "edge", Boot: "boot", Capacity: capacity} }

	return w, engine
}

func attachController(t *testing.T, w *sharedWorker, epoch string) controllerID {
	t.Helper()

	c := controllerID{Pin: "pin", Epoch: epoch}
	if _, err := w.Attach(c, time.Minute, new(fakeLink)); err != nil {
		t.Fatal(err)
	}

	return c
}

func sessionRequest(seid uint64, imsi, addr string) *models.EstablishRequest {
	return &models.EstablishRequest{SEID: seid, IMSI: imsi, PDRs: []models.PDR{{PDI: models.PDI{UEIPAddress: netip.MustParseAddr(addr)}}}}
}

func TestSharedWorkerReleasesAnExpiredOwnersAddressOnEstablish(t *testing.T) {
	ctx := t.Context()
	w, engine := newTestWorker(t)

	w.owners[controllerID{Pin: "pin", Epoch: "previous"}] = &workerOwner{id: controllerID{Pin: "pin", Epoch: "previous"}, link: new(fakeLink), sessions: map[uint64]*workerBinding{}, deleted: map[uint64]time.Time{}}
	w.owners[controllerID{Pin: "pin", Epoch: "live"}] = &workerOwner{id: controllerID{Pin: "pin", Epoch: "live"}, link: new(fakeLink), sessions: map[uint64]*workerBinding{}, deleted: map[uint64]time.Time{}}
	w.owners[controllerID{Pin: "pin", Epoch: "current"}] = &workerOwner{id: controllerID{Pin: "pin", Epoch: "current"}, link: new(fakeLink), sessions: map[uint64]*workerBinding{}, deleted: map[uint64]time.Time{}}
	previous, live, current := controllerID{Pin: "pin", Epoch: "previous"}, controllerID{Pin: "pin", Epoch: "live"}, controllerID{Pin: "pin", Epoch: "current"}

	if _, err := w.Establish(ctx, previous, sessionRequest(1, "001010000000001", "10.0.0.1")); err != nil {
		t.Fatal(err)
	}

	if _, err := w.Establish(ctx, live, sessionRequest(1, "001010000000002", "10.0.0.2")); err != nil {
		t.Fatal(err)
	}

	stale := w.owners[previous].sessions[1].internal
	w.owners[previous].link, w.owners[previous].deadline = nil, time.Now().Add(-time.Second)

	if _, err := w.Establish(ctx, current, sessionRequest(7, "001010000000003", "10.0.0.1")); err != nil {
		t.Fatalf("recycled address refused: %v", err)
	}

	if _, _, _, deleted := engine.calls(); !slices.Equal(deleted, []uint64{stale}) || len(w.owners[previous].sessions) != 0 || w.addresses[netip.MustParsePrefix("10.0.0.1/32")] != w.owners[current].sessions[7] {
		t.Fatalf("deleted %v, previous sessions %v", deleted, w.owners[previous].sessions)
	}

	if _, err := w.Establish(ctx, current, sessionRequest(8, "001010000000003", "10.0.0.2")); err == nil {
		t.Fatal("a live controller's address was taken over")
	}
}

func TestSharedWorkerOrdersEachSessionAndRunsOthersConcurrently(t *testing.T) {
	ctx := t.Context()
	w, engine := newTestWorker(t)
	c := attachController(t, w, "epoch")

	gate := make(chan struct{})
	engine.hold["001010000000001"] = gate

	slow := make(chan error, 1)

	go func() {
		_, err := w.Establish(ctx, c, sessionRequest(1, "001010000000001", "10.0.0.1"))
		slow <- err
	}()

	waitFor := func(what string, ok func() bool) {
		t.Helper()

		deadline := time.Now().Add(5 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out: %s", what)
			}

			time.Sleep(time.Millisecond)
		}
	}

	waitFor("the slow session to be bound", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()

		return w.owners[c].sessions[1] != nil
	})

	if _, err := w.Establish(ctx, c, sessionRequest(2, "001010000000002", "10.0.0.2")); err != nil {
		t.Fatalf("a second session waited for the first: %v", err)
	}

	deleted := make(chan error, 1)

	go func() {
		_, err := w.Delete(ctx, c, 1)
		deleted <- err
	}()

	select {
	case err := <-deleted:
		t.Fatalf("the delete overtook its establishment: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(gate)

	if err := <-slow; err != nil {
		t.Fatal(err)
	}

	if err := <-deleted; err != nil {
		t.Fatal(err)
	}

	established, _, _, removed := engine.calls()
	if len(established) != 2 || !slices.Equal(removed, established[1:]) {
		t.Fatalf("established %v, deleted %v", established, removed)
	}
}

func TestSharedWorkerRefusesAnEstablishmentAfterItsDeletion(t *testing.T) {
	ctx := t.Context()
	w, engine := newTestWorker(t)
	c := attachController(t, w, "epoch")

	if _, err := w.Delete(ctx, c, 5); !errors.Is(err, models.ErrSessionNotFound) {
		t.Fatalf("delete of an unknown session: %v", err)
	}

	if _, err := w.Establish(ctx, c, sessionRequest(5, "001010000000001", "10.0.0.1")); !errors.Is(err, upflink.ErrSessionDeleted) {
		t.Fatalf("late establishment: %v", err)
	}

	if established, _, _, _ := engine.calls(); len(established) != 0 {
		t.Fatal("a late establishment reached the datapath")
	}

	w.expire(ctx, time.Now().Add(2*deletedSessionMemory))

	if len(w.owners[c].deleted) != 0 {
		t.Fatal("deleted-session markers are never released")
	}
}

func TestSharedWorkerSkipsWorkItsCallerAbandoned(t *testing.T) {
	w, engine := newTestWorker(t)
	c := attachController(t, w, "epoch")

	if _, err := w.Establish(t.Context(), c, sessionRequest(1, "001010000000001", "10.0.0.1")); err != nil {
		t.Fatal(err)
	}

	abandoned, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := w.Establish(abandoned, c, sessionRequest(2, "001010000000002", "10.0.0.2")); !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned establishment: %v", err)
	}

	if _, err := w.Modify(abandoned, c, &models.ModifyRequest{SEID: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned modification: %v", err)
	}

	if _, err := w.QueryUsage(abandoned, c, 1, models.UsageTriggerQuery); !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned usage query: %v", err)
	}

	if _, err := w.Delete(abandoned, c, 1); err != nil {
		t.Fatalf("abandoned deletion: %v", err)
	}

	established, modified, queried, deleted := engine.calls()
	if len(established) != 1 || len(modified) != 0 || len(queried) != 0 || len(deleted) != 1 {
		t.Fatalf("established %v, modified %v, queried %v, deleted %v", established, modified, queried, deleted)
	}

	if len(w.bindings) != 0 || len(w.addresses) != 0 {
		t.Fatalf("an abandoned establishment kept its binding: %v", w.bindings)
	}
}
