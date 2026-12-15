// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package smf

import (
	"context"
	"errors"
	"fmt"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas/fgs"
	"go.uber.org/zap"
)

var errNotControlPlaneOnly = errors.New("the session is not for control plane data")

func (s *SMF) BindControlPlane(ctx context.Context, ref string) error {
	sc := s.GetSession(ref)
	if sc == nil {
		return fmt.Errorf("no session %q", ref)
	}

	dropped, err := s.bindControlPlaneLocked(ctx, sc)

	return s.finishBinding(ctx, sc, dropped, err)
}

func (s *SMF) bindControlPlaneLocked(ctx context.Context, sc *SMContext) (*droppedSource, error) {
	sc.Mutex.Lock()
	defer sc.Mutex.Unlock()

	if sc.Tunnel == nil {
		return nil, fmt.Errorf("session %q has no user plane", sc.Ref)
	}

	if !sc.ControlPlaneOnly {
		return nil, fmt.Errorf("session %q: %w", sc.Ref, errNotControlPlaneOnly)
	}

	dropped, err := s.bindDownlink(ctx, sc, sc.Access, AnchorBinding{ControlPlane: true}, nil)
	if err != nil {
		return nil, err
	}

	s.registerIPv6SessionIfNeeded(ctx, sc)

	return dropped, nil
}

func (s *SMF) SendUplinkData(ctx context.Context, ref string, packet []byte) error {
	sc := s.GetSession(ref)
	if sc == nil {
		return fmt.Errorf("no session %q", ref)
	}

	sc.Mutex.Lock()

	if sc.Tunnel == nil {
		sc.Mutex.Unlock()
		return fmt.Errorf("session %q has no user plane", sc.Ref)
	}

	if !sc.ControlPlaneOnly {
		sc.Mutex.Unlock()
		return fmt.Errorf("session %q: %w", sc.Ref, errNotControlPlaneOnly)
	}

	teid, qfi, s1u := sc.Tunnel.N3TEID, sc.Tunnel.uplinkQFI(), sc.Access == Access4G
	sc.Mutex.Unlock()

	return s.upf.InjectUplink(teid, qfi, s1u, packet)
}

func (s *SMF) SessionControlPlaneOnly(ref string) bool {
	sc := s.GetSession(ref)
	if sc == nil {
		return false
	}

	sc.Mutex.Lock()
	defer sc.Mutex.Unlock()

	return sc.ControlPlaneOnly
}

func (s *SMF) ReleaseForReactivation(ctx context.Context, ref string) error {
	sc := s.GetSession(ref)
	if sc == nil {
		return nil
	}

	sc.Mutex.Lock()
	defer sc.Mutex.Unlock()

	if s.GetSession(ref) != sc || sc.releasing {
		return nil
	}

	return s.startRelease(ctx, sc, 0, fgs.GSMCauseReactivationRequested, models.ReleaseFor(models.ReleasePolicyChanged))
}

func (s *SMF) HandleControlPlaneDownlink(ctx context.Context, seid uint64, packet []byte) {
	sc := s.GetSessionBySEID(seid)
	if sc == nil {
		logger.SmfLog.Debug("control plane data for an unknown session", logger.SEID(seid))
		return
	}

	sc.Mutex.Lock()
	supi, access, pduSessionID, ebi := sc.Supi, sc.Access, sc.PDUSessionID, sc.EBI
	sc.Mutex.Unlock()

	var err error

	switch access {
	case Access4G:
		if s.mme == nil {
			return
		}

		err = s.mme.DeliverDownlinkData(ctx, supi.IMSI(), ebi, packet)
	default:
		if s.amf == nil {
			return
		}

		err = s.amf.DeliverDownlinkData(ctx, supi, pduSessionID, packet)
	}

	if err != nil {
		logger.SmfLog.Debug("could not deliver downlink data over the control plane",
			logger.SUPI(supi.String()), logger.PDUSessionID(pduSessionID), zap.Error(err))
	}
}
