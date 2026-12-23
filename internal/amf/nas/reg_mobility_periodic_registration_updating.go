// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-FileCopyrightText: 2021 Open Networking Foundation <info@opennetworking.org>
// Copyright 2019 free5GC.org
// Modified by Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"context"
	"slices"

	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/metrics"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
	"go.uber.org/zap"
)

func HandleMobilityAndPeriodicRegistrationUpdating(ctx context.Context, amfInstance *amf.AMF, ue *amf.UeContext) {
	logger.From(ctx, logger.AmfLog).Debug("Handle MobilityAndPeriodicRegistrationUpdating")

	ueConn := ue.Conn()
	if ueConn == nil {
		logger.From(ctx, logger.AmfLog).Warn("ue is not connected to RAN")
		return
	}

	conn := ue.Conn()
	if conn == nil {
		logger.From(ctx, logger.AmfLog).Warn("no active NAS connection")
		return
	}

	operatorInfo, err := amfInstance.OperatorInfo(ctx)
	if err != nil {
		abortRegistration(ctx, amfInstance, ue, "get operator info", err)
		return
	}

	if v, ok := ue.Visitor(); !ok || (v.Registered && v.Subscription != nil) {
		continueMobilityRegistration(ctx, amfInstance, ue, ueConn, conn, operatorInfo)
		return
	}

	amfInstance.RequestHPLMNRegistration(ctx, ue, conn, false, func(ctx context.Context, err error) {
		if ue.RegStep() != amf.RegStepContextSetup {
			logger.From(ctx, logger.AmfLog).Info("registration moved on while registering at the home network; dropping the answer")
			return
		}

		if err == nil {
			err = amfInstance.RegisterUE(ctx, ue)
		}

		if err != nil {
			rejectOrRelease(ctx, amfInstance, ue, "register the visitor", err, amf.HPLMNRegistrationRejection)
			return
		}

		continueMobilityRegistration(ctx, amfInstance, ue, ueConn, conn, operatorInfo)
	})
}

func continueMobilityRegistration(ctx context.Context, amfInstance *amf.AMF, ue *amf.UeContext, ueConn, conn *amf.UeConn, operatorInfo *amf.OperatorInfo) {
	subscriberProfile, err := amfInstance.SubscriberProfile(ctx, ue.Supi())
	if err != nil {
		abortRegistration(ctx, amfInstance, ue, "get subscriber profile", err)
		return
	}

	if !subscriberProfile.Allow5G {
		logger.LogRegistrationAttempt(ctx, logger.AmfLog, metrics.RAT5G, conn.RadioID(), registrationTypeName(conn.RegistrationType5GS), amfInstance.IsRoamer(ctx, ue), logger.RegistrationRejected)

		logger.From(ctx, logger.AmfLog).Info("registration update rejected: 5G not allowed for subscriber")

		amf.SendRegistrationReject(ctx, ueConn, fgs.GMMCauseServicesNotAllowed)
		ue.Deregister(ctx, models.ReleaseFor(models.ReleaseSubscriptionChanged))

		return
	}

	if len(subscriberProfile.AllowedNssai) == 0 {
		logger.LogRegistrationAttempt(ctx, logger.AmfLog, metrics.RAT5G, conn.RadioID(), registrationTypeName(conn.RegistrationType5GS), amfInstance.IsRoamer(ctx, ue), logger.RegistrationRejected)

		amf.SendRegistrationReject(ctx, ueConn, fgs.GMMCauseServicesNotAllowed)
		ue.Deregister(ctx, models.ReleaseFor(models.ReleaseSubscriptionChanged))

		return
	}

	ue.SetAllowedNssai(subscriberProfile.AllowedNssai)

	amfInstance.ActivateTrace(ctx, ue)

	amf.ApplyPowerSavingRequest(amfInstance, ue, conn.RegistrationRequest)

	if conn.RegistrationRequest.RequestedDRXParameters != nil {
		drx := conn.RegistrationRequest.RequestedDRXParameters.Value
		if drx > fgs.DRXCycleParameterT256 {
			logger.From(ctx, logger.AmfLog).Warn("UE requested reserved DRX value, treating as not specified", zap.Stringer("drx_value", drx))
			drx = fgs.DRXValueNotSpecified
		}

		ue.DRXParameter = drx
	}

	ue.SetAmbr(subscriberProfile.Ambr)
	ue.SetAllow4G(subscriberProfile.EPSInterworking)

	if !adoptArrivingSessions(ctx, amfInstance, ue, conn) {
		return
	}

	ue.UpdateCIoT(conn.RegistrationRequest.UpdateType5GS)

	if err := amfInstance.ConfirmRegistration(ctx, ue); err != nil {
		logger.From(ctx, logger.AmfLog).Warn("failed to register the UE on registration update", zap.Error(err))
	}

	releaseLocallyDeactivatedEPSBearers(ctx, amfInstance, ue, conn)

	var (
		reactivationResult        *[16]bool
		errPduSessionID, errCause []uint8
	)

	var (
		ctxList ngap.PDUSessionResourceSetupListCxtReq
		suList  ngap.PDUSessionResourceSetupListSUReq
	)

	appendPendingN1 := func(uint8) error { return nil }

	requestData := ue.PagingPending().Request()
	signallingPage := ue.PagingPending().SignallingOnly()

	deliveredPending := false

	defer func() {
		if requestData == nil {
			return
		}

		if deliveredPending || signallingPage {
			ue.PagingDelivered(ctx)

			return
		}

		ue.PagingFailed(ctx, models.N1N2FailureCauseUnspecified)
	}()

	proc, initialContextSetup := ueConn.ClaimN2Setup(n2SessionsRequested(ue, conn.RegistrationRequest, requestData))

	n2Setup := ueConn.N2Setup(proc)

	if conn.RegistrationRequest.UplinkDataStatus != nil {
		uplinkDataPsi := conn.RegistrationRequest.UplinkDataStatus.PSI
		reactivationResult = new([16]bool)
		limit, limited := ue.UserPlaneResourceLimit()
		activated := 0

		for idx, hasUplinkData := range uplinkDataPsi {
			pduSessionID := uint8(idx)
			if smContext, ok := ue.SmContextFindByPDUSessionID(pduSessionID); ok {
				if hasUplinkData {
					if limited && activated >= limit {
						reactivationResult[pduSessionID] = true
						errPduSessionID = append(errPduSessionID, pduSessionID)
						errCause = append(errCause, uint8(fgs.GMMCauseInsufficientUserPlaneResources))

						continue
					}

					activated++

					if !n2Setup.ClaimSession(pduSessionID) {
						logger.From(ctx, logger.AmfLog).Debug("skipping PDU session already set up on the NG-RAN node",
							logger.PDUSessionID(pduSessionID))

						continue
					}

					binaryDataN2SmInformation, err := amfInstance.Session.ActivateSmContext(ctx, smContext.Ref)
					if err != nil {
						logger.From(ctx, logger.AmfLog).Warn("SendActivateSmContextRequest Error", zap.Error(err), logger.PDUSessionID(pduSessionID))
						reactivationResult[pduSessionID] = true
						errPduSessionID = append(errPduSessionID, pduSessionID)
						cause := fgs.GMMCauseProtocolErrorUnspecified
						errCause = append(errCause, uint8(cause))
					} else {
						if initialContextSetup {
							item, err := amf.PDUSessionSetupItem(pduSessionID, smContext.Snssai, nil, binaryDataN2SmInformation)
							if err != nil {
								logger.From(ctx, logger.AmfLog).Error("could not build PDU session setup item", zap.Error(err), logger.PDUSessionID(pduSessionID))
							} else {
								ctxList = append(ctxList, item)
							}
						} else {
							item, err := amf.PDUSessionSetupItemSUReq(pduSessionID, smContext.Snssai, nil, binaryDataN2SmInformation)
							if err != nil {
								logger.From(ctx, logger.AmfLog).Error("could not build PDU session setup item", zap.Error(err), logger.PDUSessionID(pduSessionID))
							} else {
								suList = append(suList, item)
							}
						}
					}
				}
			}
		}
	}

	pduSessionStatus := syncPDUSessionStatus(ctx, amfInstance, ue, conn.RegistrationRequest)

	ue.AllocateRegistrationArea(amfInstance.RegistrationAreaFor(ue, operatorInfo.Tais))
	amfInstance.NotifyRATChange(ue)

	err = amfInstance.ReallocateGUTI(ctx, ue)
	if err != nil {
		abortRegistration(ctx, amfInstance, ue, "reallocate GUTI", err)
		return
	}

	guti, err := amfInstance.Guti(operatorInfo.Guami, ue)
	if err != nil {
		abortRegistration(ctx, amfInstance, ue, "build 5G-GUTI", err)
		return
	}

	if conn.RegistrationRequest.AllowedPDUSessionStatus != nil {
		if requestData != nil {
			n1Msg := requestData.BinaryDataN1Message
			n2Info := requestData.BinaryDataN2Information

			if n2Info == nil || requestData.Standalone() {
				if len(suList) != 0 {
					plain, err := amf.BuildRegistrationAccept(amfInstance, ue, guti, pduSessionStatus, reactivationResult, errPduSessionID, errCause, *operatorInfo.Guami.PlmnID)
					if err != nil {
						logger.From(ctx, logger.AmfLog).Warn("failed to build registration accept", zap.Error(err))

						return
					}

					logger.LogRegistrationAttempt(ctx, logger.AmfLog, metrics.RAT5G, conn.RadioID(), registrationTypeName(conn.RegistrationType5GS), ue.IsVisitor(), logger.RegistrationAccepted)

					ambr := ue.Ambr()

					if err := ue.SendDownlinkNAS(plain, uint8(fgs.SHTIntegrityProtectedCiphered), func(wire []byte) error {
						if err := ueConn.SendPDUSessionResourceSetupRequest(
							ctx,
							ambr.Uplink,
							ambr.Downlink,
							wire,
							suList,
						); err != nil {
							n2Setup.End(ctx)

							return err
						}

						n2Setup.Arm(ctx, amfInstance.N2SetupGuardCfg)

						return nil
					}); err != nil {
						abortRegistration(ctx, amfInstance, ue, "send PDU session resource setup request", err)

						return
					}

					amf.ArmRegistrationAcceptGuard(ctx, amfInstance, ue, plain)

					logger.From(ctx, logger.AmfLog).Info("Sent NGAP pdu session resource setup request")
				} else {
					logger.LogRegistrationAttempt(ctx, logger.AmfLog, metrics.RAT5G, conn.RadioID(), registrationTypeName(conn.RegistrationType5GS), ue.IsVisitor(), logger.RegistrationAccepted)

					staged := func() (ngap.PDUSessionResourceSetupListCxtReq, error) { return ctxList, nil }

					if amf.SendRegistrationAccept(ctx, amfInstance, ue, pduSessionStatus, reactivationResult, errPduSessionID, errCause, initialContextSetup, staged, *operatorInfo.Guami.PlmnID, operatorInfo.Guami) {
						n2Setup.Arm(ctx, amfInstance.N2SetupGuardCfg)
					} else {
						n2Setup.End(ctx)
					}

					logger.From(ctx, logger.AmfLog).Info("Sent GMM registration accept")
				}

				if requestData.Standalone() {
					if err := amf.DeliverStandaloneN1N2(ctx, ue, ueConn, requestData); err != nil {
						logger.From(ctx, logger.AmfLog).Warn("failed to deliver buffered downlink message", zap.Error(err))
					}
				} else if len(n1Msg) > 0 {
					amf.SendDLNASTransport(ctx, ueConn, fgs.PayloadContainerTypeN1SMInfo, n1Msg, fgs.PDUSessionID(requestData.PduSessionID), 0)
				}

				deliveredPending = true

				return
			}

			_, exist := ue.SmContextFindByPDUSessionID(requestData.PduSessionID)
			if !exist {
				// UE referenced a PDU session id it holds no context for; release the
				// half-updated registration to avoid leaking it.
				abortRegistration(ctx, amfInstance, ue, "UE referenced unknown PDU session id", nil)

				return
			}

			appendPendingN1 = func(sht uint8) error {
				stage := func(nasPdu []byte) error {
					if initialContextSetup {
						item, err := amf.PDUSessionSetupItem(requestData.PduSessionID, requestData.SNssai, nasPdu, n2Info)
						if err != nil {
							logger.From(ctx, logger.AmfLog).Error("could not build PDU session setup item", zap.Error(err), logger.PDUSessionID(requestData.PduSessionID))

							return nil
						}

						ctxList = append(ctxList, item)

						return nil
					}

					item, err := amf.PDUSessionSetupItemSUReq(requestData.PduSessionID, requestData.SNssai, nasPdu, n2Info)
					if err != nil {
						logger.From(ctx, logger.AmfLog).Error("could not build PDU session setup item", zap.Error(err), logger.PDUSessionID(requestData.PduSessionID))

						return nil
					}

					suList = append(suList, item)

					return nil
				}

				if n1Msg == nil {
					if err := stage(nil); err != nil {
						return err
					}

					deliveredPending = true

					return nil
				}

				plain, err := amf.BuildDLNASTransport(fgs.PayloadContainerTypeN1SMInfo, n1Msg, new(fgs.PDUSessionID(requestData.PduSessionID)), nil, nil)
				if err != nil {
					return err
				}

				if err := ue.SendDownlinkNAS(plain, sht, stage); err != nil {
					return err
				}

				deliveredPending = true

				return nil
			}
		}
	}

	sht := uint8(fgs.SHTIntegrityProtectedCiphered)

	if initialContextSetup {
		logger.LogRegistrationAttempt(ctx, logger.AmfLog, metrics.RAT5G, conn.RadioID(), registrationTypeName(conn.RegistrationType5GS), ue.IsVisitor(), logger.RegistrationAccepted)

		staged := func() (ngap.PDUSessionResourceSetupListCxtReq, error) {
			if err := appendPendingN1(sht); err != nil {
				return nil, err
			}

			return ctxList, nil
		}

		if amf.SendRegistrationAccept(ctx, amfInstance, ue, pduSessionStatus, reactivationResult, errPduSessionID, errCause, initialContextSetup, staged, *operatorInfo.Guami.PlmnID, operatorInfo.Guami) {
			n2Setup.Arm(ctx, amfInstance.N2SetupGuardCfg)
		} else {
			n2Setup.End(ctx)
		}

		logger.From(ctx, logger.AmfLog).Info("Sent GMM registration accept")

		return
	}

	plain, err := amf.BuildRegistrationAccept(amfInstance, ue, guti, pduSessionStatus, reactivationResult, errPduSessionID, errCause, *operatorInfo.Guami.PlmnID)
	if err != nil {
		abortRegistration(ctx, amfInstance, ue, "build registration accept", err)

		return
	}

	logger.LogRegistrationAttempt(ctx, logger.AmfLog, metrics.RAT5G, conn.RadioID(), registrationTypeName(conn.RegistrationType5GS), ue.IsVisitor(), logger.RegistrationAccepted)

	var acceptWire []byte

	if err := ue.SendDownlinkNAS(plain, sht, func(wire []byte) error {
		acceptWire = wire

		return nil
	}); err != nil {
		abortRegistration(ctx, amfInstance, ue, "send registration accept", err)

		return
	}

	if err := appendPendingN1(sht); err != nil {
		abortRegistration(ctx, amfInstance, ue, "send buffered N1 SM message", err)

		return
	}

	if len(suList) != 0 {
		ambr := ue.Ambr()

		if err := ueConn.SendPDUSessionResourceSetupRequest(
			ctx,
			ambr.Uplink,
			ambr.Downlink,
			acceptWire,
			suList,
		); err != nil {
			n2Setup.End(ctx)
			abortRegistration(ctx, amfInstance, ue, "send registration accept", err)

			return
		}

		n2Setup.Arm(ctx, amfInstance.N2SetupGuardCfg)
	} else {
		n2Setup.End(ctx)

		if err := ueConn.SendDownlinkNASTransport(ctx, acceptWire); err != nil {
			abortRegistration(ctx, amfInstance, ue, "send registration accept", err)

			return
		}
	}

	amf.ArmRegistrationAcceptGuard(ctx, amfInstance, ue, plain)

	logger.From(ctx, logger.AmfLog).Info("sent registration accept")
}

func movingFromEPC(req *fgs.RegistrationRequest) bool {
	return req != nil && req.UEStatus != nil && req.UEStatus.S1ModeReg
}

func releaseLocallyDeactivatedEPSBearers(ctx context.Context, amfInstance *amf.AMF, ue *amf.UeContext, conn *amf.UeConn) {
	status := conn.RegistrationRequest.EPSBearerContextStatus
	if status == nil || !conn.ArrivedFromEPS() || amfInstance.EPS == nil {
		return
	}

	inactive := func(ebi uint8) bool { return int(ebi) >= len(status.Active) || !status.Active[ebi] }

	defaults := ue.EPSBearerIdentities()

	for pduSessionID, ebis := range ue.FlowEPSBearerIdentities() {
		if inactive(defaults[pduSessionID]) {
			continue
		}

		gone := slices.DeleteFunc(ebis, func(ebi uint8) bool { return !inactive(ebi) })

		smContext, ok := ue.SmContextFindByPDUSessionID(pduSessionID)
		if len(gone) == 0 || !ok {
			continue
		}

		ue.ReleaseFlowEPSBearerIdentities(pduSessionID, smContext.Ref, gone)
		amfInstance.Session.ReleaseInactiveEPSBearers(ctx, smContext.Ref, gone)
	}

	for pduSessionID, ebi := range defaults {
		if !inactive(ebi) {
			continue
		}

		smContext, ok := ue.SmContextFindByPDUSessionID(pduSessionID)
		if !ok {
			continue
		}

		if err := amfInstance.Session.ReleaseSmContext(ctx, smContext.Ref, models.ReleaseFor(models.ReleaseStatusMismatch).WithLocation(ue.GetUserLocation())); err != nil {
			logger.From(ctx, logger.AmfLog).Warn("failed to release a PDU session the UE deactivated in EPS",
				zap.Error(err), logger.PDUSessionID(pduSessionID), zap.Uint8("ebi", ebi))
		}

		ue.DeleteSmContext(pduSessionID)
	}
}

func n2SessionsRequested(ue *amf.UeContext, req *fgs.RegistrationRequest, buffered *models.N1N2MessageTransferRequest) bool {
	if req.UplinkDataStatus != nil {
		for idx, hasUplinkData := range req.UplinkDataStatus.PSI {
			if !hasUplinkData {
				continue
			}

			if _, ok := ue.SmContextFindByPDUSessionID(uint8(idx)); ok {
				return true
			}
		}
	}

	if req.AllowedPDUSessionStatus == nil {
		return false
	}

	if buffered == nil || buffered.Standalone() || buffered.BinaryDataN2Information == nil {
		return false
	}

	_, ok := ue.SmContextFindByPDUSessionID(buffered.PduSessionID)

	return ok
}
