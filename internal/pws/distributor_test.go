// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package pws

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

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
}

func (r *recorder) BroadcastWarning(_ context.Context, w *Warning) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.broadcast = append(r.broadcast, w.ID)
}

func (r *recorder) CancelWarning(_ context.Context, w *Warning) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.cancelled = append(r.cancelled, w.ID)
}

func TestDistributorSendsNothingForWarningsPresentAtStartup(t *testing.T) {
	now := time.Unix(1000, 0)
	store := &fakeStore{warnings: []Warning{{ID: "old", CreatedAt: now, RepetitionPeriod: 60}}}
	rec := &recorder{}
	d := NewDistributor(store, zap.NewNop(), rec)
	d.now = func() time.Time { return now }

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
	d.now = func() time.Time { return now }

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
	d.now = func() time.Time { return now }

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
