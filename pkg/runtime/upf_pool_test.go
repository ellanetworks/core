// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/upflink"
)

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
