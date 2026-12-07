// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/ellanetworks/core/internal/api/server"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/upf"
	"github.com/ellanetworks/core/internal/upf/engine"
	"github.com/ellanetworks/core/internal/upflink"
	"go.uber.org/zap"
)

type memberLink interface {
	Establish(ctx context.Context, r *models.EstablishRequest) (*models.EstablishResponse, error)
	Modify(ctx context.Context, r *models.ModifyRequest) (*models.ModifyResponse, error)
	Delete(ctx context.Context, seid uint64) ([]models.UsageReport, error)
	QueryUsage(ctx context.Context, seid uint64, trigger models.UsageReportTrigger) ([]models.UsageReport, error)
	SuppressDownlinkNotification(ctx context.Context, seid uint64) error
	ClearDownlinkNotification(ctx context.Context, seid uint64) error
	RegisterIPv6(ctx context.Context, r *models.IPv6SessionRegistration) error
	UnregisterIPv6(ctx context.Context, seid uint64, teid uint32) error
}

type poolMember struct {
	status          upflink.Status
	link            memberLink
	address         string
	ready           bool
	lastSeen        time.Time
	sessions        uint32
	disconnected    time.Time
	fingerprint     string
	draining        bool
	ownerGeneration uint64
	flowAccounting  *bool
}

type sessionPlacement struct {
	member   *poolMember
	prefixes []netip.Prefix
	cleanup  bool
}

const localUPFName = "local"

type poolReports interface {
	engine.SMFReportHandler
	UserPlaneSessionLost(ctx context.Context, seid uint64)
}

type upfPool struct {
	mu      sync.Mutex
	members map[string]*poolMember
	bySEID  map[uint64]sessionPlacement
	store   *db.Database
	reports poolReports
	grace   time.Duration
	pin     string
	allowed []string
	core    *upflink.CoreIdentity
	epoch   string
}

func newUPFPool(store *db.Database, reports poolReports) *upfPool {
	return &upfPool{members: map[string]*poolMember{}, bySEID: map[uint64]sessionPlacement{}, store: store, reports: reports}
}

func (p *upfPool) inviter(pin string, allowed []string) server.InviteUPFFunc {
	return func(ctx context.Context, name string) (server.UPFInvitation, error) {
		if len(allowed) > 0 && !slices.Contains(allowed, name) {
			return server.UPFInvitation{}, server.InvalidUPFAdmission("UPF name is not in this core's allowed-upfs")
		}

		set, err := p.controllerSet(ctx, pin)
		if err != nil {
			return server.UPFInvitation{}, err
		}

		token, err := upflink.NewToken(name, pin, set)
		if err != nil {
			return server.UPFInvitation{}, err
		}

		expires := time.Now().UTC().Add(15 * time.Minute).Truncate(time.Second)
		if err := p.store.CreateUPFInvitation(ctx, name, upflink.TokenDigest(token), expires); err != nil {
			return server.UPFInvitation{}, err
		}

		return server.UPFInvitation{Token: token, ExpiresAt: expires}, nil
	}
}

func (p *upfPool) Register(ctx context.Context, r upflink.Registration) (upflink.ControllerSet, error) {
	if len(p.allowed) > 0 && !slices.Contains(p.allowed, r.Name) {
		return upflink.ControllerSet{}, upflink.ErrNotAllowed
	}

	if err := p.enroll(ctx, r); err != nil {
		return upflink.ControllerSet{}, err
	}

	return p.controllerSet(ctx, p.pin)
}

func (p *upfPool) enroll(ctx context.Context, r upflink.Registration) error {
	if len(r.InvitationDigest) > 0 {
		err := p.store.RedeemUPFInvitation(ctx, r.Name, r.Fingerprint, r.Address, r.InvitationDigest)
		if !errors.Is(err, db.ErrUPFInvitationInvalid) {
			return err
		}

		enrolled, enrolledErr := p.store.UPFKeyEnrolled(ctx, r.Name, r.Fingerprint)
		if enrolledErr != nil {
			return enrolledErr
		}

		if !enrolled {
			return upflink.ErrInvalidInvitation
		}
	}

	err := p.store.SetUPFAddress(ctx, r.Name, r.Fingerprint, r.Address)
	if errors.Is(err, db.ErrNotFound) {
		return upflink.ErrEnrollmentRequired
	}

	return err
}

func (p *upfPool) enrolledWorkers(ctx context.Context) ([]upflink.WorkerAddress, error) {
	enrolled, err := p.store.EnrolledUPFs(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]upflink.WorkerAddress, 0, len(enrolled))

	for _, u := range enrolled {
		if u.Address == "" || (len(p.allowed) > 0 && !slices.Contains(p.allowed, u.Name)) {
			continue
		}

		out = append(out, upflink.WorkerAddress{Name: u.Name, Pin: u.Fingerprint, Address: u.Address})
	}

	return out, nil
}

func (p *upfPool) watchWorkers(ctx context.Context, sup *upflink.Supervisor, resync time.Duration) {
	defer sup.Close()

	wakeup, stop := p.store.Changefeed().Wakeup(db.TopicUPFs)
	defer stop()

	ticker := time.NewTicker(resync)
	defer ticker.Stop()

	for {
		workers, err := p.enrolledWorkers(ctx)
		if err != nil {
			if ctx.Err() == nil {
				logger.SmfLog.Warn("Could not list enrolled UPFs", zap.Error(err))
			}
		} else {
			sup.Set(workers)
		}

		select {
		case <-ctx.Done():
			return
		case <-wakeup:
		case <-ticker.C:
		}
	}
}

func (p *upfPool) controllerSet(ctx context.Context, pin string) (upflink.ControllerSet, error) {
	if !p.store.ClusterEnabled() {
		return upflink.ControllerSet{Pins: []string{pin}}, nil
	}

	version, pins, err := p.store.UPFControllerPins(ctx)
	if err != nil {
		return upflink.ControllerSet{}, err
	}

	if !slices.Contains(pins, pin) {
		return upflink.ControllerSet{}, errors.New("this core's UPF listener key is not registered in the cluster yet")
	}

	return upflink.ControllerSet{Version: version, Pins: pins}, nil
}

func (p *upfPool) connect(ctx context.Context, w upflink.WorkerAddress) error {
	c, err := upflink.Dial(w.Address, p.core.DialTLS(w.Pin), p.epoch)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()

	reports := &memberReports{p: p, attached: make(chan struct{})}

	association, st, err := c.Associate(ctx, p.grace, reports)
	if err != nil {
		close(reports.attached)
		return err
	}
	defer association.Close()

	m, err := p.attach(w, st, c)
	reports.m = m

	close(reports.attached)

	if err != nil {
		return err
	}

	defer p.detach(m)

	logger.SmfLog.Info("Remote UPF connected", zap.String("upf", w.Name), zap.String("address", w.Address))
	p.synchronize(ctx, m, c, association)

	if ctx.Err() != nil {
		return ctx.Err()
	}

	return association.Err()
}

func (p *upfPool) attach(w upflink.WorkerAddress, s upflink.Status, link memberLink) (*poolMember, error) {
	if s.Name != w.Name || s.Name == localUPFName || s.Boot == "" || s.Capacity == 0 {
		return nil, fmt.Errorf("UPF at %s reported identity %q with capacity %d, want %q", w.Address, s.Name, s.Capacity, w.Name)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	m := p.members[s.Name]
	if m != nil && m.link != nil {
		return nil, errors.New("UPF already connected")
	}

	switch {
	case m == nil:
		m = &poolMember{}
	case m.fingerprint != "" && m.fingerprint != w.Pin:
		p.releaseLocked(m)

		m = &poolMember{}
	case m.status.Boot != s.Boot:
		p.releaseLocked(m)

		m = &poolMember{draining: m.draining}
	}

	m.fingerprint = w.Pin
	m.address = w.Address
	m.status = s
	m.link = link
	p.members[s.Name] = m

	p.routesChanged()

	return m, nil
}

func (p *upfPool) detach(m *poolMember) {
	p.mu.Lock()
	defer p.mu.Unlock()

	m.ready = false
	m.link = nil

	if m.disconnected.IsZero() {
		m.disconnected = time.Now()
	}

	time.AfterFunc(p.grace, func() { p.expire(m) })
	logger.SmfLog.Info("Remote UPF disconnected", zap.String("upf", m.status.Name))
}

type memberReports struct {
	p        *upfPool
	m        *poolMember
	attached chan struct{}
}

func (r *memberReports) member(ctx context.Context) (*poolMember, error) {
	select {
	case <-r.attached:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	if r.m == nil {
		return nil, upflink.ErrDisconnected
	}

	return r.m, nil
}

func (r *memberReports) owned(ctx context.Context, seid uint64) error {
	m, err := r.member(ctx)
	if err != nil {
		return err
	}

	r.p.mu.Lock()
	defer r.p.mu.Unlock()

	if r.p.bySEID[seid].member != m {
		return models.ErrSessionNotFound
	}

	return nil
}

func (r *memberReports) Downlink(ctx context.Context, d *models.DownlinkDataReport) error {
	if err := r.owned(ctx, d.SEID); err != nil {
		return err
	}

	return r.p.reports.HandleDownlinkDataReport(ctx, d)
}

func (r *memberReports) ErrorIndication(ctx context.Context, d *models.ErrorIndicationReport) error {
	if err := r.owned(ctx, d.SEID); err != nil {
		return err
	}

	return r.p.reports.HandleErrorIndicationReport(ctx, d)
}

func (r *memberReports) Flows(ctx context.Context, flows []*models.FlowReportRequest) error {
	if _, err := r.member(ctx); err != nil {
		return err
	}

	return r.p.reports.SendFlowReports(ctx, flows)
}

func (r *memberReports) Cleaned(ctx context.Context, seid uint64) error {
	if err := r.owned(ctx, seid); err != nil {
		return err
	}

	r.p.reports.UserPlaneSessionCleaned(ctx, seid)
	r.p.forget(seid)

	return nil
}

func (r *memberReports) Availability(ctx context.Context, s upflink.Status) error {
	m, err := r.member(ctx)
	if err != nil {
		return err
	}

	r.p.mu.Lock()
	defer r.p.mu.Unlock()

	if !r.p.updateStatus(m, &s) {
		return errors.New("invalid UPF status")
	}

	return nil
}

func (p *upfPool) updateStatus(m *poolMember, s *upflink.Status) bool {
	if s == nil || s.Name != m.status.Name || s.Boot != m.status.Boot || s.Shared != m.status.Shared || s.Capacity == 0 {
		return false
	}

	if s.Shared && s.OwnerGeneration != 0 {
		if m.ownerGeneration != 0 && s.OwnerGeneration != m.ownerGeneration {
			p.releaseLocked(m)
		}

		m.ownerGeneration = s.OwnerGeneration
	}

	if m.status.N6v4 != s.N6v4 || m.status.N6v6 != s.N6v6 {
		p.routesChanged()
	}

	m.status = *s
	m.disconnected = time.Time{}
	m.lastSeen = time.Now()

	return true
}

type remoteSettings struct {
	ctx    context.Context
	p      *upfPool
	m      *poolMember
	client *upflink.Client
}

func (u remoteSettings) ApplyDatapathSettings(s upf.DatapathSettings) error {
	return u.client.ApplySettings(u.ctx, s.NAT, s.FlowAccounting)
}

func (u remoteSettings) UpdateFilters(ctx context.Context, policy string, d models.Direction, r []models.FilterRule) error {
	return u.client.UpdateFilters(ctx, policy, d, r)
}

func (u remoteSettings) HasNetworkInstance(name string) bool {
	u.p.mu.Lock()
	defer u.p.mu.Unlock()

	return slices.Contains(u.m.status.Instances, name)
}

func (remoteSettings) UpdateAdvertisedN3Addresses(netip.Addr, netip.Addr) {}

func (p *upfPool) synchronize(ctx context.Context, m *poolMember, c *upflink.Client, association *upflink.Association) {
	p.mu.Lock()
	name := m.status.Name
	fingerprint := m.fingerprint
	p.mu.Unlock()

	var settingsStore upf.SettingsStore = p.store
	if p.store.ClusterEnabled() {
		settingsStore = workerSettingsStore{p.store, name, fingerprint}
	}

	var reconciler *upf.SettingsReconciler
	defer func() {
		if reconciler != nil {
			reconciler.Stop()
		}
	}()

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	first := true

	var published upflink.ControllerSet

	for ctx.Err() == nil {
		p.retryRemoteTeardown(ctx, m)

		s, err := c.Status(ctx)
		if err == nil {
			var draining, flows bool

			draining, flows, err = p.store.SharedUPFSettings(ctx, name, fingerprint)
			if errors.Is(err, sql.ErrNoRows) {
				logger.SmfLog.Info("Remote UPF is no longer enrolled", zap.String("upf", name))
				return
			}

			if err == nil && p.store.ClusterEnabled() {
				p.mu.Lock()
				m.draining = draining
				m.flowAccounting = &flows
				p.mu.Unlock()
			}
		}

		if err == nil && p.store.ClusterEnabled() {
			var set upflink.ControllerSet

			set, err = p.controllerSet(ctx, p.pin)
			if err == nil && !slices.Equal(set.Pins, published.Pins) {
				err = c.UpdateControllers(ctx, set)
				if err == nil {
					published = set
				}
			}
		}

		if err == nil {
			if !s.SettingsWriter && reconciler != nil {
				reconciler.Stop()
				reconciler = nil
			}

			if s.SettingsWriter && reconciler == nil {
				r := upf.NewSettingsReconciler(remoteSettings{ctx, p, m, c}, settingsStore, p.store.Changefeed(), netip.Addr{}, netip.Addr{})

				err = c.BeginSettings(ctx)
				if err == nil {
					err = r.Reconcile(ctx)
				}

				if err == nil {
					err = c.CommitSettings(ctx)
				}

				if err == nil {
					r.Start()
					reconciler = r
					s.SettingsReady = true
				}
			}
		}

		p.mu.Lock()

		m.ready = err == nil && s.SettingsReady && p.updateStatus(m, &s)
		if m.ready && first {
			first = false

			p.store.Changefeed().Publish(db.TopicSessionReconcile, 0)
		}
		p.mu.Unlock()

		if err != nil && ctx.Err() == nil {
			logger.SmfLog.Warn("Remote UPF synchronization failed", zap.String("upf", name), zap.Error(err))
		}

		select {
		case <-ctx.Done():
			return
		case <-association.Done():
			return
		case <-ticker.C:
		}
	}
}

type workerSettingsStore struct {
	*db.Database
	name        string
	fingerprint string
}

func (s workerSettingsStore) IsFlowAccountingEnabled(ctx context.Context) (bool, error) {
	_, enabled, err := s.SharedUPFSettings(ctx, s.name, s.fingerprint)
	return enabled, err
}

func (m *poolMember) load() uint64 {
	if !m.status.Shared {
		return uint64(m.sessions)
	}

	other := m.status.TotalSessions - min(m.status.TotalSessions, m.status.OwnedSessions)

	return uint64(other) + uint64(max(m.sessions, m.status.OwnedSessions))
}

func (p *upfPool) retryRemoteTeardown(ctx context.Context, m *poolMember) {
	p.mu.Lock()

	var pending []uint64

	for id, s := range p.bySEID {
		if s.cleanup && s.member.status.Name == m.status.Name {
			pending = append(pending, id)
		}
	}
	p.mu.Unlock()

	for _, id := range pending {
		if ctx.Err() != nil {
			return
		}

		link, err := p.target(id)
		if err == nil {
			_, err = link.Delete(ctx, id)
		}

		if err == nil || errors.Is(err, models.ErrSessionNotFound) {
			p.forget(id)
			p.reports.UserPlaneSessionCleaned(ctx, id)
		}
	}
}

func (p *upfPool) reserve(r *models.EstablishRequest) (memberLink, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if placement, exists := p.bySEID[r.SEID]; exists {
		m := placement.member
		if m.status.Shared && p.members[m.status.Name] == m && !placement.cleanup {
			if !m.ready || m.link == nil {
				return nil, upflink.ErrDisconnected
			}

			return m.link, nil
		}

		return nil, errors.New("SEID already assigned")
	}

	name := r.NetworkInstance
	if name == "" {
		name = models.DefaultNetworkInstanceName
	}

	var best *poolMember

	found := false

	for _, m := range p.members {
		if !m.ready || m.draining || !slices.Contains(m.status.Instances, name) {
			continue
		}

		found = true

		if m.load() >= uint64(m.status.Capacity) {
			continue
		}

		if best == nil || m.load()*uint64(best.status.Capacity) < best.load()*uint64(m.status.Capacity) {
			best = m
		}
	}

	if best == nil {
		if found {
			return nil, models.ErrDatapathCapacity
		}

		return nil, models.ErrNetworkInstanceUnavailable
	}

	best.sessions++
	p.bySEID[r.SEID] = sessionPlacement{member: best}

	return best.link, nil
}

func (p *upfPool) expire(m *poolMember) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.members[m.status.Name] == m && m.link == nil && !m.disconnected.IsZero() && time.Since(m.disconnected) >= p.grace {
		p.releaseLocked(m)
	}

	p.routesChanged()
}

func (p *upfPool) releaseLocked(m *poolMember) {
	var lost, cleaned []uint64

	for seid, s := range p.bySEID {
		if s.member != m {
			continue
		}

		delete(p.bySEID, seid)

		if s.cleanup {
			cleaned = append(cleaned, seid)
		} else {
			lost = append(lost, seid)
		}
	}

	m.sessions = 0

	if len(lost)+len(cleaned) == 0 {
		return
	}

	p.routesChanged()

	if p.reports == nil {
		return
	}

	go func() {
		ctx := context.Background()

		for _, seid := range cleaned {
			p.reports.UserPlaneSessionCleaned(ctx, seid)
		}

		for _, seid := range lost {
			p.reports.UserPlaneSessionLost(ctx, seid)
		}
	}()
}

type localReports struct {
	engine.SMFReportHandler
	pool *upfPool
}

func (r localReports) UserPlaneSessionCleaned(ctx context.Context, seid uint64) {
	r.SMFReportHandler.UserPlaneSessionCleaned(ctx, seid)

	p := r.pool
	p.mu.Lock()
	defer p.mu.Unlock()

	if s, ok := p.bySEID[seid]; ok && s.member == p.members[localUPFName] {
		s.member.sessions--

		delete(p.bySEID, seid)
		p.routesChanged()
	}
}

func (p *upfPool) forget(seid uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if s, ok := p.bySEID[seid]; ok {
		s.member.sessions--

		delete(p.bySEID, seid)
		p.routesChanged()
	}
}

func (p *upfPool) target(seid uint64) (memberLink, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	s, ok := p.bySEID[seid]
	if !ok || p.members[s.member.status.Name] != s.member {
		return nil, models.ErrSessionNotFound
	}

	if s.member.link == nil {
		return nil, upflink.ErrDisconnected
	}

	return s.member.link, nil
}

func (p *upfPool) EstablishSession(ctx context.Context, r *models.EstablishRequest) (*models.EstablishResponse, error) {
	link, err := p.reserve(r)
	if err != nil {
		return nil, err
	}

	res, err := link.Establish(ctx, r)
	if err != nil {
		return nil, err
	}

	if res == nil {
		return nil, errors.New("UPF returned no tunnel endpoint")
	}

	p.mu.Lock()

	s, ok := p.bySEID[r.SEID]
	if !ok {
		p.mu.Unlock()
		return nil, models.ErrSessionNotFound
	}

	s.prefixes = nil

	for _, pdr := range r.PDRs {
		addr := pdr.PDI.UEIPAddress.Unmap()
		if addr.IsValid() {
			bits := 32
			if addr.Is6() {
				bits = 64
			}

			s.prefixes = append(s.prefixes, netip.PrefixFrom(addr, bits).Masked())
		}
	}

	p.bySEID[r.SEID] = s
	p.mu.Unlock()
	p.routesChanged()

	return res, nil
}

func (p *upfPool) routesChanged() {
	if p.store != nil {
		p.store.Changefeed().Publish(db.TopicIPLeases, 0)
	}
}

func (p *upfPool) nextHops() map[netip.Addr]netip.Addr {
	p.mu.Lock()
	defer p.mu.Unlock()

	out := make(map[netip.Addr]netip.Addr, len(p.bySEID))
	for _, s := range p.bySEID {
		m := s.member
		if p.members[m.status.Name] != m || (!m.disconnected.IsZero() && time.Since(m.disconnected) >= p.grace) {
			continue
		}

		for _, prefix := range s.prefixes {
			addr := m.status.N6v4
			if prefix.Addr().Is6() {
				addr = m.status.N6v6
			}

			hop, err := netip.ParseAddr(addr)
			if err == nil {
				out[prefix.Addr()] = hop
			}
		}
	}

	return out
}

func (s *poolMember) view() server.UPFStatus {
	state := "synchronizing"

	switch {
	case s.ready && s.draining:
		state = "draining"
	case s.ready:
		state = "ready"
	case !s.disconnected.IsZero():
		state = "disconnected"
	case s.link == nil:
		state = "awaiting connection"
	}

	n6 := []string{}

	for _, a := range []string{s.status.N6v4, s.status.N6v6} {
		if a != "" {
			n6 = append(n6, a)
		}
	}

	count := s.sessions
	if s.status.Shared {
		count = s.status.TotalSessions
	}

	return server.UPFStatus{Name: s.status.Name, State: state, Capacity: s.status.Capacity, Sessions: count, Instances: append([]string{}, s.status.Instances...), N3: append([]string{}, s.status.N3...), N6: n6, LastSeen: s.lastSeen, Fingerprint: s.fingerprint, Address: s.address, Draining: s.draining, FlowAccounting: s.flowAccounting, Shared: s.status.Shared}
}

func (p *upfPool) admission(ctx context.Context, name, action string) error {
	p.mu.Lock()

	m := p.members[name]
	if p.store != nil && p.store.ClusterEnabled() && (m == nil || m.status.Shared) {
		switch action {
		case "drain", "resume", "enable-flows", "disable-flows":
			p.mu.Unlock()

			if err := p.store.SetSharedUPF(ctx, name, action); err != nil {
				if errors.Is(err, db.ErrNotFound) {
					return server.InvalidUPFAdmission("unknown shared UPF")
				}

				return err
			}

			p.mu.Lock()
			defer p.mu.Unlock()

			if m != nil && m == p.members[name] {
				switch action {
				case "drain", "resume":
					m.draining = action == "drain"
				default:
					enabled := action == "enable-flows"
					m.flowAccounting = &enabled
				}
			}

			return nil
		}
	}

	defer p.mu.Unlock()

	if m == nil {
		return server.InvalidUPFAdmission("unknown UPF")
	}

	switch action {
	case "drain", "resume":
		m.draining = action == "drain"
	default:
		return server.InvalidUPFAdmission("action must be drain or resume")
	}

	return nil
}

func (p *upfPool) list() []server.UPFStatus {
	p.mu.Lock()
	defer p.mu.Unlock()

	out := make([]server.UPFStatus, 0, len(p.members))
	for _, m := range p.members {
		out = append(out, m.view())
	}

	slices.SortFunc(out, func(a, b server.UPFStatus) int { return cmp.Compare(a.Name, b.Name) })

	return out
}

func (p *upfPool) ModifySession(ctx context.Context, r *models.ModifyRequest) (*models.ModifyResponse, error) {
	link, err := p.target(r.SEID)
	if err != nil {
		return nil, err
	}

	res, err := link.Modify(ctx, r)
	if errors.Is(err, upflink.ErrOutcomeUnknown) {
		err = errors.Join(models.ErrSessionUnrecoverable, err)
	}

	return res, err
}

func (p *upfPool) DeleteSession(ctx context.Context, seid uint64) ([]models.UsageReport, error) {
	link, err := p.target(seid)

	var usage []models.UsageReport
	if err == nil {
		usage, err = link.Delete(ctx, seid)
	}

	if err == nil || errors.Is(err, models.ErrSessionNotFound) {
		p.forget(seid)
	} else {
		p.mu.Lock()
		if s, ok := p.bySEID[seid]; ok {
			s.cleanup = true
			s.prefixes = nil
			p.bySEID[seid] = s
			p.routesChanged()
		}
		p.mu.Unlock()
	}

	return usage, err
}

func (p *upfPool) QueryUsage(ctx context.Context, seid uint64, t models.UsageReportTrigger) ([]models.UsageReport, error) {
	link, err := p.target(seid)
	if err != nil {
		return nil, err
	}

	return link.QueryUsage(ctx, seid, t)
}

func (p *upfPool) SuppressDownlinkDataNotification(ctx context.Context, seid uint64) {
	if link, err := p.target(seid); err == nil {
		_ = link.SuppressDownlinkNotification(ctx, seid)
	}
}

func (p *upfPool) ClearDownlinkDataNotification(ctx context.Context, seid uint64) {
	if link, err := p.target(seid); err == nil {
		_ = link.ClearDownlinkNotification(ctx, seid)
	}
}

func (p *upfPool) RegisterIPv6Session(ctx context.Context, r *models.IPv6SessionRegistration) error {
	link, err := p.target(r.SEID)
	if err != nil {
		return err
	}

	return link.RegisterIPv6(ctx, r)
}

func (p *upfPool) UnregisterIPv6Session(ctx context.Context, seid uint64, teid uint32) error {
	link, err := p.target(seid)
	if err != nil {
		return err
	}

	return link.UnregisterIPv6(ctx, seid, teid)
}

type localLink struct{ a *smfUPFAdapter }

func (l localLink) Establish(ctx context.Context, r *models.EstablishRequest) (*models.EstablishResponse, error) {
	return l.a.EstablishSession(ctx, r)
}

func (l localLink) Modify(ctx context.Context, r *models.ModifyRequest) (*models.ModifyResponse, error) {
	return l.a.ModifySession(ctx, r)
}

func (l localLink) Delete(ctx context.Context, seid uint64) ([]models.UsageReport, error) {
	return l.a.DeleteSession(ctx, seid)
}

func (l localLink) QueryUsage(ctx context.Context, seid uint64, t models.UsageReportTrigger) ([]models.UsageReport, error) {
	return l.a.QueryUsage(ctx, seid, t)
}

func (l localLink) SuppressDownlinkNotification(ctx context.Context, seid uint64) error {
	l.a.SuppressDownlinkDataNotification(ctx, seid)
	return nil
}

func (l localLink) ClearDownlinkNotification(ctx context.Context, seid uint64) error {
	l.a.ClearDownlinkDataNotification(ctx, seid)
	return nil
}

func (l localLink) RegisterIPv6(ctx context.Context, r *models.IPv6SessionRegistration) error {
	return l.a.RegisterIPv6Session(ctx, r)
}

func (l localLink) UnregisterIPv6(ctx context.Context, seid uint64, teid uint32) error {
	return l.a.UnregisterIPv6Session(ctx, seid, teid)
}
