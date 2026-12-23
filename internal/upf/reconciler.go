// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upf

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"sync"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

const (
	// upfReconcileBackstop is the periodic invariant-checking sweep
	// when no change events have fired. Primary trigger is the
	// changefeed; this exists only to recover from missed signals.
	upfReconcileBackstop    = 5 * time.Minute
	directionUplinkString   = "uplink"
	directionDownlinkString = "downlink"
)

var tracer = otel.Tracer("ella-core/upf/settings")

// SettingsStore is the narrow view the reconciler needs over the DB.
// *db.Database satisfies it; a fake satisfies it in tests.
type SettingsStore interface {
	ListSliceDataNetworkForwarding(ctx context.Context) ([]db.SliceDataNetworkForwarding, error)
	IsFlowAccountingEnabled(ctx context.Context) (bool, error)
	GetN3Settings(ctx context.Context) (*db.N3Settings, error)
	ListPoliciesPage(ctx context.Context, page int, perPage int) ([]db.Policy, int, error)
	ListRulesForPolicy(ctx context.Context, policyID string) ([]*db.NetworkRule, error)
}

// DatapathSettings is the set of load-time datapath toggles applied together.
type DatapathSettings struct {
	NAT            bool
	FlowAccounting bool
}

// Updater is the narrow view the reconciler needs over the UPF runtime.
// *UPF satisfies it.
type Updater interface {
	ApplyDatapathSettings(settings DatapathSettings) error
	HasNetworkInstance(name string) bool
	UpdateAdvertisedN3Addresses(v4, v6 netip.Addr)
	UpdateFilters(ctx context.Context, policyID string, direction models.Direction, rules []models.FilterRule) error
}

// SettingsReconciler drives this node's UPF runtime from replicated DB
// settings: NAT toggle, flow accounting toggle, advertised N3 address,
// and per-policy SDF filters. Each tick reads the desired state from
// the DB and applies it to the local UPF only when it differs from the
// last-applied snapshot — the underlying Reload* and UpdateFilters
// calls re-attach XDP / re-write eBPF maps, so calling them
// unconditionally on every tick would disrupt the data plane.
type SettingsReconciler struct {
	updater    Updater
	store      SettingsStore
	changefeed *db.Changefeed
	fallbackN3 advertisedN3Addresses
	backstop   time.Duration

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}

	stateMu            sync.Mutex
	appliedSettings    *DatapathSettings
	missingInstances   map[string]bool
	appliedN3Addresses advertisedN3Addresses
	appliedFilters     map[string]filterSnapshot
}

type advertisedN3Addresses struct {
	v4 netip.Addr
	v6 netip.Addr
}

func (a advertisedN3Addresses) valid() bool {
	return a.v4.IsValid() || a.v6.IsValid()
}

type filterSnapshot struct {
	uplink   []models.FilterRule
	downlink []models.FilterRule
}

func NewSettingsReconciler(updater Updater, store SettingsStore, changefeed *db.Changefeed, fallbackN3IPv4, fallbackN3IPv6 netip.Addr) *SettingsReconciler {
	return &SettingsReconciler{
		updater:        updater,
		store:          store,
		changefeed:     changefeed,
		fallbackN3:     advertisedN3Addresses{v4: fallbackN3IPv4, v6: fallbackN3IPv6},
		backstop:       upfReconcileBackstop,
		appliedFilters: make(map[string]filterSnapshot),
	}
}

// Start launches the reconciler goroutines. Subsequent calls without a
// paired Stop are no-ops.
func (r *SettingsReconciler) Start() {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.cancel != nil {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.done = make(chan struct{})

	done := r.done

	settingsDone := make(chan struct{})
	filtersDone := make(chan struct{})

	settingsTracker := r.track(db.TopicDataNetworks, db.TopicFlowAccountingSettings, db.TopicN3Settings)
	filtersTracker := r.track(db.TopicPolicies, db.TopicNetworkRules, db.TopicDataNetworks, db.TopicIMSSettings)

	go r.loop(ctx, settingsDone, "upf settings reconcile failed", r.reconcileSettings, settingsTracker)

	go r.loop(ctx, filtersDone, "upf policy filter reconcile failed", r.reconcileFilters, filtersTracker)

	go func() {
		defer close(done)

		<-settingsDone
		<-filtersDone
	}()
}

// Stop signals the reconcilers to exit and blocks until both goroutines
// have drained.
func (r *SettingsReconciler) Stop() {
	r.mu.Lock()
	cancel := r.cancel
	done := r.done
	r.cancel = nil
	r.done = nil
	r.mu.Unlock()

	if cancel == nil {
		return
	}

	cancel()
	<-done
}

func (r *SettingsReconciler) track(topics ...db.Topic) *db.Tracker {
	if r.changefeed == nil {
		return nil
	}

	return r.changefeed.Track(topics...)
}

func (r *SettingsReconciler) loop(ctx context.Context, done chan struct{}, failMsg string, reconcile func(context.Context) error, tracker *db.Tracker) {
	defer close(done)

	var wakeup <-chan struct{}

	if tracker != nil {
		defer tracker.Stop()

		wakeup = tracker.C()
	}

	pass := func() {
		var target uint64

		if tracker != nil {
			target = tracker.Begin()
		}

		if err := reconcile(ctx); err != nil {
			logger.UpfLog.Warn(failMsg, zap.Error(err))
			return
		}

		if tracker != nil {
			tracker.Done(target)
		}
	}

	pass()

	backstop := time.NewTicker(r.backstop)
	defer backstop.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-wakeup:
		case <-backstop.C:
		}

		pass()
	}
}

// Reconcile performs one full reconcile pass. Exposed for tests and for
// callers that want to force convergence after a known change.
func (r *SettingsReconciler) Reconcile(ctx context.Context) error {
	if err := r.reconcileSettings(ctx); err != nil {
		return err
	}

	if err := r.reconcileFilters(ctx); err != nil {
		return fmt.Errorf("policy filters: %w", err)
	}

	return nil
}

func (r *SettingsReconciler) reconcileSettings(ctx context.Context) (err error) {
	ctx, span := tracer.Start(ctx, "upf/reconcile_settings",
		trace.WithSpanKind(trace.SpanKindInternal),
	)

	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "upf settings reconcile failed")
		}

		span.End()
	}()

	if err := r.reconcileDatapathSettings(ctx); err != nil {
		return err
	}

	if err := r.reconcileN3Address(ctx); err != nil {
		return fmt.Errorf("n3 address: %w", err)
	}

	return nil
}

func (r *SettingsReconciler) reconcileDatapathSettings(ctx context.Context) error {
	desired, err := r.desiredDatapathSettings(ctx)
	if err != nil {
		return err
	}

	r.stateMu.Lock()
	current := r.appliedSettings
	r.stateMu.Unlock()

	if current != nil && *current == desired {
		return nil
	}

	if err := r.updater.ApplyDatapathSettings(desired); err != nil {
		return fmt.Errorf("apply datapath settings: %w", err)
	}

	r.stateMu.Lock()
	applied := desired
	r.appliedSettings = &applied
	r.stateMu.Unlock()

	logger.UpfLog.Info("applied datapath settings",
		zap.Bool("nat", desired.NAT),
		zap.Bool("flow_accounting", desired.FlowAccounting),
	)

	return nil
}

func (r *SettingsReconciler) desiredDatapathSettings(ctx context.Context) (DatapathSettings, error) {
	var desired DatapathSettings

	forwarding, err := r.store.ListSliceDataNetworkForwarding(ctx)
	if err != nil {
		return desired, fmt.Errorf("nat: %w", err)
	}

	flowAccounting, err := r.store.IsFlowAccountingEnabled(ctx)
	if err != nil {
		return desired, fmt.Errorf("flow accounting: %w", err)
	}

	missing := make(map[string]bool)

	for _, f := range forwarding {
		desired.NAT = desired.NAT || f.NAT

		if f.NetworkInstance != "" && !r.updater.HasNetworkInstance(f.NetworkInstance) {
			missing[f.NetworkInstance] = true
		}
	}

	r.warnMissingInstances(missing)

	desired.FlowAccounting = flowAccounting

	return desired, nil
}

func (r *SettingsReconciler) reconcileN3Address(ctx context.Context) error {
	settings, err := r.store.GetN3Settings(ctx)
	if err != nil {
		// Initialize() seeds this row; absence is a transient race during boot.
		if errors.Is(err, db.ErrNotFound) {
			return nil
		}

		return err
	}

	desired := r.fallbackN3

	if settings.ExternalAddress != "" {
		v4, v6, err := models.ParseN3ExternalAddress(settings.ExternalAddress)
		if err != nil {
			return err
		}

		desired = advertisedN3Addresses{v4: v4, v6: v6}
	}

	if !desired.valid() {
		return nil
	}

	r.stateMu.Lock()
	current := r.appliedN3Addresses
	r.stateMu.Unlock()

	if current == desired {
		return nil
	}

	r.updater.UpdateAdvertisedN3Addresses(desired.v4, desired.v6)

	r.stateMu.Lock()
	r.appliedN3Addresses = desired
	r.stateMu.Unlock()

	logger.UpfLog.Info("applied advertised N3 addresses",
		zap.Stringer("ipv4", desired.v4), zap.Stringer("ipv6", desired.v6))

	return nil
}

func (r *SettingsReconciler) reconcileFilters(ctx context.Context) (err error) {
	ctx, span := tracer.Start(ctx, "upf/reconcile_filters",
		trace.WithSpanKind(trace.SpanKindInternal),
	)

	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "upf policy filter reconcile failed")
		}

		span.End()
	}()

	policies, _, err := r.store.ListPoliciesPage(ctx, 1, 1000)
	if err != nil {
		return fmt.Errorf("list policies: %w", err)
	}

	desired := make(map[string]filterSnapshot, len(policies))

	for _, p := range policies {
		rules, err := r.store.ListRulesForPolicy(ctx, p.ID)
		if err != nil {
			return fmt.Errorf("list rules for policy %s: %w", p.ID, err)
		}

		desired[p.ID] = filterSnapshot{
			uplink:   networkRulesToFilterRules(rules, directionUplinkString),
			downlink: networkRulesToFilterRules(rules, directionDownlinkString),
		}
	}

	if err := r.emergencyFilters(ctx, desired); err != nil {
		return fmt.Errorf("emergency isolation filters: %w", err)
	}

	r.stateMu.Lock()
	applied := r.appliedFilters
	r.stateMu.Unlock()

	// Record only what actually reached the data plane, so a failed direction
	// still differs from desired on the next pass and is retried.
	nextApplied := make(map[string]filterSnapshot, len(desired))

	var errs []error

	for policyID, desiredSnap := range desired {
		appliedSnap, hadApplied := applied[policyID]
		result := appliedSnap

		if !hadApplied || !reflect.DeepEqual(appliedSnap.uplink, desiredSnap.uplink) {
			if err := r.updater.UpdateFilters(ctx, policyID, models.DirectionUplink, desiredSnap.uplink); err != nil {
				errs = append(errs, fmt.Errorf("update uplink filters for policy %s: %w", policyID, err))
			} else {
				result.uplink = desiredSnap.uplink
			}
		}

		if !hadApplied || !reflect.DeepEqual(appliedSnap.downlink, desiredSnap.downlink) {
			if err := r.updater.UpdateFilters(ctx, policyID, models.DirectionDownlink, desiredSnap.downlink); err != nil {
				errs = append(errs, fmt.Errorf("update downlink filters for policy %s: %w", policyID, err))
			} else {
				result.downlink = desiredSnap.downlink
			}
		}

		nextApplied[policyID] = result
	}

	for policyID, appliedSnap := range applied {
		if _, ok := desired[policyID]; ok {
			continue
		}

		// Policy deleted: clear its filters so the eBPF slot is freed.
		cleared := true

		if err := r.updater.UpdateFilters(ctx, policyID, models.DirectionUplink, nil); err != nil {
			errs = append(errs, fmt.Errorf("clear uplink filters for deleted policy %s: %w", policyID, err))
			cleared = false
		}

		if err := r.updater.UpdateFilters(ctx, policyID, models.DirectionDownlink, nil); err != nil {
			errs = append(errs, fmt.Errorf("clear downlink filters for deleted policy %s: %w", policyID, err))
			cleared = false
		}

		if !cleared {
			nextApplied[policyID] = appliedSnap
		}
	}

	r.stateMu.Lock()
	r.appliedFilters = nextApplied
	r.stateMu.Unlock()

	return errors.Join(errs...)
}

func networkRulesToFilterRules(rules []*db.NetworkRule, direction string) []models.FilterRule {
	out := make([]models.FilterRule, 0, len(rules))

	for _, rule := range rules {
		if rule.Direction != direction {
			continue
		}

		fr := models.FilterRule{
			Protocol: rule.Protocol,
			PortLow:  rule.PortLow,
			PortHigh: rule.PortHigh,
			Action:   models.ActionFromString(rule.Action),
		}

		if rule.RemotePrefix != nil {
			fr.RemotePrefix = *rule.RemotePrefix
		}

		out = append(out, fr)
	}

	return out
}

func (r *SettingsReconciler) warnMissingInstances(missing map[string]bool) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()

	for name := range missing {
		if !r.missingInstances[name] {
			logger.UpfLog.Warn("a data network uses a network instance this node does not define in interfaces.network-instances; its sessions are rejected on this node",
				zap.String("network_instance", name))
		}
	}

	r.missingInstances = missing
}
