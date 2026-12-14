// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"context"

	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/nasreply"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
	"go.uber.org/zap"
)

func handleRegistrationComplete(ctx context.Context, amfInstance *amf.AMF, ue *amf.UeContext, msg *fgs.RegistrationComplete) nasreply.Disposition {
	if ue.RegStep() != amf.RegStepContextSetup {
		logger.From(ctx, logger.AmfLog).Warn("state mismatch: receive Registration Complete message outside context setup", zap.String("state", string(ue.State())))
		return nasreply.Silent(nasreply.ReasonOutOfState)
	}

	amfInstance.MarkRegistered(ctx, ue)
	amfInstance.ReleaseInapplicableControlPlaneSessions(ctx, ue)

	var sor []byte
	if msg != nil {
		sor = msg.SORTransparentContainer
	}

	amfInstance.AcknowledgeSoR(ctx, ue, sor)

	conn := ue.Conn()
	if conn == nil {
		logger.From(ctx, logger.AmfLog).Warn("no active NAS connection")
		return nasreply.Handled()
	}

	conn.StopNASGuard(ctx)

	// UE confirmed receipt of the new GUTI — free the old one (TS 24.501)
	amfInstance.CommitGUTIRealloc(ue)

	// Configuration update command delivers the operator network name (TS 24.501).
	operator, err := amfInstance.Operator(ctx)
	if err != nil {
		logger.From(ctx, logger.AmfLog).Error("cannot SendConfigurationUpdateCommand: failed to get operator", zap.Error(err))
	} else {
		amf.SendConfigurationUpdateCommand(ctx, amfInstance, ue, false, operator)
	}

	forPending := conn.RegistrationRequest.FOR

	udsHasPending := conn.RegistrationRequest.UplinkDataStatus != nil

	hasActiveSessions := conn.HasActiveN2Sessions()

	shouldRelease := !forPending && !udsHasPending && !hasActiveSessions

	if !shouldRelease {
		amfInstance.ReconcileSessionsForUE(ctx, ue)
	}

	if shouldRelease {
		ueConn := ue.Conn()
		if ueConn == nil {
			logger.From(ctx, logger.AmfLog).Warn("ue is not connected to RAN")
			return nasreply.Handled()
		}

		cause := ngap.CauseNASNormalRelease.Cause()

		if ueConn.MTSignallingPending() {
			ueConn.DeferRelease(ctx, cause)
			ue.ClearRegistrationRequestData()

			return nasreply.Handled()
		}

		ueConn.SetReleaseAction(amf.UeContextN2NormalRelease)

		ueConn.SendUEContextReleaseCommand(ctx, cause)
	}

	ue.ClearRegistrationRequestData()

	return nasreply.Handled()
}
