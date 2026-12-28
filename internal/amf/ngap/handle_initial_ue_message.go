// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-FileCopyrightText: 2022-present Intel Corporation
// SPDX-FileCopyrightText: 2021 Open Networking Foundation <info@opennetworking.org>
// Copyright 2019 free5GC.org
// Modified by Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package ngap

import (
	"context"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/amf/util"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/ngap"
	"go.uber.org/zap"
)

func HandleInitialUEMessage(ctx context.Context, amfInstance *amf.AMF, ran *amf.Radio, msg *ngap.InitialUEMessage) {
	// A gNB may reuse a RAN-UE-NGAP-ID before its prior UEContextRelease completes; drop
	// any stale conn first so a deferred UEContextReleaseComplete cannot remove the fresh
	// context (TS 38.413).
	amfInstance.ReleaseConnsWithRanUeNgapID(ctx, ran, models.RanUeNgapID(msg.RANUENGAPID))

	ueConn, err := amfInstance.NewUeConn(ran, models.RanUeNgapID(msg.RANUENGAPID))
	if err != nil {
		ran.Log(ctx).Error("Failed to add Ran UE to the pool", zap.Error(err))
		return
	}

	ueConn.OpenedBy(ctx)
	ueConn.Log(ctx).Debug("Added Ran UE to the pool")

	reportDiagnostics(ctx, ran, ngap.ProcInitialUEMessage, ngap.TriggeringInitiatingMessage,
		ueAssociated(ngap.AMFUENGAPID(ueConn.AmfUeNgapID), msg.RANUENGAPID), msg.Diagnostics())

	ueConn.UpdateLocation(ctx, msg.UserLocationInformation)

	ueConn.UeContextRequest = msg.UEContextRequest != nil
	ueConn.EDTSession = msg.EDTSession != nil
	ueConn.SetRRCEstablishmentCause(msg.RRCEstablishmentCause)
	ueConn.CEModeBSupported = msg.CEmodeBSupportIndicator != nil
	ueConn.LTEM = msg.LTEMIndication != nil
	ueConn.RedCap = msg.RedCapIndication != nil
	_, servingTAI := ueConn.ServingLocation()
	ueConn.NBIoT = amfInstance.NBIoTTAI(servingTAI)
	ueConn.AccessReported = true

	if amfInstance.NAS == nil {
		ueConn.Log(ctx).Error("NAS handler not set")
		return
	}

	resumeExistingContext(ctx, amfInstance, ueConn, msg)

	ueConn.Serialize(func() { amfInstance.NAS.HandleNAS(ctx, ueConn, msg.NASPDU) })

	// A NAS message that never established a UE context (undecodable, no usable mobile
	// identity, or not a registration request) leaves a bare RAN connection; release it so
	// an unauthenticated peer cannot exhaust RAN-UE-NGAP-IDs. A message that bound a context
	// is torn down on its own registration path, and a rejected service request is released
	// through the RAN.
	if ueConn.UeContext() == nil && !amfInstance.ReleaseClaimed(ueConn) {
		if rerr := amfInstance.RemoveUeConn(ctx, ueConn); rerr != nil {
			ueConn.Log(ctx).Error("failed to release bare RAN UE", zap.Error(rerr))
		}
	}
}

// resumeExistingContext optimistically binds an existing, integrity-verified context to a
// fresh connection when an initial NAS message cites a known 5G-S-TMSI in the NGAP IE, so
// the NAS layer need not re-resolve it. It binds nothing when the message cannot be
// authenticated for the cited context (TS 24.501), leaving the NAS layer to resolve or
// register on a fresh context.
func resumeExistingContext(ctx context.Context, amfInstance *amf.AMF, ueConn *amf.UeConn, msg *ngap.InitialUEMessage) {
	if msg.FiveGSTMSI == nil {
		return
	}

	ueConn.Log(ctx).Debug("Receive 5G-S-TMSI")

	operatorInfo, err := amfInstance.OperatorInfo(ctx)
	if err != nil {
		ueConn.Log(ctx).Error("Could not get operator info", zap.Error(err))
		return
	}

	// <5G-S-TMSI> := <AMF Set ID><AMF Pointer><5G-TMSI>
	// GUAMI := <MCC><MNC><AMF Region ID><AMF Set ID><AMF Pointer>
	// 5G-GUTI := <GUAMI><5G-TMSI>
	region, _, _, err := util.AMFIDToNGAP(operatorInfo.Guami.AmfID)
	if err != nil {
		ueConn.Log(ctx).Error("invalid operator AMF id", zap.Error(err))
		return
	}

	amfID := util.AMFIDToModels(region, msg.FiveGSTMSI.AMFSetID, msg.FiveGSTMSI.AMFPointer)

	tmsi, err := etsi.NewTMSI(uint32(msg.FiveGSTMSI.FiveGTMSI))
	if err != nil {
		ueConn.Log(ctx).Warn("invalid tmsi", zap.Error(err))
	}

	guti, err := etsi.NewGUTI5G(operatorInfo.Guami.PlmnID.Mcc, operatorInfo.Guami.PlmnID.Mnc, amfID, tmsi)
	if err != nil {
		ueConn.Log(ctx).Warn("invalid guti", zap.Error(err))
	}

	amfUe, ok := amfInstance.LookupUeByGuti(operatorInfo.Guami, guti)
	if !ok {
		ueConn.Log(ctx).Warn("Unknown UE", logger.GUTI(guti.String()))
		return
	}

	if !amfUe.ReuseForInboundNAS(msg.NASPDU) {
		// The message cites an existing context but is not authenticated for it. Do not
		// bind to or mutate the live context; the NAS layer registers it on a fresh
		// context pending authentication.
		ueConn.Log(ctx).Info("Initial UE Message cites a known GUTI but is not authenticated for that context; registering on a fresh context", logger.GUTI(guti.String()))
		return
	}

	if amfUe.Conn() != nil {
		ueConn.Log(ctx).Debug("Implicit Deregistration")
	}

	ueConn.Log(ctx).Debug("UeContext Attach UeConn")
	amfInstance.AttachUeConn(ctx, amfUe, ueConn)
}
