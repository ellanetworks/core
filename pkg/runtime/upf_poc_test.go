// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"context"
	"errors"
	"net/netip"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/upf/engine"
	"github.com/ellanetworks/core/internal/upflink"
)

type linkTestReports struct {
	poolReports
	last atomic.Uint64
}

func (f *linkTestReports) HandleDownlinkDataReport(_ context.Context, r *models.DownlinkDataReport) error {
	f.last.Store(r.SEID)
	return nil
}

type sessionEngineOnly struct{ localEngine }

func (sessionEngineOnly) ApplyDatapathSettings(bool, bool) error { return nil }

func TestStandaloneUPFControlLink(t *testing.T) {
	for _, workerName := range []string{"upf.test", "192.0.2.20", "2001:db8::20"} {
		t.Run(workerName, func(t *testing.T) { testStandaloneUPFControlLink(t, workerName) })
	}
}

func testStandaloneUPFControlLink(t *testing.T, workerName string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	store, err := db.NewDatabaseWithoutRaft(ctx, filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}

	feed := store.Changefeed()
	feed.Arm()

	reports := new(linkTestReports)
	core := startLinkCore(t, store, t.TempDir(), reports, time.Minute, []string{workerName}, "core-boot")
	pool := core.pool
	pool.members[localUPFName] = &poolMember{status: upflink.Status{Name: localUPFName, Capacity: 10, Instances: []string{"default"}}, ready: true}

	invite := pool.inviter(core.core.Pin, []string{workerName, "other.test", "192.0.2.99"})

	invitation, err := invite(ctx, workerName)
	if err != nil {
		t.Fatal(err)
	}

	spare, err := invite(ctx, "192.0.2.99")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := invite(ctx, "not-listed.test"); err == nil {
		t.Fatal("invited a name outside allowed-upfs")
	}

	spareIdentity, _ := workerIdentity(t, t.TempDir(), spare.Token)
	if _, _, err := upflink.Register(ctx, core.enrollment, spareIdentity.EnrollmentTLS(), spareIdentity.Name, "192.0.2.99:9443", spare.Token); !errors.Is(err, upflink.ErrNotAllowed) {
		t.Fatalf("name outside this core's allowed-upfs: %v", err)
	}

	identity, trust := workerIdentity(t, t.TempDir(), invitation.Token)

	if _, _, err := upflink.Register(ctx, core.enrollment, identity.EnrollmentTLS(), identity.Name, "192.0.2.20:9443", ""); !errors.Is(err, upflink.ErrEnrollmentRequired) {
		t.Fatalf("unenrolled worker accepted: %v", err)
	}

	if _, _, err := upflink.Register(ctx, core.enrollment, identity.EnrollmentTLS(), "other.test", "192.0.2.20:9443", invitation.Token); err == nil {
		t.Fatal("a name that differs from the worker certificate was accepted")
	}

	if view := pool.list(); len(view) != 1 || view[0].Name != localUPFName {
		t.Fatalf("rejected identities appeared in inventory: %+v", view)
	}

	n3 := netip.MustParseAddr("192.0.2.10")

	rm, err := engine.NewFteIDResourceManager(64)
	if err != nil {
		t.Fatal(err)
	}

	se, err := engine.NewSessionEngine("127.0.0.1", "test", n3, netip.Addr{}, n3, netip.Addr{}, nil, rm)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = se.Close() }()

	se.SetNetworkInstances(map[string]uint8{"factory": 1})

	var statusMu sync.Mutex

	status := upflink.Status{Name: workerName, Boot: "worker-boot", Capacity: 10, Instances: []string{"factory"}, N6v4: "198.51.100.10"}

	shared := newSharedWorker(10, trust)
	shared.engine = sessionEngineOnly{localEngine{&smfUPFAdapter{engine: se}}}
	shared.status = func() upflink.Status {
		statusMu.Lock()
		defer statusMu.Unlock()

		return status
	}

	worker := startLinkWorker(t, identity, trust, shared)
	worker.register(ctx, core.enrollment)

	workerRow := func() string {
		for _, row := range pool.list() {
			if row.Name == workerName {
				return row.State
			}
		}

		return ""
	}

	waitUntil(t, ctx, "the worker to become ready", func() bool { return workerRow() == "ready" })
	waitUntil(t, ctx, "the initial datapath revision", func() bool { return feed.Realized(1) == 1 })

	for _, row := range pool.list() {
		if row.Name == workerName && row.Address != worker.address {
			t.Fatalf("inventory shows control address %q, want %q", row.Address, worker.address)
		}
	}

	const seid = uint64(1)<<54 | 17

	internal := func() uint64 {
		shared.mu.Lock()
		defer shared.mu.Unlock()

		for id, b := range shared.bindings {
			if b.external == seid {
				return id
			}
		}

		return 0
	}

	response, err := pool.EstablishSession(ctx, &models.EstablishRequest{SEID: seid, NetworkInstance: "factory"})
	if err != nil || response.N3IPv4 != n3 || internal() == 0 || se.GetSession(internal()) == nil {
		t.Fatalf("establishment: %+v %v", response, err)
	}

	if err := shared.HandleDownlinkDataReport(ctx, &models.DownlinkDataReport{SEID: internal()}); err != nil || reports.last.Load() != seid {
		t.Fatalf("downlink report: %v", err)
	}

	statusMu.Lock()
	status.Instances = []string{"default"}
	statusMu.Unlock()
	worker.announce()

	waitUntil(t, ctx, "the availability change", func() bool {
		for _, row := range pool.list() {
			if row.Name == workerName {
				return slices.Equal(row.Instances, []string{"default"})
			}
		}

		return false
	})

	if _, err := pool.EstablishSession(ctx, &models.EstablishRequest{SEID: 18, NetworkInstance: "factory"}); !errors.Is(err, models.ErrNetworkInstanceUnavailable) {
		t.Fatal("unavailable instance selected", err)
	}

	worker.stopServing()
	waitUntil(t, ctx, "the disconnect", func() bool { return workerRow() == "disconnected" })

	if got := feed.Realized(1); got != 1 {
		t.Fatalf("datapath revision after worker disconnect = %d, want 1", got)
	}

	if _, err := pool.QueryUsage(ctx, seid, models.UsageTriggerQuery); !errors.Is(err, upflink.ErrDisconnected) || se.GetSession(internal()) == nil {
		t.Fatalf("session not retained during disconnect: %v", err)
	}

	statusMu.Lock()
	status.Instances = []string{"factory"}
	statusMu.Unlock()

	worker.restart()
	waitUntil(t, ctx, "the reconnection", func() bool { return workerRow() == "ready" })
	waitUntil(t, ctx, "the datapath revision to advance after reconnection", func() bool { return feed.Realized(2) == 2 })
	waitUntil(t, ctx, "the restored network instance", func() bool {
		_, err := pool.EstablishSession(ctx, &models.EstablishRequest{SEID: 19, NetworkInstance: "factory"})
		return err == nil
	})

	if err := pool.admission(ctx, workerName, "drain"); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.EstablishSession(ctx, &models.EstablishRequest{SEID: 20, NetworkInstance: "factory"}); !errors.Is(err, models.ErrNetworkInstanceUnavailable) {
		t.Fatal("draining worker accepted a new session", err)
	}

	if _, err := pool.ModifySession(ctx, &models.ModifyRequest{SEID: seid}); err != nil {
		t.Fatal(err)
	}

	stale := internal()
	if _, err := pool.DeleteSession(ctx, seid); err != nil || se.GetSession(stale) != nil {
		t.Fatalf("delete after reconnect: %v", err)
	}
}

func TestUPFSelectionUsesRelativeCapacityAndPinsSession(t *testing.T) {
	p := newUPFPool(nil, nil)

	var served string

	member := func(name string, capacity uint32) *poolMember {
		return &poolMember{status: upflink.Status{Name: name, Capacity: capacity, Instances: []string{"default"}}, ready: true, link: &stubLink{name: name, served: &served}}
	}
	p.members["local"] = member("local", 2)
	add := func(i uint64) {
		if _, err := p.EstablishSession(t.Context(), &models.EstablishRequest{SEID: i}); err != nil {
			t.Fatal(err)
		}
	}
	add(1)

	p.members["remote"] = member("remote", 4)

	add(2)
	add(3)

	if a, b := p.members["local"].sessions, p.members["remote"].sessions; a != 1 || b != 2 {
		t.Fatalf("assignments %d/2, %d/4", a, b)
	}

	if err := p.RegisterIPv6Session(t.Context(), &models.IPv6SessionRegistration{SEID: 2, UplinkTEID: 1}); err != nil || served != "remote" {
		t.Fatalf("overlapping TEID routed to %s: %v", served, err)
	}

	if err := p.UnregisterIPv6Session(t.Context(), 1, 1); err != nil || served != "local" {
		t.Fatalf("unregistration routed to %s: %v", served, err)
	}
}
