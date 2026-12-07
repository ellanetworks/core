// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/upf"
	"github.com/ellanetworks/core/internal/upflink"
	"go.uber.org/zap"
)

const deletedSessionMemory = time.Minute

type controllerID = upflink.Controller

type workerOwner struct {
	generation uint64
	id         controllerID
	link       upflink.ControllerLink
	deadline   time.Time
	grace      time.Duration
	superseded bool
	sessions   map[uint64]*workerBinding
	deleted    map[uint64]time.Time
}

func (o *workerOwner) expired(now time.Time) bool {
	return o.link == nil && !o.deadline.After(now)
}

type workerBinding struct {
	mu                 sync.Mutex
	owner              *workerOwner
	external, internal uint64
	digest             [32]byte
	response           *models.EstablishResponse
	routerRegistered   bool
	deleting           bool
	imsi               string
	prefixes           []netip.Prefix
	started, ended     time.Time
}

type filterKey struct {
	policy    string
	direction models.Direction
}

type workerEngine interface {
	EstablishSession(ctx context.Context, r *models.EstablishRequest) (*models.EstablishResponse, error)
	ModifySession(ctx context.Context, r *models.ModifyRequest) (*models.ModifyResponse, error)
	DeleteSession(ctx context.Context, seid uint64) ([]models.UsageReport, error)
	QueryUsage(ctx context.Context, seid uint64, trigger models.UsageReportTrigger) ([]models.UsageReport, error)
	SuppressDownlinkDataNotification(ctx context.Context, seid uint64)
	ClearDownlinkDataNotification(ctx context.Context, seid uint64)
	RegisterIPv6Session(ctx context.Context, r *models.IPv6SessionRegistration) error
	UnregisterIPv6Session(ctx context.Context, seid uint64, teid uint32) error
	UpdateFilters(ctx context.Context, policy string, direction models.Direction, rules []models.FilterRule) error
	ApplyDatapathSettings(nat, flowAccounting bool) error
	HasSession(seid uint64) bool
}

type sharedWorker struct {
	mu         sync.Mutex
	settingsMu sync.Mutex
	owners     map[controllerID]*workerOwner
	bindings   map[uint64]*workerBinding
	flows      map[string][]*workerBinding
	retired    []*workerBinding
	next       uint64
	nextOwner  uint64
	addresses  map[netip.Prefix]*workerBinding
	writer     *workerOwner
	configured bool
	filters    map[filterKey]bool
	seen       map[filterKey]bool
	capacity   uint32
	engine     workerEngine
	status     func() upflink.Status
	trust      *upflink.ControllerTrust
}

var _ upflink.Datapath = (*sharedWorker)(nil)

func newSharedWorker(capacity uint32, trust *upflink.ControllerTrust) *sharedWorker {
	return &sharedWorker{
		owners:    make(map[controllerID]*workerOwner),
		bindings:  make(map[uint64]*workerBinding),
		addresses: make(map[netip.Prefix]*workerBinding),
		flows:     make(map[string][]*workerBinding),
		filters:   make(map[filterKey]bool),
		capacity:  capacity,
		trust:     trust,
	}
}

func (w *sharedWorker) owner(c controllerID) (*workerOwner, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	o := w.owners[c]
	if o == nil || o.link == nil || o.superseded || !w.trust.Allows(c.Pin) {
		return nil, upflink.ErrDisconnected
	}

	return o, nil
}

func (w *sharedWorker) Attach(c controllerID, grace time.Duration, link upflink.ControllerLink) (upflink.Status, error) {
	o, err := w.attach(c, grace, link)
	if err != nil {
		return upflink.Status{}, err
	}

	return w.reportStatus(o), nil
}

func (w *sharedWorker) attach(c controllerID, grace time.Duration, link upflink.ControllerLink) (*workerOwner, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.trust.Allows(c.Pin) {
		return nil, errors.New("controller no longer trusted")
	}

	now := time.Now()

	for _, old := range w.owners {
		if old.id.Pin == c.Pin && old.id.Epoch != c.Epoch && !old.superseded {
			old.superseded = true
			old.deadline = now

			if old.link != nil {
				old.link.Close()
			}
		}
	}

	o := w.owners[c]
	if o == nil || (o.expired(now) && len(o.sessions) == 0) {
		w.nextOwner++
		o = &workerOwner{id: c, generation: w.nextOwner, sessions: map[uint64]*workerBinding{}, deleted: map[uint64]time.Time{}}
		w.owners[c] = o
	}

	if o.link != nil {
		return nil, errors.New("controller already connected")
	}

	if !o.deadline.IsZero() && !now.Before(o.deadline) && len(o.sessions) > 0 {
		return nil, errors.New("expired controller sessions awaiting cleanup")
	}

	o.link = link
	o.grace = grace
	o.deadline = time.Time{}

	if w.writer == nil {
		w.writer = o
	}

	return o, nil
}

func (w *sharedWorker) Detach(c controllerID, link upflink.ControllerLink) {
	w.mu.Lock()
	defer w.mu.Unlock()

	o := w.owners[c]
	if o == nil || o.link != link {
		return
	}

	o.link = nil

	o.deadline = time.Now()
	if !o.superseded {
		o.deadline = o.deadline.Add(o.grace)
	}

	if w.writer == o {
		w.writer = nil
		w.seen = nil

		for _, other := range w.owners {
			if other.link != nil {
				w.writer = other
				break
			}
		}
	}
}

func (w *sharedWorker) reportStatus(o *workerOwner) upflink.Status {
	s := w.status()

	w.mu.Lock()
	defer w.mu.Unlock()

	s.Shared = true
	s.OwnerGeneration = o.generation
	s.TotalSessions = uint32(len(w.bindings))
	s.OwnedSessions = uint32(len(o.sessions))
	s.SettingsWriter = w.writer == o
	s.SettingsReady = w.configured

	return s
}

func (w *sharedWorker) Status(c controllerID) (upflink.Status, error) {
	o, err := w.owner(c)
	if err != nil {
		return upflink.Status{}, err
	}

	return w.reportStatus(o), nil
}

func (w *sharedWorker) UpdateControllers(c controllerID, set upflink.ControllerSet) error {
	if _, err := w.owner(c); err != nil {
		return err
	}

	if err := w.trust.Update(c.Pin, set); err != nil {
		return err
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	for _, other := range w.owners {
		if other.link != nil && !w.trust.Allows(other.id.Pin) {
			other.link.Close()
		}
	}

	return nil
}

func (w *sharedWorker) maintain(ctx context.Context, changes <-chan struct{}) {
	var wg sync.WaitGroup
	defer wg.Wait()

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			w.expire(ctx, now)
		case <-changes:
			w.announce(ctx, &wg)
		}
	}
}

func (w *sharedWorker) announce(ctx context.Context, wg *sync.WaitGroup) {
	w.mu.Lock()

	live := make([]*workerOwner, 0, len(w.owners))

	for _, o := range w.owners {
		if o.link != nil {
			live = append(live, o)
		}
	}
	w.mu.Unlock()

	for _, o := range live {
		s := w.reportStatus(o)

		w.mu.Lock()
		link := o.link
		w.mu.Unlock()

		if link != nil {
			wg.Go(func() { _ = link.Availability(ctx, s) })
		}
	}
}

func (w *sharedWorker) settingsWriter(c controllerID) error {
	o, err := w.owner(c)
	if err != nil {
		return err
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	if w.writer != o {
		return errors.New("controller is not the UPF settings writer")
	}

	return nil
}

func (w *sharedWorker) BeginSettings(_ context.Context, c controllerID) error {
	if err := w.settingsWriter(c); err != nil {
		return err
	}

	w.settingsMu.Lock()
	defer w.settingsMu.Unlock()

	w.mu.Lock()
	w.seen = map[filterKey]bool{}
	w.mu.Unlock()

	return nil
}

func (w *sharedWorker) ApplySettings(_ context.Context, c controllerID, nat, flowAccounting bool) error {
	if err := w.settingsWriter(c); err != nil {
		return err
	}

	w.settingsMu.Lock()
	defer w.settingsMu.Unlock()

	return w.engine.ApplyDatapathSettings(nat, flowAccounting)
}

func (w *sharedWorker) UpdateFilters(ctx context.Context, c controllerID, policy string, direction models.Direction, rules []models.FilterRule) error {
	if err := w.settingsWriter(c); err != nil {
		return err
	}

	w.settingsMu.Lock()
	defer w.settingsMu.Unlock()

	if err := w.engine.UpdateFilters(ctx, policy, direction, rules); err != nil {
		return err
	}

	key := filterKey{policy, direction}
	if len(rules) == 0 {
		delete(w.filters, key)
	} else {
		w.filters[key] = true
	}

	w.mu.Lock()
	if w.seen != nil {
		w.seen[key] = true
	}
	w.mu.Unlock()

	return nil
}

func (w *sharedWorker) CommitSettings(ctx context.Context, c controllerID) error {
	if err := w.settingsWriter(c); err != nil {
		return err
	}

	w.settingsMu.Lock()
	defer w.settingsMu.Unlock()

	w.mu.Lock()
	seen := w.seen
	w.mu.Unlock()

	if seen == nil {
		return errors.New("no UPF settings sync in progress")
	}

	for key := range w.filters {
		if !seen[key] {
			if err := w.engine.UpdateFilters(ctx, key.policy, key.direction, nil); err != nil {
				return err
			}

			delete(w.filters, key)
		}
	}

	w.mu.Lock()
	w.seen = nil
	w.configured = true
	w.mu.Unlock()

	return nil
}

func workerPrefixes(r *models.EstablishRequest) []netip.Prefix {
	out := slices.Clone(r.FramedRoutes)
	for _, p := range r.PDRs {
		a := p.PDI.UEIPAddress.Unmap()
		if !a.IsValid() {
			continue
		}

		bits := 32
		if a.Is6() {
			bits = 64
		}

		prefix := netip.PrefixFrom(a, bits).Masked()
		if !slices.Contains(out, prefix) {
			out = append(out, prefix)
		}
	}

	return out
}

func (w *sharedWorker) Establish(ctx context.Context, c controllerID, r *models.EstablishRequest) (*models.EstablishResponse, error) {
	if r == nil || r.SEID == 0 {
		return nil, errors.New("missing session identity")
	}

	o, err := w.owner(c)
	if err != nil {
		return nil, err
	}

	encoded, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}

	digest := sha256.Sum256(encoded)
	prefixes := workerPrefixes(r)

	if err := w.evictExpired(ctx, prefixes); err != nil {
		return nil, err
	}

	w.mu.Lock()

	if !w.configured {
		w.mu.Unlock()
		return nil, errors.New("UPF settings not synchronized")
	}

	if _, deleted := o.deleted[r.SEID]; deleted {
		w.mu.Unlock()
		return nil, upflink.ErrSessionDeleted
	}

	if old := o.sessions[r.SEID]; old != nil {
		w.mu.Unlock()

		old.mu.Lock()
		defer old.mu.Unlock()

		if old.digest != digest || old.response == nil || old.deleting {
			return nil, errors.New("conflicting or incomplete session establishment")
		}

		return old.response, nil
	}

	if len(w.bindings) >= int(w.capacity) {
		w.mu.Unlock()
		return nil, models.ErrDatapathCapacity
	}

	for _, prefix := range prefixes {
		if w.addresses[prefix] != nil {
			w.mu.Unlock()
			return nil, errors.New("UE address still assigned to another session")
		}
	}

	w.next++
	b := &workerBinding{owner: o, internal: w.next, external: r.SEID, digest: digest, started: time.Now(), imsi: r.IMSI, prefixes: prefixes}
	b.mu.Lock()
	defer b.mu.Unlock()

	w.bindings[b.internal] = b
	o.sessions[r.SEID] = b

	for _, prefix := range prefixes {
		w.addresses[prefix] = b
	}

	w.flows[b.imsi] = append(w.flows[b.imsi], b)
	w.mu.Unlock()

	if err := ctx.Err(); err != nil {
		w.forget(b)
		return nil, err
	}

	cmd := *r
	cmd.SEID = b.internal

	res, err := w.engine.EstablishSession(ctx, &cmd)
	if err != nil {
		if !w.engine.HasSession(b.internal) {
			w.forget(b)
		}

		return nil, err
	}

	b.response = res

	return res, nil
}

func (w *sharedWorker) session(c controllerID, seid uint64) (*workerBinding, error) {
	o, err := w.owner(c)
	if err != nil {
		return nil, err
	}

	w.mu.Lock()
	b := o.sessions[seid]
	w.mu.Unlock()

	if b == nil {
		return nil, models.ErrSessionNotFound
	}

	b.mu.Lock()

	w.mu.Lock()
	current := w.bindings[b.internal] == b
	w.mu.Unlock()

	if !current {
		b.mu.Unlock()
		return nil, models.ErrSessionNotFound
	}

	return b, nil
}

func (w *sharedWorker) Modify(ctx context.Context, c controllerID, r *models.ModifyRequest) (*models.ModifyResponse, error) {
	b, err := w.session(c, r.SEID)
	if err != nil {
		return nil, err
	}
	defer b.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m := *r
	m.SEID = b.internal

	return w.engine.ModifySession(ctx, &m)
}

func (w *sharedWorker) Delete(ctx context.Context, c controllerID, seid uint64) ([]models.UsageReport, error) {
	o, err := w.owner(c)
	if err != nil {
		return nil, err
	}

	w.mu.Lock()
	o.deleted[seid] = time.Now()
	w.mu.Unlock()

	b, err := w.session(c, seid)
	if err != nil {
		return nil, err
	}
	defer b.mu.Unlock()

	return w.remove(ctx, b)
}

func (w *sharedWorker) QueryUsage(ctx context.Context, c controllerID, seid uint64, trigger models.UsageReportTrigger) ([]models.UsageReport, error) {
	b, err := w.session(c, seid)
	if err != nil {
		return nil, err
	}
	defer b.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return w.engine.QueryUsage(ctx, b.internal, trigger)
}

func (w *sharedWorker) SuppressDownlinkNotification(ctx context.Context, c controllerID, seid uint64) error {
	b, err := w.session(c, seid)
	if err != nil {
		return err
	}
	defer b.mu.Unlock()

	w.engine.SuppressDownlinkDataNotification(ctx, b.internal)

	return nil
}

func (w *sharedWorker) ClearDownlinkNotification(ctx context.Context, c controllerID, seid uint64) error {
	b, err := w.session(c, seid)
	if err != nil {
		return err
	}
	defer b.mu.Unlock()

	w.engine.ClearDownlinkDataNotification(ctx, b.internal)

	return nil
}

func (w *sharedWorker) RegisterIPv6(ctx context.Context, c controllerID, r *models.IPv6SessionRegistration) error {
	b, err := w.session(c, r.SEID)
	if err != nil {
		return err
	}
	defer b.mu.Unlock()

	if b.response == nil || r.UplinkTEID != b.response.N3TEID {
		return errors.New("invalid IPv6 session binding")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	reg := *r
	reg.SEID = b.internal

	if err := w.engine.RegisterIPv6Session(ctx, &reg); err != nil {
		return err
	}

	b.routerRegistered = true

	return nil
}

func (w *sharedWorker) UnregisterIPv6(ctx context.Context, c controllerID, seid uint64, teid uint32) error {
	b, err := w.session(c, seid)
	if err != nil {
		return err
	}
	defer b.mu.Unlock()

	if b.response == nil || teid != b.response.N3TEID {
		return errors.New("invalid IPv6 tunnel identity")
	}

	if err := w.engine.UnregisterIPv6Session(ctx, b.internal, teid); err != nil {
		return err
	}

	b.routerRegistered = false

	return nil
}

func (w *sharedWorker) forget(b *workerBinding) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.bindings[b.internal] != b {
		return
	}

	delete(w.bindings, b.internal)

	for _, prefix := range b.prefixes {
		if w.addresses[prefix] == b {
			delete(w.addresses, prefix)
		}
	}

	delete(b.owner.sessions, b.external)
	b.ended = time.Now()
	w.retired = append(w.retired, b)
}

func (w *sharedWorker) remove(ctx context.Context, b *workerBinding) ([]models.UsageReport, error) {
	b.deleting = true

	if b.routerRegistered {
		if err := w.engine.UnregisterIPv6Session(ctx, b.internal, b.response.N3TEID); err != nil {
			return nil, err
		}

		b.routerRegistered = false
	}

	usage, err := w.engine.DeleteSession(ctx, b.internal)
	if err == nil || errors.Is(err, models.ErrSessionNotFound) {
		w.forget(b)
	}

	return usage, err
}

func (w *sharedWorker) expire(ctx context.Context, now time.Time) {
	var stale []*workerBinding

	w.mu.Lock()
	for id, o := range w.owners {
		for seid, at := range o.deleted {
			if now.Sub(at) > deletedSessionMemory {
				delete(o.deleted, seid)
			}
		}

		if o.expired(now) {
			if len(o.sessions) == 0 {
				delete(w.owners, id)
			}

			for _, b := range o.sessions {
				stale = append(stale, b)
			}
		}
	}

	for len(w.retired) > 0 && now.Sub(w.retired[0].ended) > 2*upf.InactiveFlowTimeout {
		b := w.retired[0]
		w.retired[0] = nil
		w.retired = w.retired[1:]
		imsi := b.imsi

		rows := slices.DeleteFunc(w.flows[imsi], func(other *workerBinding) bool { return b == other })
		if len(rows) == 0 {
			delete(w.flows, imsi)
		} else {
			w.flows[imsi] = rows
		}
	}
	w.mu.Unlock()

	for _, b := range stale {
		if err := w.removeIfExpired(ctx, b, now); err != nil {
			logger.UpfLog.Warn("Expired controller session cleanup failed", logger.SEID(b.internal), zap.Error(err))
		}
	}
}

func (w *sharedWorker) removeIfExpired(ctx context.Context, b *workerBinding, now time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	w.mu.Lock()
	expired := w.bindings[b.internal] == b && b.owner.expired(now)
	w.mu.Unlock()

	if !expired {
		return nil
	}

	if _, err := w.remove(ctx, b); err != nil && !errors.Is(err, models.ErrSessionNotFound) {
		return err
	}

	return nil
}

func (w *sharedWorker) evictExpired(ctx context.Context, prefixes []netip.Prefix) error {
	now := time.Now()

	var stale []*workerBinding

	w.mu.Lock()
	for _, prefix := range prefixes {
		if b := w.addresses[prefix]; b != nil && b.owner.expired(now) && !slices.Contains(stale, b) {
			stale = append(stale, b)
		}
	}
	w.mu.Unlock()

	for _, b := range stale {
		if err := w.removeIfExpired(ctx, b, now); err != nil {
			return fmt.Errorf("release the expired session holding a UE address: %w", err)
		}
	}

	return nil
}

func (w *sharedWorker) destination(id uint64) (*workerBinding, upflink.ControllerLink) {
	w.mu.Lock()
	defer w.mu.Unlock()

	b := w.bindings[id]
	if b == nil {
		return nil, nil
	}

	if !w.trust.Allows(b.owner.id.Pin) {
		return b, nil
	}

	return b, b.owner.link
}

func (w *sharedWorker) HandleDownlinkDataReport(ctx context.Context, d *models.DownlinkDataReport) error {
	b, link := w.destination(d.SEID)
	if b == nil {
		return models.ErrSessionNotFound
	}

	if link == nil {
		return upflink.ErrDisconnected
	}

	report := *d
	report.SEID = b.external

	return link.Downlink(ctx, &report)
}

func (w *sharedWorker) HandleErrorIndicationReport(ctx context.Context, d *models.ErrorIndicationReport) error {
	b, link := w.destination(d.SEID)
	if b == nil {
		return models.ErrSessionNotFound
	}

	if link == nil {
		return upflink.ErrDisconnected
	}

	report := *d
	report.SEID = b.external

	return link.ErrorIndication(ctx, &report)
}

func (w *sharedWorker) UserPlaneSessionCleaned(ctx context.Context, id uint64) {
	w.mu.Lock()
	b := w.bindings[id]
	w.mu.Unlock()

	if b == nil {
		return
	}

	b.mu.Lock()

	var link upflink.ControllerLink

	w.mu.Lock()

	current := w.bindings[id] == b
	if current && w.trust.Allows(b.owner.id.Pin) {
		link = b.owner.link
	}
	w.mu.Unlock()

	if current {
		if b.routerRegistered {
			_ = w.engine.UnregisterIPv6Session(ctx, id, b.response.N3TEID)
		}

		w.forget(b)
	}
	b.mu.Unlock()

	if !current {
		return
	}

	if link == nil {
		logger.UpfLog.Warn("Could not report worker cleanup", logger.SEID(id), zap.Error(upflink.ErrDisconnected))
		return
	}

	if err := link.Cleaned(ctx, b.external); err != nil {
		logger.UpfLog.Warn("Could not report worker cleanup", logger.SEID(id), zap.Error(err))
	}
}

func (w *sharedWorker) flowOwner(f *models.FlowReportRequest) *workerOwner {
	addr := f.SourceIP
	if f.Direction == models.DirectionDownlink {
		addr = f.DestinationIP
	}

	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return nil
	}

	var owner *workerOwner

	for _, b := range w.flows[f.IMSI] {
		if f.StartTime < b.started.UnixMilli() || (!b.ended.IsZero() && f.EndTime > b.ended.UnixMilli()) {
			continue
		}

		if slices.ContainsFunc(b.prefixes, func(p netip.Prefix) bool { return p.Contains(ip.Unmap()) }) {
			if owner != nil && owner != b.owner {
				return nil
			}

			owner = b.owner
		}
	}

	return owner
}

func (w *sharedWorker) SendFlowReports(ctx context.Context, flows []*models.FlowReportRequest) error {
	groups := map[upflink.ControllerLink][]*models.FlowReportRequest{}

	var unavailable int

	w.mu.Lock()
	for _, f := range flows {
		if f == nil {
			continue
		}

		o := w.flowOwner(f)
		if o == nil || o.link == nil || !w.trust.Allows(o.id.Pin) {
			unavailable++
			continue
		}

		groups[o.link] = append(groups[o.link], f)
	}
	w.mu.Unlock()

	var errs []error
	if unavailable > 0 {
		errs = append(errs, fmt.Errorf("no owning controller for %d flow reports", unavailable))
	}

	results := make(chan error, len(groups))
	for link, batch := range groups {
		go func() { results <- link.Flows(ctx, batch) }()
	}

	for range groups {
		errs = append(errs, <-results)
	}

	return errors.Join(errs...)
}
