// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package pws

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/ellanetworks/core/internal/models"
	"go.uber.org/zap"
)

type Store interface {
	ListWarnings(ctx context.Context) ([]Warning, error)
}

type CellID struct {
	PLMN     [3]byte
	NR       bool
	Identity uint64
}

func (c CellID) key() string {
	return fmt.Sprintf("%x/%t/%x", c.PLMN, c.NR, c.Identity)
}

type RestartIndication struct {
	Radio any
	Cells []CellID
	TAIs  []models.Tai
}

type Target struct {
	Radio any
	Cells []CellID
}

type Broadcaster interface {
	WriteReplaceWarning(ctx context.Context, w *Warning, target *Target)
	StopWarning(ctx context.Context, w *Warning)
	RadioTAIs() []models.Tai
}

type Distributor struct {
	store        Store
	broadcasters []Broadcaster
	log          *zap.Logger
	cancelled    map[string]time.Time
	restarts     *RestartFilter
}

func NewDistributor(store Store, log *zap.Logger, broadcasters ...Broadcaster) *Distributor {
	return &Distributor{store: store, broadcasters: broadcasters, log: log, restarts: NewRestartFilter()}
}

func (d *Distributor) RadioSetup(ctx context.Context, from Broadcaster, radio any, served []models.Tai) {
	warnings, err := d.store.ListWarnings(ctx)
	if err != nil {
		d.log.Error("failed to read public warnings to synchronize a radio", zap.Error(err))
		return
	}

	now := time.Now()
	target := &Target{Radio: radio}

	for _, w := range ActiveFor(warnings, func(w *Warning) bool { return w.Targets(served) }, now) {
		reload := w.Reload(now)
		from.WriteReplaceWarning(ctx, &reload, target)
	}
}

func (d *Distributor) RestartIndication(ctx context.Context, from Broadcaster, ind RestartIndication) {
	keys := make([]string, 0, len(ind.Cells))
	cells := make(map[string]CellID, len(ind.Cells))

	via := d.broadcasterIndex(from)

	for _, c := range ind.Cells {
		key := fmt.Sprintf("%d/%s", via, c.key())
		keys = append(keys, key)
		cells[key] = c
	}

	fresh := d.restarts.Fresh(keys)
	if len(fresh) == 0 {
		d.log.Info("ignoring duplicate PWS Restart Indication")
		return
	}

	warnings, err := d.store.ListWarnings(ctx)
	if err != nil {
		d.restarts.Forget(fresh)
		d.log.Error("failed to read public warnings to reload", zap.Error(err))

		return
	}

	target := &Target{Radio: ind.Radio, Cells: make([]CellID, 0, len(fresh))}
	for _, key := range fresh {
		target.Cells = append(target.Cells, cells[key])
	}

	now := time.Now()
	active := ActiveFor(warnings, func(w *Warning) bool { return w.Targets(ind.TAIs) }, now)

	d.log.Info("reloading public warnings after PWS restart", zap.Int("warnings", len(active)), zap.Int("cells", len(target.Cells)))

	for i := range active {
		reload := active[i].Reload(now)
		from.WriteReplaceWarning(ctx, &reload, target)
	}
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

	d.cancelled = make(map[string]time.Time, len(warnings))

	for _, w := range warnings {
		d.cancelled[w.ID] = cancelledAt(&w)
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

	var wg sync.WaitGroup

	now := time.Now()

	for i := range warnings {
		w := &warnings[i]
		at := cancelledAt(w)

		previous, known := d.cancelled[w.ID]
		d.cancelled[w.ID] = at

		switch {
		case !known && at.IsZero():
			if w.State(now) != StateActive && now.Sub(w.CreatedAt) > newWarningGrace {
				continue
			}

			reload := w.Reload(now)

			d.log.Info("broadcasting public warning", zap.String("id", w.ID), zap.Uint16("message_identifier", w.MessageIdentifier), zap.Uint16("serial_number", w.SerialNumber))
			d.logUnknownTrackingAreas(w)

			for _, b := range d.broadcasters {
				wg.Go(func() { b.WriteReplaceWarning(ctx, &reload, nil) })
			}
		case known && !at.IsZero() && !at.Equal(previous):
			d.log.Info("cancelling public warning", zap.String("id", w.ID), zap.Uint16("message_identifier", w.MessageIdentifier), zap.Uint16("serial_number", w.SerialNumber))

			for _, b := range d.broadcasters {
				wg.Go(func() { b.StopWarning(ctx, w) })
			}
		}
	}

	wg.Wait()

	return nil
}

func (d *Distributor) broadcasterIndex(b Broadcaster) int {
	for i, candidate := range d.broadcasters {
		if candidate == b {
			return i
		}
	}

	return -1
}

func (d *Distributor) logUnknownTrackingAreas(w *Warning) {
	if len(w.TrackingAreas) == 0 {
		return
	}

	var served []models.Tai
	for _, b := range d.broadcasters {
		served = append(served, b.RadioTAIs()...)
	}

	var unknown []string

	for _, t := range w.TrackingAreas {
		if t.PlmnID != nil && !slices.ContainsFunc(served, t.Equal) {
			unknown = append(unknown, t.PlmnID.Mcc+t.PlmnID.Mnc+"-"+t.Tac)
		}
	}

	if len(unknown) > 0 {
		d.log.Warn("no connected radio serves these tracking areas", zap.String("id", w.ID), zap.Strings("tracking_areas", unknown))
	}
}

type RestartFilter struct {
	mu     sync.Mutex
	window time.Duration
	seen   map[string]time.Time
	now    func() time.Time
}

const (
	RestartDuplicateWindow = 5 * time.Second
	newWarningGrace        = 10 * time.Second
)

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

func (f *RestartFilter) Forget(cells []string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, cell := range cells {
		delete(f.seen, cell)
	}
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

func cancelledAt(w *Warning) time.Time {
	if w.CancelledAt == nil {
		return time.Time{}
	}

	return *w.CancelledAt
}
