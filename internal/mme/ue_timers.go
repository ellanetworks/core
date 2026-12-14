// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"go.opentelemetry.io/otel/trace"
)

// StartMobileReachable arms the mobile reachable timer when the UE moves to
// ECM-IDLE (TS 24.301): the MME supervises the UE's periodic tracking
// area updating, and on expiry escalates to the implicit detach timer. A fresh
// idle period restarts the timer, so any prior timer (and its in-flight
// callback) is cancelled first.
func (m *MME) StartMobileReachable(ue *UeContext) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.stopIdleTimersLocked(ue)

	if ue.Connected() {
		return
	}

	gen := ue.idleGen

	ue.mobileReachableTimer.ArmOnce(m.mobileReachableTimeFor(ue), func() {
		m.onMobileReachableExpiry(ue, gen)
	})

	m.startActiveTimerLocked(ue, gen)
}

// stopIdleTimersLocked cancels both idle timers and bumps idleGen so a callback
// that has already fired becomes a no-op. The caller holds m.mu.
func (m *MME) stopIdleTimersLocked(ue *UeContext) {
	ue.idleGen++
	ue.mobileReachableTimer.Stop()
	ue.implicitDetachTimer.Stop()
	ue.activeTimer.Stop()
	ue.asleep.Store(false)
}

// onMobileReachableExpiry escalates to the implicit detach timer (TS 24.301).
// The MME has no recurring paging loop to stop on first expiry, so it
// arms the implicit detach timer directly.
func (m *MME) onMobileReachableExpiry(ue *UeContext, gen uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ue.idleGen != gen || ue.Connected() {
		return
	}

	logger.MmeLog.Debug("mobile reachable timer expired", logger.SUPI(ue.Supi().String()))

	ue.implicitDetachTimer.ArmOnce(m.implicitDetachTime, func() {
		m.onImplicitDetachExpiry(ue, gen)
	})
}

// onImplicitDetachExpiry implicitly detaches an unreachable UE (TS 24.301): the EPS
// bearers are released locally (the UE is in ECM-IDLE, so no NAS/S1AP signalling), but
// the EMM context is retained as a Deregistered husk with its native EPS security
// context and its IMSI/M-TMSI index, so a later re-attach with the native GUTI can
// reuse it and skip authentication (TS 24.301 §4.4.2 / annex C).
func (m *MME) onImplicitDetachExpiry(ue *UeContext, gen uint64) {
	// A timer callback has no request context; the teardown must complete regardless,
	// so it runs on a fresh root.
	ctx, span := guardSpan(trace.SpanContext{}, "mme/implicit_detach_expire", "implicit detach", 0)
	defer span.End()

	ue.connMu.Lock()
	defer ue.connMu.Unlock()

	m.mu.Lock()

	if ue.idleGen != gen || ue.Connected() {
		m.mu.Unlock()
		return
	}

	m.stopIdleTimersLocked(ue)
	ue.TransitionTo(ctx, EMMDeregistered)
	imsi := ue.imsiOrEmpty()

	m.mu.Unlock()

	logger.From(ctx, logger.MmeLog).Info("implicit detach: UE unreachable, deregistering (native security context retained)",
		logger.SUPIFromIMSI(imsi))

	m.ReleaseAllSessions(ctx, ue, models.ReleaseFor(models.ReleaseImplicitDeregistration))
	ue.trace.Release()
}
