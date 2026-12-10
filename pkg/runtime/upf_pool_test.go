// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/api/server"
	"github.com/ellanetworks/core/internal/cluster/listener"
	"github.com/ellanetworks/core/internal/cluster/listener/testutil"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/models"
	ellaraft "github.com/ellanetworks/core/internal/raft"
	"github.com/ellanetworks/core/internal/upflink"
)

func TestHAAdmissionPersistsBeforeWorkerConnects(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	const nodeID, address = "11111111-1111-1111-1111-111111111111", "127.0.0.1:0"

	pki := testutil.GenTestPKI(t, []string{nodeID})

	ln := listener.New(listener.Config{
		BindAddress: address, AdvertiseAddress: address, NodeID: nodeID,
		Pin: pki.PinFunc(), Leaf: pki.LeafFunc(nodeID),
	})
	if err := ln.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer ln.Stop()

	cfg := ellaraft.FastTestConfig()
	cfg.Enabled, cfg.Bootstrap = true, true
	cfg.RaftID, cfg.BindAddress, cfg.AdvertiseAddress = nodeID, address, address
	cfg.SchemaVersion = db.SchemaVersion()

	store, err := db.NewDatabase(ctx, filepath.Join(t.TempDir(), "core.db"), cfg, db.WithRaftOptions(ellaraft.WithClusterListener(ln)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	if err := store.StartDiscovery(ctx); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, ctx, "the shared schema to migrate", func() bool {
		version, err := store.CurrentSchemaVersion(ctx)
		return err == nil && version == db.SchemaVersion()
	})

	const worker = "edge"

	digest := upflink.TokenDigest("invitation")
	pin := strings.Repeat("a", 64)

	if err := store.CreateUPFInvitation(ctx, worker, digest, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	pool := newUPFPool(store, nil)
	pool.allowed = []string{worker}
	pool.members[worker] = &poolMember{status: upflink.Status{Name: worker}}

	var invalid server.InvalidUPFAdmission
	if err := pool.admission(ctx, worker, "drain"); !errors.As(err, &invalid) {
		t.Errorf("drain before enrollment = %v, want an invalid admission error", err)
	}

	if err := store.RedeemUPFInvitation(ctx, worker, pin, "192.0.2.10:9443", digest); err != nil {
		t.Fatal(err)
	}

	for _, action := range []string{"drain", "resume"} {
		if err := pool.admission(ctx, worker, action); err != nil {
			t.Fatal(err)
		}

		want := action == "drain"

		draining, _, err := store.SharedUPFSettings(ctx, worker, pin)
		if err != nil || draining != want {
			t.Fatalf("persisted draining after %s = %t, %v; want %t", action, draining, err, want)
		}
	}
}

type lossReports struct {
	poolReports
	mu            sync.Mutex
	lost, cleaned []uint64
}

func (r *lossReports) UserPlaneSessionLost(_ context.Context, seid uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.lost = append(r.lost, seid)
}

func (r *lossReports) UserPlaneSessionCleaned(_ context.Context, seid uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.cleaned = append(r.cleaned, seid)
}

func (r *lossReports) await(t *testing.T, lost, cleaned []uint64) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		r.mu.Lock()
		gotLost, gotCleaned := slices.Sorted(slices.Values(r.lost)), slices.Sorted(slices.Values(r.cleaned))
		r.mu.Unlock()

		if slices.Equal(gotLost, lost) && slices.Equal(gotCleaned, cleaned) {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("lost=%v cleaned=%v, want lost=%v cleaned=%v", gotLost, gotCleaned, lost, cleaned)
		}

		time.Sleep(time.Millisecond)
	}
}

func place(p *upfPool, m *poolMember, seid uint64, cleanup bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.bySEID[seid] = sessionPlacement{member: m, cleanup: cleanup}
	m.sessions++
}

func TestWorkerLosingAControllersSessionsReleasesThem(t *testing.T) {
	reports := new(lossReports)
	p := newUPFPool(nil, reports)
	p.grace = time.Minute

	status := upflink.Status{Name: "edge", Boot: "boot", Shared: true, Capacity: 4, OwnerGeneration: 1}
	m := &poolMember{status: status, ownerGeneration: 1}
	other := &poolMember{status: upflink.Status{Name: "other", Boot: "boot", Capacity: 4}}
	p.members["edge"], p.members["other"] = m, other

	place(p, m, 1, false)
	place(p, m, 2, true)
	place(p, other, 3, false)

	status.OwnerGeneration = 2

	p.mu.Lock()
	ok := p.updateStatus(m, &status)
	p.mu.Unlock()

	if !ok {
		t.Fatal("status rejected")
	}

	reports.await(t, []uint64{1}, []uint64{2})

	if _, err := p.DeleteSession(t.Context(), 1); !errors.Is(err, models.ErrSessionNotFound) {
		t.Fatalf("delete of a lost session = %v, want ErrSessionNotFound", err)
	}

	if _, kept := p.bySEID[3]; !kept || m.sessions != 0 || other.sessions != 1 {
		t.Fatalf("bindings %v, sessions %d/%d", p.bySEID, m.sessions, other.sessions)
	}
}

func TestDisconnectedWorkerSessionsReleaseAfterTheForwardingLimit(t *testing.T) {
	reports := new(lossReports)
	p := newUPFPool(nil, reports)
	p.grace = 50 * time.Millisecond

	m := &poolMember{status: upflink.Status{Name: "edge", Boot: "boot", Capacity: 4}}
	p.members["edge"] = m

	place(p, m, 1, false)

	m.disconnected = time.Now()
	p.expire(m)

	m.link = &stubLink{}
	m.disconnected = time.Now().Add(-time.Second)
	p.expire(m)

	m.link = nil
	m.disconnected = time.Time{}
	p.expire(m)

	reports.await(t, nil, nil)

	m.disconnected = time.Now().Add(-time.Second)
	p.expire(m)

	reports.await(t, []uint64{1}, nil)
}

func TestWorkerRestartOrNewKeyReleasesItsSessions(t *testing.T) {
	reports := new(lossReports)
	p := newUPFPool(nil, reports)
	p.grace = time.Hour

	const name = "edge"

	connect := func(boot, key string) *poolMember {
		t.Helper()

		m, err := p.attach(upflink.WorkerAddress{Name: name, Pin: key, Address: "192.0.2.10:9443"}, upflink.Status{Name: name, Boot: boot, Shared: true, Capacity: 4, Instances: []string{"default"}}, &stubLink{})
		if err != nil {
			t.Fatal(err)
		}

		p.detach(m)

		return m
	}

	oldKey, newKey := strings.Repeat("a", 64), strings.Repeat("b", 64)

	first := connect("boot-1", oldKey)
	place(p, first, 10, false)
	place(p, first, 11, true)

	if again := connect("boot-1", oldKey); again != first {
		t.Fatal("a reconnection of the same worker boot replaced its sessions")
	}

	reports.await(t, nil, nil)

	restarted := connect("boot-2", oldKey)
	if restarted == first {
		t.Fatal("a new worker boot kept the previous datapath's member")
	}

	reports.await(t, []uint64{10}, []uint64{11})
	place(p, restarted, 12, false)

	connect("boot-2", newKey)

	reports.await(t, []uint64{10, 12}, []uint64{11})

	if len(p.bySEID) != 0 {
		t.Fatalf("bindings survived: %v", p.bySEID)
	}

	if _, err := p.attach(upflink.WorkerAddress{Name: name, Pin: newKey}, upflink.Status{Name: "impostor", Boot: "boot", Capacity: 4}, &stubLink{}); err == nil {
		t.Fatal("attached a worker reporting another name")
	}
}

func TestLocalCleanupReleasesThePoolBinding(t *testing.T) {
	ctx := t.Context()
	reports := new(lossReports)
	p := newUPFPool(nil, reports)

	member := func(name string) *poolMember {
		return &poolMember{status: upflink.Status{Name: name, Capacity: 4, Instances: []string{"default"}}, ready: true, link: &stubLink{deleteErr: errors.New("datapath cleanup pending")}}
	}

	local, remote := member(localUPFName), member("edge")
	p.members[localUPFName] = local

	if _, err := p.EstablishSession(ctx, &models.EstablishRequest{SEID: 1}); err != nil {
		t.Fatal(err)
	}

	p.members["edge"] = remote
	place(p, remote, 2, true)

	if _, err := p.DeleteSession(ctx, 1); err == nil {
		t.Fatal("the failed local deletion was reported as success")
	}

	if !p.bySEID[1].cleanup || local.sessions != 1 {
		t.Fatalf("binding after a failed deletion: %+v, sessions %d", p.bySEID[1], local.sessions)
	}

	reporter := localReports{SMFReportHandler: reports, pool: p}
	reporter.UserPlaneSessionCleaned(ctx, 1)
	reporter.UserPlaneSessionCleaned(ctx, 2)

	reports.await(t, nil, []uint64{1, 2})

	if _, kept := p.bySEID[1]; kept || local.sessions != 0 {
		t.Fatalf("local binding survived its cleanup: %v, sessions %d", p.bySEID, local.sessions)
	}

	if _, kept := p.bySEID[2]; !kept || remote.sessions != 1 {
		t.Fatal("a local cleanup report released another UPF's binding")
	}

	if _, err := p.EstablishSession(ctx, &models.EstablishRequest{SEID: 1}); err != nil {
		t.Fatalf("SEID not reusable after cleanup: %v", err)
	}
}

type stubLink struct {
	name      string
	served    *string
	deleteErr error
}

func (l *stubLink) serve() {
	if l.served != nil {
		*l.served = l.name
	}
}

func (l *stubLink) Establish(context.Context, *models.EstablishRequest) (*models.EstablishResponse, error) {
	l.serve()
	return &models.EstablishResponse{N3TEID: 1}, nil
}

func (l *stubLink) Modify(context.Context, *models.ModifyRequest) (*models.ModifyResponse, error) {
	l.serve()
	return &models.ModifyResponse{}, nil
}

func (l *stubLink) Delete(context.Context, uint64) ([]models.UsageReport, error) {
	l.serve()
	return nil, l.deleteErr
}

func (l *stubLink) QueryUsage(context.Context, uint64, models.UsageReportTrigger) ([]models.UsageReport, error) {
	l.serve()
	return nil, nil
}

func (l *stubLink) SuppressDownlinkNotification(context.Context, uint64) error { l.serve(); return nil }

func (l *stubLink) ClearDownlinkNotification(context.Context, uint64) error { l.serve(); return nil }

func (l *stubLink) RegisterIPv6(context.Context, *models.IPv6SessionRegistration) error {
	l.serve()
	return nil
}

func (l *stubLink) UnregisterIPv6(context.Context, uint64, uint32) error { l.serve(); return nil }
