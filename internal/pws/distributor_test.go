// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package pws

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/models"
	"go.uber.org/zap"
)

type fakeStore struct{ warnings []Warning }

func (s *fakeStore) ListWarnings(context.Context) ([]Warning, error) {
	return slices.Clone(s.warnings), nil
}

type recorder struct {
	mu        sync.Mutex
	broadcast []string
	cancelled []string
	reloads   []Warning
	targets   []*Target
	counts    []uint16
}

func (r *recorder) WriteReplaceWarning(_ context.Context, w *Warning, target *Target) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if target != nil {
		r.reloads = append(r.reloads, *w)
		r.targets = append(r.targets, target)

		return
	}

	r.broadcast = append(r.broadcast, w.ID)
	r.counts = append(r.counts, w.NumberOfBroadcasts)
}

func (r *recorder) RadioTAIs() []models.Tai {
	return nil
}

func (r *recorder) StopWarning(_ context.Context, w *Warning) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.cancelled = append(r.cancelled, w.ID)
}

func TestDistributorSendsNothingForWarningsPresentAtStartup(t *testing.T) {
	now := time.Unix(1000, 0)
	store := &fakeStore{warnings: []Warning{{ID: "old", CreatedAt: now, RepetitionPeriod: 60}}}
	rec := &recorder{}
	d := NewDistributor(store, zap.NewNop(), rec)

	if err := d.Prime(context.Background()); err != nil {
		t.Fatal(err)
	}

	if err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(rec.broadcast) != 0 || len(rec.cancelled) != 0 {
		t.Fatalf("broadcast %v, cancelled %v", rec.broadcast, rec.cancelled)
	}
}

func TestDistributorBroadcastsAndCancels(t *testing.T) {
	now := time.Unix(1000, 0)
	store := &fakeStore{}
	rec := &recorder{}
	d := NewDistributor(store, zap.NewNop(), rec)

	if err := d.Prime(context.Background()); err != nil {
		t.Fatal(err)
	}

	store.warnings = []Warning{{ID: "new", CreatedAt: now, RepetitionPeriod: 60}}

	if err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(rec.broadcast, []string{"new"}) {
		t.Fatalf("broadcast %v", rec.broadcast)
	}

	if err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(rec.broadcast) != 1 {
		t.Fatalf("broadcast twice: %v", rec.broadcast)
	}

	store.warnings[0].CancelledAt = &now

	if err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(rec.cancelled, []string{"new"}) {
		t.Fatalf("cancelled %v", rec.cancelled)
	}
}

func TestDistributorSkipsWarningCancelledBeforeItWasSeen(t *testing.T) {
	now := time.Unix(1000, 0)
	store := &fakeStore{}
	rec := &recorder{}
	d := NewDistributor(store, zap.NewNop(), rec)

	if err := d.Prime(context.Background()); err != nil {
		t.Fatal(err)
	}

	store.warnings = []Warning{{ID: "gone", CreatedAt: now, RepetitionPeriod: 60, CancelledAt: &now}}

	if err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(rec.broadcast) != 0 || len(rec.cancelled) != 0 {
		t.Fatalf("broadcast %v, cancelled %v", rec.broadcast, rec.cancelled)
	}
}

func TestRestartFilterIgnoresDuplicates(t *testing.T) {
	now := time.Unix(1000, 0)
	f := NewRestartFilter()
	f.now = func() time.Time { return now }

	if got := f.Fresh([]string{"a", "b"}); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("first = %v", got)
	}

	if got := f.Fresh([]string{"a", "c"}); !slices.Equal(got, []string{"c"}) {
		t.Fatalf("duplicate = %v", got)
	}

	now = now.Add(RestartDuplicateWindow)

	if got := f.Fresh([]string{"a"}); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("after window = %v", got)
	}
}

func TestActiveForSkipsFinishedAndUntargeted(t *testing.T) {
	now := time.Unix(1000, 0)
	warnings := []Warning{
		{ID: "active", CreatedAt: now, RepetitionPeriod: 60},
		{ID: "finished", CreatedAt: now.Add(-time.Hour), RepetitionPeriod: 1, NumberOfBroadcasts: 1},
		{ID: "elsewhere", CreatedAt: now, RepetitionPeriod: 60},
	}

	got := ActiveFor(warnings, func(w *Warning) bool { return w.ID != "elsewhere" }, now)
	if len(got) != 1 || got[0].ID != "active" {
		t.Fatalf("got %+v", got)
	}
}

func TestDistributorBroadcastsSingleBroadcastWithZeroPeriod(t *testing.T) {
	store := &fakeStore{}
	rec := &recorder{}
	d := NewDistributor(store, zap.NewNop(), rec)

	if err := d.Prime(context.Background()); err != nil {
		t.Fatal(err)
	}

	store.warnings = []Warning{{ID: "once", CreatedAt: time.Now(), NumberOfBroadcasts: 1}}

	if err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(rec.broadcast, []string{"once"}) {
		t.Fatalf("broadcast %v", rec.broadcast)
	}
}

func TestRestartFilterForget(t *testing.T) {
	f := NewRestartFilter()

	f.Fresh([]string{"a"})
	f.Forget([]string{"a"})

	if got := f.Fresh([]string{"a"}); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("after forget = %v", got)
	}
}

func TestDistributorRestartIndication(t *testing.T) {
	tai := func(tac string) models.Tai {
		return models.Tai{PlmnID: &models.PlmnID{Mcc: "001", Mnc: "01"}, Tac: tac}
	}
	created := time.Now().Add(-9 * time.Minute)
	store := &fakeStore{warnings: []Warning{
		{ID: "here", CreatedAt: created, RepetitionPeriod: 60, NumberOfBroadcasts: 10, TrackingAreas: []models.Tai{tai("000001")}},
		{ID: "elsewhere", CreatedAt: created, RepetitionPeriod: 60, TrackingAreas: []models.Tai{tai("000002")}},
		{ID: "everywhere", CreatedAt: created, RepetitionPeriod: 60},
	}}
	rec := &recorder{}
	other := &recorder{}
	d := NewDistributor(store, zap.NewNop(), rec, other)

	ind := RestartIndication{Radio: "enb", Cells: []CellID{{Identity: 1}}, TAIs: []models.Tai{tai("000001")}}

	d.RestartIndication(context.Background(), rec, ind)

	if len(rec.reloads) != 2 || rec.reloads[0].ID != "here" || rec.reloads[1].ID != "everywhere" {
		t.Fatalf("reloads %+v", rec.reloads)
	}

	if rec.reloads[0].NumberOfBroadcasts != 1 {
		t.Fatalf("reloaded with %d broadcasts, want the 1 remaining", rec.reloads[0].NumberOfBroadcasts)
	}

	if rec.targets[0].Radio != "enb" || len(rec.targets[0].Cells) != 1 {
		t.Fatalf("target %+v", rec.targets[0])
	}

	if len(other.reloads) != 0 {
		t.Fatal("reload sent through a broadcaster that did not report the restart")
	}

	d.RestartIndication(context.Background(), rec, ind)

	if len(rec.reloads) != 2 {
		t.Fatal("duplicate restart indication was not ignored")
	}

	d.RestartIndication(context.Background(), other, ind)

	if len(other.reloads) != 2 {
		t.Fatalf("restart indication through another interface was ignored: %+v", other.reloads)
	}
}

func TestDistributorRadioSetupSendsActiveWarnings(t *testing.T) {
	tai := models.Tai{PlmnID: &models.PlmnID{Mcc: "001", Mnc: "01"}, Tac: "000001"}
	now := time.Now()
	store := &fakeStore{warnings: []Warning{
		{ID: "active", CreatedAt: now, RepetitionPeriod: 60},
		{ID: "cancelled", CreatedAt: now, RepetitionPeriod: 60, CancelledAt: &now},
		{ID: "finished", CreatedAt: now.Add(-time.Hour), RepetitionPeriod: 1, NumberOfBroadcasts: 1},
		{ID: "elsewhere", CreatedAt: now, RepetitionPeriod: 60, TrackingAreas: []models.Tai{{PlmnID: tai.PlmnID, Tac: "000002"}}},
	}}
	rec := &recorder{}
	d := NewDistributor(store, zap.NewNop(), rec)

	d.RadioSetup(context.Background(), rec, "gnb", []models.Tai{tai})

	if len(rec.reloads) != 1 || rec.reloads[0].ID != "active" || rec.targets[0].Radio != "gnb" || len(rec.targets[0].Cells) != 0 {
		t.Fatalf("reloads %+v, targets %+v", rec.reloads, rec.targets)
	}
}

func TestDistributorResendsCancelWhenCancelledAgain(t *testing.T) {
	first := time.Unix(1000, 0)
	again := time.Unix(2000, 0)
	store := &fakeStore{warnings: []Warning{{ID: "w", CreatedAt: first, RepetitionPeriod: 60, CancelledAt: &first}}}
	rec := &recorder{}
	d := NewDistributor(store, zap.NewNop(), rec)

	if err := d.Prime(context.Background()); err != nil {
		t.Fatal(err)
	}

	if err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(rec.cancelled) != 0 {
		t.Fatalf("cancelled %v without a new cancel", rec.cancelled)
	}

	store.warnings[0].CancelledAt = &again

	if err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(rec.cancelled, []string{"w"}) {
		t.Fatalf("cancelled %v", rec.cancelled)
	}
}

func TestDistributorCatchUpSkipsFinishedAndSendsRemaining(t *testing.T) {
	store := &fakeStore{}
	rec := &recorder{}
	d := NewDistributor(store, zap.NewNop(), rec)

	if err := d.Prime(context.Background()); err != nil {
		t.Fatal(err)
	}

	store.warnings = []Warning{
		{ID: "finished", CreatedAt: time.Now().Add(-time.Hour), RepetitionPeriod: 60, NumberOfBroadcasts: 10},
		{ID: "running", CreatedAt: time.Now().Add(-9 * time.Minute), RepetitionPeriod: 60, NumberOfBroadcasts: 10},
	}

	if err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(rec.broadcast, []string{"running"}) {
		t.Fatalf("broadcast %v", rec.broadcast)
	}

	if rec.counts[0] != 1 {
		t.Fatalf("sent %d broadcasts, want the 1 remaining", rec.counts[0])
	}
}
