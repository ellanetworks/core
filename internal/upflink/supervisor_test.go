// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upflink

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type supervisedRuns struct {
	mu      sync.Mutex
	active  map[string]int
	started map[WorkerAddress]int
	overlap bool
}

func (r *supervisedRuns) run(ctx context.Context, w WorkerAddress) error {
	r.mu.Lock()
	r.active[w.Name]++
	r.started[w]++

	if r.active[w.Name] > 1 {
		r.overlap = true
	}

	fail := w.Address == "flaky:1"
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.active[w.Name]--
		r.mu.Unlock()
	}()

	if fail {
		return errors.New("refused")
	}

	<-ctx.Done()

	return ctx.Err()
}

func (r *supervisedRuns) snapshot() (map[string]int, map[WorkerAddress]int, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	active := make(map[string]int, len(r.active))
	for k, v := range r.active {
		active[k] = v
	}

	started := make(map[WorkerAddress]int, len(r.started))
	for k, v := range r.started {
		started[k] = v
	}

	return active, started, r.overlap
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}

		time.Sleep(time.Millisecond)
	}
}

func TestSupervisorKeepsOneConnectionPerEnrolledWorker(t *testing.T) {
	runs := &supervisedRuns{active: map[string]int{}, started: map[WorkerAddress]int{}}
	s := NewSupervisor(t.Context(), runs.run)
	s.initial, s.limit = time.Millisecond, 10*time.Millisecond

	a, b := WorkerAddress{"a", "pin-a", "a:1"}, WorkerAddress{"b", "pin-b", "b:1"}
	s.Set([]WorkerAddress{a, b})
	s.Set([]WorkerAddress{a, b})

	eventually(t, "both workers connected", func() bool {
		active, _, _ := runs.snapshot()
		return active["a"] == 1 && active["b"] == 1
	})

	moved := WorkerAddress{"a", "pin-a", "a:2"}
	s.Set([]WorkerAddress{moved})

	eventually(t, "a reconnected at its new address and b stopped", func() bool {
		active, started, _ := runs.snapshot()
		return active["a"] == 1 && active["b"] == 0 && started[moved] == 1
	})

	flaky := WorkerAddress{"c", "pin-c", "flaky:1"}
	s.Set([]WorkerAddress{moved, flaky})

	eventually(t, "a refused connection is retried", func() bool {
		_, started, _ := runs.snapshot()
		return started[flaky] >= 3
	})

	s.Close()

	active, started, overlap := runs.snapshot()
	if active["a"] != 0 || active["c"] != 0 {
		t.Fatalf("runs still active after close: %v", active)
	}

	if overlap {
		t.Fatal("two connections to the same worker ran at once")
	}

	if started[a] != 1 || started[b] != 1 || started[moved] != 1 {
		t.Fatalf("an unchanged worker was reconnected: %v", started)
	}
}
