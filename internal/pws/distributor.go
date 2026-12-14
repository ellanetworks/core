// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package pws

import (
	"context"
	"sync"
	"time"

	"go.uber.org/zap"
)

type Store interface {
	ListWarnings(ctx context.Context) ([]Warning, error)
}

type Broadcaster interface {
	BroadcastWarning(ctx context.Context, w *Warning)
	CancelWarning(ctx context.Context, w *Warning)
}

type Distributor struct {
	store        Store
	broadcasters []Broadcaster
	log          *zap.Logger
	now          func() time.Time
	cancelled    map[string]bool
}

func NewDistributor(store Store, log *zap.Logger, broadcasters ...Broadcaster) *Distributor {
	return &Distributor{store: store, broadcasters: broadcasters, log: log, now: time.Now}
}

func (d *Distributor) Run(ctx context.Context, wakeup <-chan struct{}) {
	if err := d.Prime(ctx); err != nil {
		d.log.Error("failed to read public warnings", zap.Error(err))
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-wakeup:
			if err := d.Sync(ctx); err != nil {
				d.log.Error("failed to distribute public warnings", zap.Error(err))
			}
		}
	}
}

func (d *Distributor) Prime(ctx context.Context) error {
	warnings, err := d.store.ListWarnings(ctx)
	if err != nil {
		return err
	}

	d.cancelled = make(map[string]bool, len(warnings))

	for _, w := range warnings {
		d.cancelled[w.ID] = w.CancelledAt != nil
	}

	return nil
}

func (d *Distributor) Sync(ctx context.Context) error {
	if d.cancelled == nil {
		return d.Prime(ctx)
	}

	warnings, err := d.store.ListWarnings(ctx)
	if err != nil {
		return err
	}

	now := d.now()

	var wg sync.WaitGroup

	for i := range warnings {
		w := &warnings[i]
		cancelled := w.CancelledAt != nil

		wasCancelled, known := d.cancelled[w.ID]
		d.cancelled[w.ID] = cancelled

		switch {
		case !known && w.State(now) == StateActive:
			d.log.Info("broadcasting public warning", zap.String("id", w.ID), zap.Uint16("message_identifier", w.MessageIdentifier), zap.Uint16("serial_number", w.SerialNumber))

			for _, b := range d.broadcasters {
				wg.Go(func() { b.BroadcastWarning(ctx, w) })
			}
		case known && !wasCancelled && cancelled:
			d.log.Info("cancelling public warning", zap.String("id", w.ID), zap.Uint16("message_identifier", w.MessageIdentifier), zap.Uint16("serial_number", w.SerialNumber))

			for _, b := range d.broadcasters {
				wg.Go(func() { b.CancelWarning(ctx, w) })
			}
		}
	}

	wg.Wait()

	return nil
}

type RestartFilter struct {
	mu     sync.Mutex
	window time.Duration
	seen   map[string]time.Time
	now    func() time.Time
}

const RestartDuplicateWindow = 5 * time.Second

func NewRestartFilter() *RestartFilter {
	return &RestartFilter{window: RestartDuplicateWindow, seen: map[string]time.Time{}, now: time.Now}
}

func (f *RestartFilter) Fresh(cells []string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	now := f.now()

	for cell, at := range f.seen {
		if now.Sub(at) >= f.window {
			delete(f.seen, cell)
		}
	}

	fresh := make([]string, 0, len(cells))

	for _, cell := range cells {
		if _, dup := f.seen[cell]; dup {
			continue
		}

		f.seen[cell] = now
		fresh = append(fresh, cell)
	}

	return fresh
}

func ActiveFor(warnings []Warning, supported func(*Warning) bool, now time.Time) []Warning {
	out := make([]Warning, 0, len(warnings))

	for i := range warnings {
		if warnings[i].State(now) == StateActive && supported(&warnings[i]) {
			out = append(out, warnings[i])
		}
	}

	return out
}
