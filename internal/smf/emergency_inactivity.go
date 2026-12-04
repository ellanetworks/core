// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package smf

import (
	"context"
	"time"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas/fgs"
	"go.uber.org/zap"
)

const defaultEmergencyInactivity = 30 * time.Minute

func WithEmergencyInactivity(d time.Duration) Option {
	return func(s *SMF) { s.emergencyInactivity = d }
}

func emergencyMedia(rules []PCCRule) bool {
	for _, r := range rules {
		if r.QCI != models.EmergencyDefault5QI {
			return true
		}
	}

	return false
}

// TS 23.503 clause 6.1.3.10
// TS 23.203 clause 6.1.10.3.2
func (s *SMF) superviseEmergencyInactivityLocked(sc *SMContext, d *PolicyDecision) {
	if !sc.Emergency {
		return
	}

	media := emergencyMedia(d.Rules)

	switch {
	case media:
		sc.stopEmergencyInactivityLocked()
	case sc.emergencyMedia:
		sc.stopEmergencyInactivityLocked()

		gen := sc.emergencyInactivityGen
		ref := sc.Ref
		sc.emergencyInactivityTimer = time.AfterFunc(s.emergencyInactivity, func() {
			s.emergencyInactivityExpired(ref, gen)
		})
	}

	sc.emergencyMedia = media
}

func (sc *SMContext) stopEmergencyInactivityLocked() {
	if sc.emergencyInactivityTimer != nil {
		sc.emergencyInactivityTimer.Stop()
		sc.emergencyInactivityTimer = nil
	}

	sc.emergencyInactivityGen++
}

func (s *SMF) emergencyInactivityExpired(ref string, gen uint64) {
	ctx := context.Background()

	sc := s.GetSession(ref)
	if sc == nil {
		return
	}

	sc.Mutex.Lock()

	if sc.emergencyInactivityGen != gen || sc.releasing {
		sc.Mutex.Unlock()
		return
	}

	sc.emergencyInactivityTimer = nil
	onEPS := sc.Access == Access4G
	supi, ebi := sc.Supi, sc.EBI

	logger.SmfLog.Info("emergency session inactive; releasing it", logger.SMContextRef(ref))

	var err error
	if !onEPS {
		err = s.startRelease(ctx, sc, 0, fgs.GSMCauseRegularDeactivation, models.ReleaseFor(models.ReleaseEmergencyInactivity))
	}

	sc.Mutex.Unlock()

	if onEPS && s.mme != nil {
		err = s.mme.ReactivateEPSBearer(ctx, supi.IMSI(), ebi, models.ReleaseEmergencyInactivity)
	}

	if err != nil {
		logger.SmfLog.Warn("failed to release the inactive emergency session", logger.SMContextRef(ref), zap.Error(err))
	}
}
