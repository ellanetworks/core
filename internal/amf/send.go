// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-FileCopyrightText: 2021 Open Networking Foundation <info@opennetworking.org>
// Copyright 2019 free5GC.org
//
// Modified by Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/amf/procedure"
	"github.com/ellanetworks/core/internal/amf/util"
	"github.com/ellanetworks/core/internal/guard"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/metrics"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/tracing/attrs"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

var nasSendTracer = otel.Tracer("ella-core/amf/nas/send")

func armNASGuard(ctx context.Context, conn *UeConn, ueConn *UeConn, cfg guard.TimerValue, name string, plain []byte, sht uint8, onExhausted func(context.Context)) {
	ue := conn.UeContext()

	conn.armNASGuardWith(ctx, cfg, name,
		func(ctx context.Context, attempt int32) {
			if ue.Conn() != conn {
				return
			}

			conn.Log(ctx).Warn("retransmitting NAS request", zap.String("timer", name), zap.Int32("attempt", attempt))

			if err := ue.SendDownlinkNAS(plain, sht, func(wire []byte) error {
				return ueConn.SendDownlinkNASTransport(ctx, wire)
			}); err != nil {
				ueConn.Log(ctx).Error("failed to retransmit NAS request", zap.String("timer", name), zap.Error(err))
			}
		},
		func(ctx context.Context) {
			if ue.Conn() != conn {
				return
			}

			conn.Log(ctx).Warn("NAS guard exhausted, aborting procedure", zap.String("timer", name))
			onExhausted(ctx)
		},
	)
}

func sendGmm(ctx context.Context, ue *UeConn, spanName string, extra []attribute.KeyValue, sht uint8, build func(*UeContext) ([]byte, error)) {
	if ue == nil || ue.UeContext() == nil {
		logger.AmfLog.Error("cannot send NAS message: ue or amf ue is nil", zap.String("procedure", spanName))
		return
	}

	amfUe := ue.UeContext()

	ctx, span := nasSendTracer.Start(ctx, spanName,
		trace.WithAttributes(append(extra, attrs.SUPI(amfUe.supi.String()))...),
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	defer span.End()

	plain, err := build(amfUe)
	if err != nil {
		ReportProtectFailure(ctx, amfUe, spanName, err)

		return
	}

	write := func(wire []byte) error {
		if err := ue.SendDownlinkNASTransport(ctx, wire); err != nil {
			logger.From(ctx, logger.AmfLog).Warn("failed to send downlink NAS transport", zap.String("procedure", spanName), zap.Error(err))
		}

		return nil
	}

	if err := amfUe.SendDownlinkNAS(plain, sht, write); err != nil {
		ReportProtectFailure(ctx, amfUe, spanName, err)
	}
}

func SendDLNASTransport(ctx context.Context, ue *UeConn, payloadContainerType fgs.PayloadContainerType, nasPdu []byte, pduSessionID fgs.PDUSessionID, cause fgs.GMMCause) {
	var causePtr *fgs.GMMCause
	if cause != 0 {
		causePtr = &cause
	}

	sendGmm(ctx, ue, "nas/send_downlink_nas_transport",
		[]attribute.KeyValue{
			attrs.PDUSessionID(uint8(pduSessionID)),
			attribute.Int("nas.cause", int(cause)),
		},
		uint8(fgs.SHTIntegrityProtectedCiphered),
		func(_ *UeContext) ([]byte, error) {
			return BuildDLNASTransport(payloadContainerType, nasPdu, &pduSessionID, causePtr, nil)
		})
}

func SendIdentityRequest(ctx context.Context, amfInstance *AMF, ue *UeConn, typeOfIdentity fgs.MobileIdentityType) {
	if ue == nil || ue.UeContext() == nil {
		logger.AmfLog.Error("cannot send Identity Request: ue or amf ue is nil")
		return
	}

	amfUe := ue.UeContext()

	ctx, span := nasSendTracer.Start(ctx, "nas/send_identity_request",
		trace.WithAttributes(
			attrs.SUPI(amfUe.supi.String()),
			attribute.Int("nas.type_of_identity", int(typeOfIdentity)),
		),
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	defer span.End()

	conn := amfUe.Conn()
	if conn == nil {
		logger.From(ctx, logger.AmfLog).Error("cannot send Identity Request: no active NAS connection")
		return
	}

	nasMsg, err := BuildIdentityRequest(typeOfIdentity)
	if err != nil {
		ReportProtectFailure(ctx, amfUe, "identity request", err)
		return
	}

	armNASGuard(ctx, conn, ue, amfInstance.NASGuardCfg, "T3570 (Identity Request)", nasMsg, uint8(fgs.SHTPlain), func(ctx context.Context) {
		amfInstance.abortCommonProcedure(ctx, amfUe)
	})

	if err := amfUe.SendDownlinkNAS(nasMsg, uint8(fgs.SHTPlain), func(wire []byte) error {
		return ue.SendDownlinkNASTransport(ctx, wire)
	}); err != nil {
		logger.From(ctx, logger.AmfLog).Warn("failed to send downlink NAS transport", zap.String("procedure", "nas/send_identity_request"), zap.Error(err))
	}
}

func SendAuthenticationRequest(ctx context.Context, amfInstance *AMF, ue *UeConn) {
	if ue == nil || ue.UeContext() == nil {
		logger.AmfLog.Error("cannot send Authentication Request: ue or amf ue is nil")
		return
	}

	ctx, span := nasSendTracer.Start(ctx, "nas/send_authentication_request",
		trace.WithAttributes(
			attrs.SUPI(ue.UeContext().supi.String()),
		),
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	defer span.End()

	amfUe := ue.UeContext()

	conn := amfUe.Conn()
	if conn == nil || conn.AuthenticationCtx == nil {
		logger.From(ctx, logger.AmfLog).Error("cannot send Authentication Request: authentication context of UE is nil")
		return
	}

	nasMsg, err := BuildAuthenticationRequest(amfUe)
	if err != nil {
		ReportProtectFailure(ctx, amfUe, "authentication request", err)
		return
	}

	armNASGuard(ctx, conn, ue, amfInstance.NASGuardCfg, "T3560 (Authentication Request)", nasMsg, uint8(fgs.SHTPlain), func(ctx context.Context) {
		amfInstance.abortCommonProcedure(ctx, amfUe)
	})

	if err := amfUe.SendDownlinkNAS(nasMsg, uint8(fgs.SHTPlain), func(wire []byte) error {
		return ue.SendDownlinkNASTransport(ctx, wire)
	}); err != nil {
		logger.From(ctx, logger.AmfLog).Warn("failed to send downlink NAS transport", zap.String("procedure", "nas/send_authentication_request"), zap.Error(err))
	}
}

func SendAuthenticationReject(ctx context.Context, ue *UeConn) {
	sendGmm(ctx, ue, "nas/send_authentication_reject", nil, uint8(fgs.SHTPlain),
		func(_ *UeContext) ([]byte, error) { return BuildAuthenticationReject() })
}

func SendServiceReject(ctx context.Context, ue *UeConn, cause fgs.GMMCause) {
	sendGmm(ctx, ue, "nas/send_service_reject",
		[]attribute.KeyValue{attribute.Int("nas.cause", int(cause))}, secureExchangeSHT(ue),
		func(_ *UeContext) ([]byte, error) { return BuildServiceReject(cause) })
}

func SendRegistrationReject(ctx context.Context, ue *UeConn, cause5GMM fgs.GMMCause) {
	SendRegistrationRejectWithBackoff(ctx, ue, cause5GMM, 0)
}

func SendRegistrationRejectWithBackoff(ctx context.Context, ue *UeConn, cause5GMM fgs.GMMCause, t3346 time.Duration) {
	sendGmm(ctx, ue, "nas/send_registration_reject",
		[]attribute.KeyValue{attribute.Int("nas.cause", int(cause5GMM))},
		secureExchangeSHT(ue),
		func(_ *UeContext) ([]byte, error) {
			return BuildRegistrationRejectWithBackoff(int(ue.amf.T3502Value.Seconds()), cause5GMM, t3346)
		})
}

func SendSecurityModeCommand(ctx context.Context, amfInstance *AMF, ue *UeConn) error {
	return sendSecurityModeCommand(ctx, amfInstance, ue, BuildSecurityModeCommand, true)
}

func SendEPSNASAlgorithmsSecurityModeCommand(ctx context.Context, amfInstance *AMF, ue *UeConn) error {
	return sendSecurityModeCommand(ctx, amfInstance, ue, BuildEPSNASAlgorithmsSecurityModeCommand, false)
}

func sendSecurityModeCommand(ctx context.Context, amfInstance *AMF, ue *UeConn, build func(*UeContext) ([]byte, error), newContext bool) error {
	if ue == nil || ue.UeContext() == nil {
		return fmt.Errorf("cannot send Security Mode Command: ue or amf ue is nil")
	}

	ctx, span := nasSendTracer.Start(ctx, "nas/send_security_mode_command",
		trace.WithAttributes(
			attrs.SUPI(ue.UeContext().supi.String()),
		),
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	defer span.End()

	amfUe := ue.UeContext()

	plain, err := build(amfUe)
	if err != nil {
		return fmt.Errorf("failed to build security mode command: %w", err)
	}

	sht := uint8(fgs.SHTIntegrityProtectedNewContext)

	if err := amfUe.SendDownlinkNAS(plain, sht, func(wire []byte) error {
		if err := ue.SendDownlinkNASTransport(ctx, wire); err != nil {
			logger.From(ctx, logger.AmfLog).Warn("failed to send downlink NAS transport", zap.String("procedure", "nas/send_security_mode_command"), zap.Error(err))
		}

		return nil
	}); err != nil {
		if newContext {
			amfUe.ClearSecured()
		}

		return fmt.Errorf("failed to protect security mode command: %w", err)
	}

	conn := amfUe.Conn()
	armNASGuard(ctx, conn, ue, amfInstance.NASGuardCfg, "T3560 (Security Mode Command)", plain, sht, func(ctx context.Context) {
		amfUe.EndKeyChainProc(procedure.SecurityMode)

		if newContext {
			amfInstance.DeregisterAndRemoveUeContext(ctx, amfUe, models.ReleaseFor(models.ReleaseRegistrationFailure))
			return
		}

		amfInstance.abortCommonProcedure(ctx, amfUe)
	})

	return nil
}

func (a *AMF) abortCommonProcedure(ctx context.Context, ue *UeContext) {
	if conn := ue.Conn(); conn != nil && conn.RegisteredBeforeRegistration && ue.State() == RegistrationInitiated {
		a.AbortRegistrationRetainingContext(ctx, ue)
		return
	}

	a.DeregisterAndRemoveUeContext(ctx, ue, models.ReleaseFor(models.ReleaseRegistrationFailure))
}

func (a *AMF) AbortRegistrationRetainingContext(ctx context.Context, ue *UeContext) {
	ueConn := ue.Conn()

	ue.SuspendRegistration(ctx)

	if ueConn == nil {
		a.StartMobileReachable(ue, nil)
		return
	}

	ueConn.SetReleaseAction(UeContextN2NormalRelease)

	ueConn.SendUEContextReleaseCommand(ctx, ngap.CauseNASUnspecified.Cause())
}

func secureExchangeSHT(ue *UeConn) uint8 {
	if ue.SecureExchangeEstablished() {
		return uint8(fgs.SHTIntegrityProtectedCiphered)
	}

	return uint8(fgs.SHTPlain)
}

func SendDeregistrationAccept(ctx context.Context, ue *UeConn) {
	sendGmm(ctx, ue, "nas/send_deregistration_accept", nil, secureExchangeSHT(ue),
		func(_ *UeContext) ([]byte, error) { return BuildDeregistrationAccept() })
}

func SendStatus5GMM(ctx context.Context, ue *UeConn, cause fgs.GMMCause) {
	if ue.UeContext() == nil {
		pdu, err := BuildStatus5GMM(cause)
		if err != nil {
			logger.From(ctx, logger.AmfLog).Error("failed to build 5GMM STATUS", zap.Error(err))
			return
		}

		if err := ue.SendPlainNAS(ctx, pdu); err != nil {
			logger.From(ctx, logger.AmfLog).Warn("failed to send 5GMM STATUS", zap.Error(err))
		}

		return
	}

	sendGmm(ctx, ue, "nas/send_5gmm_status",
		[]attribute.KeyValue{attribute.Int("nas.cause", int(cause))}, secureExchangeSHT(ue),
		func(_ *UeContext) ([]byte, error) { return BuildStatus5GMM(cause) })
}

func SendRegistrationAccept(
	ctx context.Context,
	amfInstance *AMF,
	ue *UeContext,
	pDUSessionStatus *[16]bool,
	reactivationResult *[16]bool,
	errPduSessionID, errCause []uint8,
	initialContextSetup bool,
	sessions func() (ngap.PDUSessionResourceSetupListCxtReq, error),
	equivalentPlmnID models.PlmnID,
	supportedGUAMI *models.Guami,
) bool {
	if ue == nil {
		logger.AmfLog.Error("cannot send Registration Accept: ue is nil")
		return false
	}

	ctx, span := nasSendTracer.Start(ctx, "nas/send_registration_accept",
		trace.WithAttributes(
			attrs.SUPI(ue.Supi().String()),
		),
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	defer span.End()

	guti, err := amfInstance.Guti(supportedGUAMI, ue)
	if err != nil {
		ReportProtectFailure(ctx, ue, "5G-GUTI for registration accept", err)
		return false
	}

	ueConn := ue.Conn()
	if ueConn == nil {
		logger.From(ctx, logger.AmfLog).Error("cannot send Registration Accept: ueConn is nil")
		return false
	}

	plain, err := BuildRegistrationAccept(amfInstance, ue, guti, pDUSessionStatus, reactivationResult, errPduSessionID, errCause, equivalentPlmnID)
	if err != nil {
		ReportProtectFailure(ctx, ue, "registration accept", err)

		return false
	}

	sht := uint8(fgs.SHTIntegrityProtectedCiphered)

	if conn := ue.Conn(); conn != nil {
		conn.RegistrationAcceptPlain = plain
	}

	ueSecCap := ue.UESecCap()

	initialContextSetupSent := false

	var acceptWire []byte

	if err := ue.SendDownlinkNAS(plain, sht, func(wire []byte) error {
		acceptWire = wire

		return nil
	}); err != nil {
		ReportProtectFailure(ctx, ue, "registration accept", err)

		if initialContextSetup {
			ueConn.AbortICS(ctx)
		}

		return false
	}

	var pduSessionResourceSetupList ngap.PDUSessionResourceSetupListCxtReq

	if sessions != nil {
		pduSessionResourceSetupList, err = sessions()
		if err != nil {
			ReportProtectFailure(ctx, ue, "buffered N1 SM message", err)

			if initialContextSetup {
				ueConn.AbortICS(ctx)
			}

			return false
		}
	}

	if initialContextSetup {
		ambr := ue.Ambr()

		if err := ueConn.SendInitialContextSetup(
			ctx,
			ambr.Uplink,
			ambr.Downlink,
			ue.AllowedNssai(),
			ue.RadioCapability(),
			ue.RadioCapabilityForPaging,
			ueSecCap,
			acceptWire,
			pduSessionResourceSetupList,
			supportedGUAMI,
		); err != nil {
			logger.From(ctx, logger.AmfLog).Warn("failed to send initial context setup request", zap.Error(err))
		} else {
			initialContextSetupSent = true

			logger.From(ctx, logger.AmfLog).Info("Sent NGAP initial context setup request")
		}
	} else if err := ueConn.SendDownlinkNASTransport(ctx, acceptWire); err != nil {
		logger.From(ctx, logger.AmfLog).Warn("failed to send downlink NAS transport", zap.Error(err))
	} else {
		logger.From(ctx, logger.AmfLog).Info("Sent GMM registration accept")
	}

	if initialContextSetup && !initialContextSetupSent {
		ueConn.AbortICS(ctx)

		return false
	}

	if amfInstance.NASGuardCfg.Enable {
		cfg := amfInstance.NASGuardCfg
		ueConn.armNASGuardWith(ctx, cfg, "T3550 (Registration Accept)", func(ctx context.Context, expireTimes int32) {
			retryUeConn := ue.Conn()
			if retryUeConn == nil {
				ueConn.Log(ctx).Warn("[NAS] UE Context released, abort retransmission of Registration Accept")

				return
			}

			if retryUeConn != ueConn {
				ueConn.Log(ctx).Warn("[NAS] NAS signalling connection replaced, abort retransmission of Registration Accept")
				ueConn.StopNASGuard(ctx)

				return
			}

			if err := ue.SendDownlinkNAS(plain, sht, func(wire []byte) error {
				if initialContextSetup && ueConn.ICS() != ICSCompleted {
					ambr := ue.Ambr()

					if err := ueConn.SendInitialContextSetup(
						ctx,
						ambr.Uplink,
						ambr.Downlink,
						ue.AllowedNssai(),
						ue.RadioCapability(),
						ue.RadioCapabilityForPaging,
						ueSecCap,
						wire,
						pduSessionResourceSetupList,
						supportedGUAMI,
					); err != nil {
						ueConn.Log(ctx).Error("could not send initial context setup request", zap.Error(err))

						return nil
					}

					ueConn.MarkICSPending()

					ueConn.Log(ctx).Info("Sent NGAP initial context setup request")

					return nil
				}

				ueConn.Log(ctx).Warn("T3550 expires, retransmit Registration Accept", zap.Any("expire_times", expireTimes))

				if err := ueConn.SendDownlinkNASTransport(ctx, wire); err != nil {
					ueConn.Log(ctx).Error("could not send downlink NAS transport message", zap.Error(err))
				}

				ueConn.Log(ctx).Info("Sent GMM registration accept")

				return nil
			}); err != nil {
				ueConn.Log(ctx).Error("could not retransmit Registration Accept", zap.Error(err))
			}
		}, func(ctx context.Context) {
			if ue.Conn() != ueConn {
				return
			}

			ueConn.Log(ctx).Warn("T3550 Expires, abort retransmission of Registration Accept", zap.Any("expire_times", cfg.MaxRetryTimes))

			amfInstance.MarkRegistered(ctx, ue)
			ue.ClearRegistrationRequestData()
		})
	}

	return initialContextSetupSent
}

func ArmRegistrationAcceptGuard(ctx context.Context, amfInstance *AMF, ue *UeContext, plain []byte) {
	if !amfInstance.NASGuardCfg.Enable {
		return
	}

	conn := ue.Conn()
	if conn == nil {
		return
	}

	cfg := amfInstance.NASGuardCfg
	conn.armNASGuardWith(ctx, cfg, "T3550 (Registration Accept)", func(ctx context.Context, expireTimes int32) {
		retryUeConn := ue.Conn()
		if retryUeConn == nil {
			conn.Log(ctx).Warn("UE context released, abort retransmission of Registration Accept")
			return
		}

		if retryUeConn != conn {
			conn.Log(ctx).Warn("NAS signalling connection replaced, abort retransmission of Registration Accept")
			conn.StopNASGuard(ctx)

			return
		}

		conn.Log(ctx).Warn("T3550 expires, retransmit Registration Accept", zap.Any("expire_times", expireTimes))

		if err := ue.SendDownlinkNAS(plain, uint8(fgs.SHTIntegrityProtectedCiphered), func(wire []byte) error {
			return conn.SendDownlinkNASTransport(ctx, wire)
		}); err != nil {
			conn.Log(ctx).Error("could not retransmit Registration Accept", zap.Error(err))
		}
	}, func(ctx context.Context) {
		if ue.Conn() != conn {
			return
		}

		conn.Log(ctx).Warn("T3550 Expires, abort retransmission of Registration Accept", zap.Any("expire_times", cfg.MaxRetryTimes))

		amfInstance.MarkRegistered(ctx, ue)
		ue.ClearRegistrationRequestData()
	})
}

func ResendRegistrationAccept(ctx context.Context, amfInstance *AMF, ue *UeContext) {
	conn := ue.Conn()
	if conn == nil || len(conn.RegistrationAcceptPlain) == 0 {
		return
	}

	plain := conn.RegistrationAcceptPlain

	if err := ue.SendDownlinkNAS(plain, uint8(fgs.SHTIntegrityProtectedCiphered), func(wire []byte) error {
		return conn.SendDownlinkNASTransport(ctx, wire)
	}); err != nil {
		logger.From(ctx, logger.AmfLog).Warn("failed to resend Registration Accept", zap.Error(err))
	}

	ArmRegistrationAcceptGuard(ctx, amfInstance, ue, plain)
}

func SendConfigurationUpdateCommand(ctx context.Context, amfInstance *AMF, amfUe *UeContext, includeGUTI bool, operator OperatorConfig) {
	if amfUe == nil {
		return
	}

	ctx, span := nasSendTracer.Start(ctx, "nas/send_configuration_update_command",
		trace.WithAttributes(
			attrs.SUPI(amfUe.Supi().String()),
		),
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	defer span.End()

	ueConn := amfUe.Conn()
	if ueConn == nil {
		logger.From(ctx, logger.AmfLog).Error("cannot SendConfigurationUpdateCommand: UeConn is nil")
		return
	}

	guti, err := amfInstance.Guti(operator.Info().Guami, amfUe)
	if err != nil {
		logger.From(ctx, logger.AmfLog).Error("cannot SendConfigurationUpdateCommand: failed to build 5G-GUTI", zap.Error(err))
		return
	}

	var networkTime *nas.NetworkTime

	if built, err := nas.NewNetworkTime(time.Now()); err != nil {
		logger.From(ctx, logger.AmfLog).Warn("omitting the time from Configuration Update Command", zap.Error(err))
	} else {
		networkTime = &built
	}

	plain, err := BuildConfigurationUpdateCommand(guti, operator.op.SpnFullName, operator.op.SpnShortName, networkTime, includeGUTI)
	if err != nil {
		logger.From(ctx, logger.AmfLog).Error("error building ConfigurationUpdateCommand", zap.Error(err))

		return
	}

	sht := uint8(fgs.SHTIntegrityProtectedCiphered)

	logger.From(ctx, logger.AmfLog).Info("nas/send_configuration_update_command")

	if err := amfUe.SendDownlinkNAS(plain, sht, func(wire []byte) error {
		return ueConn.SendDownlinkNASTransport(ctx, wire)
	}); err != nil {
		logger.From(ctx, logger.AmfLog).Error("could not send configuration update command", zap.Error(err))

		return
	}

	if includeGUTI && amfInstance.NASGuardCfg.Enable {
		cfg := amfInstance.NASGuardCfg

		logger.From(ctx, logger.AmfLog).Info("start T3555 timer")

		conn := amfUe.Conn()
		if conn == nil {
			return
		}

		conn.armNASGuardWith(ctx, cfg, "T3555 (Configuration Update)", func(ctx context.Context, expireTimes int32) {
			conn.Log(ctx).Warn("timer T3555 expired, retransmit Configuration Update Command", zap.Int32("retry", expireTimes))

			retryUeConn := amfUe.Conn()
			if retryUeConn == nil {
				conn.Log(ctx).Warn("UE Context released, abort retransmission of Configuration Update Command")

				return
			}

			if retryUeConn.Radio() == nil {
				retryUeConn.Log(ctx).Warn("Radio is nil, abort retransmission of Configuration Update Command")
				return
			}

			if err := amfUe.SendDownlinkNAS(plain, sht, func(wire []byte) error {
				return retryUeConn.SendDownlinkNASTransport(ctx, wire)
			}); err != nil {
				retryUeConn.Log(ctx).Error("could not send configuration update command", zap.Error(err))
			}
		}, func(ctx context.Context) {
			conn.Log(ctx).Warn("timer T3555 expired too many times, aborting configuration update procedure", zap.Int32("maximum_retries", cfg.MaxRetryTimes))
		},
		)
	}
}

// SendNGAP writes a complete NGAP PDU to this UE's gNB association (via its conn).
func (ueConn *UeConn) SendNGAP(ctx context.Context, msgType NGAPProcedure, pkt []byte) {
	amfInstance, conn, err := ueConn.sendTarget()
	if err != nil {
		ueConn.Log(ctx).Error("failed to resolve NGAP send target", zap.String("procedure", string(msgType)), zap.Error(err))
		return
	}

	// The send failure, if any, is logged at the chokepoint.
	_ = amfInstance.SendToRadio(ctx, conn, msgType, pkt)
}

// downlinkNASTransportBytes builds a Downlink NAS Transport PDU carrying nas for
// the given NGAP identities (TS 38.413 §9.2.5.2).
func downlinkNASTransportBytes(amfID ngap.AMFUENGAPID, ranID ngap.RANUENGAPID, nas []byte, ceModeB *ngap.CEmodeBrestricted) ([]byte, error) {
	msg := &ngap.DownlinkNASTransport{
		AMFUENGAPID:       amfID,
		RANUENGAPID:       ranID,
		NASPDU:            ngap.NASPDU(nas),
		CEmodeBrestricted: ceModeB,
	}

	return msg.Marshal()
}

func (ueConn *UeConn) SendPlainNAS(ctx context.Context, plain []byte) error {
	metrics.NASMessage5G(metrics.DirectionOutbound, plain)

	return ueConn.SendDownlinkNASTransport(ctx, plain)
}

func (ueConn *UeConn) SendDownlinkNASTransport(ctx context.Context, nasPdu []byte) error {
	amfInstance, conn, err := ueConn.sendTarget()
	if err != nil {
		return err
	}

	pkt, err := downlinkNASTransportBytes(ngap.AMFUENGAPID(ueConn.AmfUeNgapID), ngap.RANUENGAPID(ueConn.RanUeNgapID()), nasPdu, ceModeBOf(ueConn))
	if err != nil {
		return err
	}

	return amfInstance.SendToRadio(ctx, conn, NGAPProcedureDownlinkNASTransport, pkt)
}

func downlinkUEAssociatedNRPPaTransportBytes(amfID ngap.AMFUENGAPID, ranID ngap.RANUENGAPID, routingID int64, nrppaPdu []byte) ([]byte, error) {
	msg := &ngap.DownlinkUEAssociatedNRPPaTransport{
		AMFUENGAPID: amfID,
		RANUENGAPID: ranID,
		RoutingID: ngap.RoutingID{
			byte(routingID >> 24), byte(routingID >> 16), byte(routingID >> 8), byte(routingID),
		},
		NRPPaPDU: ngap.NRPPaPDU(nrppaPdu),
	}

	return msg.Marshal()
}

func (ueConn *UeConn) SendDownlinkNRPPaTransport(ctx context.Context, routingID int64, nrppaPdu []byte) error {
	amfInstance, conn, err := ueConn.sendTarget()
	if err != nil {
		return err
	}

	pkt, err := downlinkUEAssociatedNRPPaTransportBytes(ngap.AMFUENGAPID(ueConn.AmfUeNgapID), ngap.RANUENGAPID(ueConn.RanUeNgapID()), routingID, nrppaPdu)
	if err != nil {
		return fmt.Errorf("build downlink NRPPa transport: %w", err)
	}

	if ue := ueConn.UeContext(); ue != nil {
		ue.RecordNRPPaRoutingID(routingID)
	}

	return amfInstance.SendToRadio(ctx, conn, NGAPProcedureDownlinkNRPPaTransport, pkt)
}

func ueContextReleaseCommandBytes(amfID ngap.AMFUENGAPID, ranID ngap.RANUENGAPID, cause ngap.Cause) ([]byte, error) {
	msg := &ngap.UEContextReleaseCommand{
		UENGAPIDs: ueNGAPIDs(amfID, ranID),
		Cause:     &cause,
	}

	return msg.Marshal()
}

func (ueConn *UeConn) SendUEContextReleaseCommand(ctx context.Context, cause ngap.Cause) {
	amfInstance, conn, err := ueConn.sendTarget()
	if err != nil {
		ueConn.Log(ctx).Error("failed to resolve send target for UE Context Release Command", zap.Error(err))
		return
	}

	// Idempotent: a release already in flight for this RAN UE (an eNB-initiated release
	// racing a NAS-guard timeout, or two handover-abort paths) must not send a second
	// UE Context Release Command.
	if !amfInstance.claimRelease(ueConn) {
		ueConn.Log(ctx).Debug("UE Context Release already in progress; suppressing duplicate")
		return
	}

	ueConn.sendClaimedRelease(ctx, amfInstance, conn, cause)
}

func (ueConn *UeConn) ReleaseWithAction(ctx context.Context, action RelAction, cause ngap.Cause) bool {
	amfInstance, conn, err := ueConn.sendTarget()
	if err != nil {
		ueConn.Log(ctx).Error("failed to resolve send target for UE Context Release Command", zap.Error(err))
		return false
	}

	if !amfInstance.claimReleaseWithAction(ueConn, action) {
		ueConn.Log(ctx).Debug("UE Context Release already in progress; leaving it in place")
		return false
	}

	ueConn.sendClaimedRelease(ctx, amfInstance, conn, cause)

	return true
}

func (ueConn *UeConn) sendClaimedRelease(ctx context.Context, amfInstance *AMF, conn NGAPWriter, cause ngap.Cause) {
	ueConn.releaseCause.Store(&cause)

	pkt, err := ueContextReleaseCommandBytes(ngap.AMFUENGAPID(ueConn.AmfUeNgapID), ngap.RANUENGAPID(ueConn.RanUeNgapID()), cause)
	if err != nil {
		// The command cannot be sent, so no Release Complete will arrive; release
		// locally now to avoid leaking the UeConn and its claim.
		ueConn.Log(ctx).Error("failed to build UE Context Release Command", zap.Error(err))
		go amfInstance.ReleaseUeConn(context.WithoutCancel(ctx), ueConn)

		return
	}

	if err := amfInstance.SendToRadio(ctx, conn, NGAPProcedureUEContextReleaseCommand, pkt); err != nil {
		// The chokepoint logs the send failure; release locally so the UeConn cannot leak.
		go amfInstance.ReleaseUeConn(context.WithoutCancel(ctx), ueConn)

		return
	}

	link := trace.SpanContextFromContext(ctx)

	ueConn.releaseGuard.Arm(releaseGuardTimeout, 0, nil, func() {
		if !ueConn.releaseCompleted.CompareAndSwap(false, true) {
			return
		}

		guardCtx, span := guardSpan(link, "amf/release_guard_expire", "UE Context Release", 0)
		defer span.End()

		amfInstance.ReleaseUeConn(guardCtx, ueConn)
	})
}

func PDUSessionSetupItemSUReq(pduSessionID uint8, snssai *models.Snssai, nasPDU, transfer []byte) (ngap.PDUSessionResourceSetupItemSUReq, error) {
	if snssai == nil {
		return ngap.PDUSessionResourceSetupItemSUReq{}, fmt.Errorf("S-NSSAI is required")
	}

	s, err := util.SNSSAIToNGAP(*snssai)
	if err != nil {
		return ngap.PDUSessionResourceSetupItemSUReq{}, fmt.Errorf("could not convert S-NSSAI: %w", err)
	}

	item := ngap.PDUSessionResourceSetupItemSUReq{
		PDUSessionID: ngap.PDUSessionID(pduSessionID),
		SNSSAI:       s,
		Transfer:     ngap.TransferContainer(transfer),
	}

	if nasPDU != nil {
		item.NASPDU = ngap.Ptr(ngap.NASPDU(nasPDU))
	}

	return item, nil
}

// pduSessionResourceSetupBytes builds a PDU SESSION RESOURCE SETUP REQUEST
// (TS 38.413 §9.2.1.1).
func pduSessionResourceSetupBytes(amfID ngap.AMFUENGAPID, ranID ngap.RANUENGAPID, ambrUp, ambrDown models.BitRate, nasPdu []byte, sessions ngap.PDUSessionResourceSetupListSUReq) ([]byte, error) {
	msg := &ngap.PDUSessionResourceSetupRequest{
		AMFUENGAPID:             amfID,
		RANUENGAPID:             ranID,
		PDUSessionResourceSetup: sessions,
		UEAggregateMaximumBitRate: &ngap.UEAggregateMaximumBitRate{
			DL: ngap.BitRate(ambrDown.Bps()),
			UL: ngap.BitRate(ambrUp.Bps()),
		},
	}

	if nasPdu != nil {
		msg.NASPDU = ngap.Ptr(ngap.NASPDU(nasPdu))
	}

	return msg.Marshal()
}

func (ueConn *UeConn) SendPDUSessionResourceSetupRequest(ctx context.Context, ambrUp models.BitRate, ambrDown models.BitRate, nasPdu []byte, list ngap.PDUSessionResourceSetupListSUReq) error {
	if !ueConn.RANHoldsUEContext() {
		return errNoRANUEContext
	}

	amfInstance, conn, err := ueConn.sendTarget()
	if err != nil {
		return err
	}

	pkt, err := pduSessionResourceSetupBytes(ngap.AMFUENGAPID(ueConn.AmfUeNgapID), ngap.RANUENGAPID(ueConn.RanUeNgapID()), ambrUp, ambrDown, nasPdu, list)
	if err != nil {
		return err
	}

	ueConn.holdUEAMBR(ambrUp, ambrDown)

	return amfInstance.SendToRadio(ctx, conn, NGAPProcedurePDUSessionResourceSetupRequest, pkt)
}

func pduSessionResourceReleaseBytes(amfID ngap.AMFUENGAPID, ranID ngap.RANUENGAPID, nasPdu []byte, sessions ngap.PDUSessionResourceToReleaseListRelCmd) ([]byte, error) {
	msg := &ngap.PDUSessionResourceReleaseCommand{
		AMFUENGAPID:               amfID,
		RANUENGAPID:               ranID,
		PDUSessionResourceRelease: sessions,
	}

	if nasPdu != nil {
		msg.NASPDU = ngap.Ptr(ngap.NASPDU(nasPdu))
	}

	return msg.Marshal()
}

func (ueConn *UeConn) SendPDUSessionResourceReleaseCommand(ctx context.Context, nasPdu []byte, list ngap.PDUSessionResourceToReleaseListRelCmd) error {
	if !ueConn.RANHoldsUEContext() {
		return errNoRANUEContext
	}

	amfInstance, conn, err := ueConn.sendTarget()
	if err != nil {
		return err
	}

	pkt, err := pduSessionResourceReleaseBytes(ngap.AMFUENGAPID(ueConn.AmfUeNgapID), ngap.RANUENGAPID(ueConn.RanUeNgapID()), nasPdu, list)
	if err != nil {
		return err
	}

	return amfInstance.SendToRadio(ctx, conn, NGAPProcedurePDUSessionResourceReleaseCommand, pkt)
}

func PDUSessionSetupItem(pduSessionID uint8, snssai *models.Snssai, nasPDU, transfer []byte) (ngap.PDUSessionResourceSetupItemCxtReq, error) {
	if snssai == nil {
		return ngap.PDUSessionResourceSetupItemCxtReq{}, fmt.Errorf("S-NSSAI is required")
	}

	s, err := util.SNSSAIToNGAP(*snssai)
	if err != nil {
		return ngap.PDUSessionResourceSetupItemCxtReq{}, fmt.Errorf("could not convert S-NSSAI: %w", err)
	}

	item := ngap.PDUSessionResourceSetupItemCxtReq{
		PDUSessionID: ngap.PDUSessionID(pduSessionID),
		SNSSAI:       s,
		Transfer:     ngap.TransferContainer(transfer),
	}

	if nasPDU != nil {
		item.NASPDU = ngap.Ptr(ngap.NASPDU(nasPDU))
	}

	return item, nil
}

// initialContextSetupBytes builds an INITIAL CONTEXT SETUP REQUEST
// (TS 38.413 §9.2.2.1).
func initialContextSetupBytes(
	amfID ngap.AMFUENGAPID,
	ranID ngap.RANUENGAPID,
	ambrUp, ambrDown models.BitRate,
	allowedNssai []models.Snssai,
	kgnb []byte,
	ueRadioCapability []byte,
	ueRadioCapabilityForPaging *models.UERadioCapabilityForPaging,
	ueSecurityCapability *fgs.UESecurityCapability,
	nasPdu []byte,
	sessions ngap.PDUSessionResourceSetupListCxtReq,
	supportedGUAMI *models.Guami,
	ceModeB *ngap.CEmodeBrestricted,
) ([]byte, error) {
	if ueSecurityCapability == nil {
		return nil, fmt.Errorf("UE security capability is required")
	}

	if supportedGUAMI == nil || supportedGUAMI.PlmnID == nil {
		return nil, fmt.Errorf("GUAMI is required")
	}

	guami, err := util.GUAMIToNGAP(*supportedGUAMI)
	if err != nil {
		return nil, fmt.Errorf("could not convert GUAMI: %w", err)
	}

	allowed, err := util.AllowedNSSAIToNGAP(allowedNssai)
	if err != nil {
		return nil, err
	}

	if len(kgnb) != 32 {
		return nil, fmt.Errorf("K_gNB is %d octets, want 32", len(kgnb))
	}

	msg := &ngap.InitialContextSetupRequest{
		AMFUENGAPID:            amfID,
		RANUENGAPID:            ranID,
		GUAMI:                  guami,
		AllowedNSSAI:           allowed,
		UESecurityCapabilities: util.SecurityCapabilitiesToNGAP(ueSecurityCapability),
		UERadioCapability:      ngap.UERadioCapability(ueRadioCapability),
		CEmodeBrestricted:      ceModeB,
	}

	copy(msg.SecurityKey[:], kgnb)

	// §9.2.2.1 makes the UE Aggregate Maximum Bit Rate conditional on the PDU
	// session list, so the two travel together.
	if len(sessions) > 0 {
		msg.PDUSessionResourceSetup = sessions
		msg.UEAggregateMaximumBitRate = &ngap.UEAggregateMaximumBitRate{
			DL: ngap.BitRate(ambrDown.Bps()),
			UL: ngap.BitRate(ambrUp.Bps()),
		}
	}

	if nasPdu != nil {
		msg.NASPDU = ngap.Ptr(ngap.NASPDU(nasPdu))
	}

	msg.UERadioCapabilityForPaging = util.RadioCapabilityForPagingToNGAP(ueRadioCapabilityForPaging)

	return msg.Marshal()
}

func (ueConn *UeConn) SendInitialContextSetup(
	ctx context.Context,
	ambrUp models.BitRate,
	ambrDown models.BitRate,
	allowedNssai []models.Snssai,
	ueRadioCapability []byte,
	ueRadioCapabilityForPaging *models.UERadioCapabilityForPaging,
	ueSecurityCapability *fgs.UESecurityCapability,
	nasPdu []byte,
	sessions ngap.PDUSessionResourceSetupListCxtReq,
	supportedGUAMI *models.Guami,
) error {
	amfInstance, conn, err := ueConn.sendTarget()
	if err != nil {
		return err
	}

	ue := ueConn.UeContext()
	if ue == nil {
		return fmt.Errorf("no UE context on the connection")
	}

	kgnb, err := ue.DeriveInitialKgNB(ueConn)
	if err != nil {
		return err
	}

	pkt, err := initialContextSetupBytes(
		ngap.AMFUENGAPID(ueConn.AmfUeNgapID),
		ngap.RANUENGAPID(ueConn.RanUeNgapID()),
		ambrUp,
		ambrDown,
		allowedNssai,
		kgnb[:],
		ueRadioCapability,
		ueRadioCapabilityForPaging,
		ueSecurityCapability,
		nasPdu,
		sessions,
		supportedGUAMI,
		ue.CEModeBRestricted(),
	)
	if err != nil {
		return err
	}

	if len(sessions) > 0 {
		ueConn.holdUEAMBR(ambrUp, ambrDown)
	}

	if err := amfInstance.SendToRadio(ctx, conn, NGAPProcedureInitialContextSetupRequest, pkt); err != nil {
		return err
	}

	ueConn.superviseICS(ctx)

	return nil
}

// pduSessionResourceModifyBytes builds a PDU SESSION RESOURCE MODIFY REQUEST
// (TS 38.413 §9.2.1.5).
func pduSessionResourceModifyBytes(amfID ngap.AMFUENGAPID, ranID ngap.RANUENGAPID, sessions ngap.PDUSessionResourceModifyListModReq) ([]byte, error) {
	msg := &ngap.PDUSessionResourceModifyRequest{
		AMFUENGAPID:              amfID,
		RANUENGAPID:              ranID,
		PDUSessionResourceModify: sessions,
	}

	return msg.Marshal()
}

func (ueConn *UeConn) SendPDUSessionResourceModifyRequest(
	ctx context.Context,
	pduSessionResourceModifyList ngap.PDUSessionResourceModifyListModReq,
) error {
	if !ueConn.RANHoldsUEContext() {
		return errNoRANUEContext
	}

	amfInstance, conn, err := ueConn.sendTarget()
	if err != nil {
		return err
	}

	pkt, err := pduSessionResourceModifyBytes(
		ngap.AMFUENGAPID(ueConn.AmfUeNgapID),
		ngap.RANUENGAPID(ueConn.RanUeNgapID()),
		pduSessionResourceModifyList,
	)
	if err != nil {
		return err
	}

	return amfInstance.SendToRadio(ctx, conn, NGAPProcedurePDUSessionResourceModifyRequest, pkt)
}

// handoverPreparationFailureBytes builds a Handover Preparation Failure for the
// given NGAP identities (TS 38.413 §9.2.3.3).
func handoverPreparationFailureBytes(amfID ngap.AMFUENGAPID, ranID ngap.RANUENGAPID, cause ngap.Cause, diagnostics *ngap.CriticalityDiagnostics, targetFailure ngap.TargettoSourceFailureTransparentContainer) ([]byte, error) {
	msg := &ngap.HandoverPreparationFailure{
		AMFUENGAPID:            &amfID,
		RANUENGAPID:            &ranID,
		Cause:                  &cause,
		CriticalityDiagnostics: diagnostics,
		TargettoSourceFailureTransparentContainer: targetFailure,
	}

	return msg.Marshal()
}

// targetFailure is the container the handover target supplied in HANDOVER
// FAILURE, which §8.4.1.3 has the AMF pass on to the source NG-RAN node; it is
// nil where preparation failed before any target answered.
func (ueConn *UeConn) SendHandoverPreparationFailure(ctx context.Context, cause ngap.Cause, criticalityDiagnostics *ngap.CriticalityDiagnostics, targetFailure ngap.TargettoSourceFailureTransparentContainer) {
	pkt, err := handoverPreparationFailureBytes(ngap.AMFUENGAPID(ueConn.AmfUeNgapID), ngap.RANUENGAPID(ueConn.RanUeNgapID()), cause, criticalityDiagnostics, targetFailure)
	if err != nil {
		ueConn.Log(ctx).Error("failed to build Handover Preparation Failure", zap.Error(err))
		return
	}

	ueConn.SendNGAP(ctx, NGAPProcedureHandoverPreparationFailure, pkt)
}

// handoverCancelAcknowledgeBytes builds a Handover Cancel Acknowledge for the
// given NGAP identities (TS 38.413 §9.2.3.12).
func handoverCancelAcknowledgeBytes(amfID ngap.AMFUENGAPID, ranID ngap.RANUENGAPID) ([]byte, error) {
	msg := &ngap.HandoverCancelAcknowledge{
		AMFUENGAPID: &amfID,
		RANUENGAPID: &ranID,
	}

	return msg.Marshal()
}

func (ueConn *UeConn) SendHandoverCancelAcknowledge(ctx context.Context) {
	pkt, err := handoverCancelAcknowledgeBytes(ngap.AMFUENGAPID(ueConn.AmfUeNgapID), ngap.RANUENGAPID(ueConn.RanUeNgapID()))
	if err != nil {
		ueConn.Log(ctx).Error("failed to build Handover Cancel Acknowledge", zap.Error(err))
		return
	}

	ueConn.SendNGAP(ctx, NGAPProcedureHandoverCancelAcknowledge, pkt)
}

// PDUSessionSetupItemHOReq builds one item for a HANDOVER REQUEST
// (TS 38.413 §9.2.3.4). The transfer is the SMF's, carried opaquely.
func PDUSessionSetupItemHOReq(pduSessionID uint8, snssai *models.Snssai, transfer []byte) (ngap.PDUSessionResourceSetupItemHOReq, error) {
	if snssai == nil {
		return ngap.PDUSessionResourceSetupItemHOReq{}, fmt.Errorf("S-NSSAI is required")
	}

	s, err := util.SNSSAIToNGAP(*snssai)
	if err != nil {
		return ngap.PDUSessionResourceSetupItemHOReq{}, fmt.Errorf("could not convert S-NSSAI: %w", err)
	}

	return ngap.PDUSessionResourceSetupItemHOReq{
		PDUSessionID: ngap.PDUSessionID(pduSessionID),
		SNSSAI:       s,
		Transfer:     ngap.TransferContainer(transfer),
	}, nil
}

// handoverRequestBytes builds a HANDOVER REQUEST (TS 38.413 §9.2.3.4). The
// {NH, NCC} pair is the AS key chain the target derives its keys from; it is
// staged at preparation and committed only when the UE arrives (TS 33.501).
type HandoverRequestOpts struct {
	CEModeBRestricted    *ngap.CEmodeBrestricted
	HandoverType         ngap.HandoverType
	UplinkAmbr           models.BitRate
	DownlinkAmbr         models.BitRate
	UESecurityCapability *fgs.UESecurityCapability
	NCC                  uint8
	NH                   []byte
	Cause                ngap.Cause
	Sessions             ngap.PDUSessionResourceSetupListHOReq
	SourceToTarget       ngap.SourceToTargetTransparentContainer
	SnssaiList           []models.Snssai
	GUAMI                *models.Guami
	NASC                 []byte
	NewSecurityContext   bool
	ServingPLMN          *models.PlmnID
}

func handoverRequestBytes(amfID ngap.AMFUENGAPID, opts HandoverRequestOpts, allowedNSSAI ngap.AllowedNSSAI, guami ngap.GUAMI, traceActivation *ngap.TraceActivation) ([]byte, error) {
	var nextHop ngap.SecurityKey

	if len(opts.NH) != len(nextHop) {
		return nil, fmt.Errorf("next hop is %d octets, want %d", len(opts.NH), len(nextHop))
	}

	copy(nextHop[:], opts.NH)

	msg := &ngap.HandoverRequest{
		AMFUENGAPID:  amfID,
		HandoverType: opts.HandoverType,
		Cause:        &opts.Cause,
		UEAggregateMaximumBitRate: ngap.UEAggregateMaximumBitRate{
			DL: ngap.BitRate(opts.DownlinkAmbr.Bps()),
			UL: ngap.BitRate(opts.UplinkAmbr.Bps()),
		},
		UESecurityCapabilities:             util.SecurityCapabilitiesToNGAP(opts.UESecurityCapability),
		SecurityContext:                    ngap.SecurityContext{NextHopChainingCount: opts.NCC, NextHopNH: nextHop},
		NASC:                               opts.NASC,
		PDUSessionResourceSetupListHOReq:   opts.Sessions,
		AllowedNSSAI:                       allowedNSSAI,
		TraceActivation:                    traceActivation,
		SourceToTargetTransparentContainer: opts.SourceToTarget,
		CEmodeBrestricted:                  opts.CEModeBRestricted,
		GUAMI:                              guami,
	}

	if opts.NewSecurityContext {
		msg.NewSecurityContextInd = ngap.Ptr(ngap.NewSecurityContextIndTrue)
	}

	if opts.ServingPLMN != nil {
		plmn, err := util.PLMNToNGAP(*opts.ServingPLMN)
		if err != nil {
			return nil, fmt.Errorf("could not convert the serving PLMN: %w", err)
		}

		msg.MobilityRestrictionList = &ngap.MobilityRestrictionList{ServingPLMN: plmn}
	}

	return msg.Marshal()
}

func (ueConn *UeConn) SendHandoverRequest(ctx context.Context, opts HandoverRequestOpts) error {
	amfInstance, conn, err := ueConn.sendTarget()
	if err != nil {
		return err
	}

	if opts.GUAMI == nil {
		return fmt.Errorf("no GUAMI to name this AMF with")
	}

	guami, err := util.GUAMIToNGAP(*opts.GUAMI)
	if err != nil {
		return fmt.Errorf("could not convert GUAMI: %w", err)
	}

	allowed, err := util.AllowedNSSAIToNGAP(opts.SnssaiList)
	if err != nil {
		return fmt.Errorf("could not convert Allowed NSSAI: %w", err)
	}

	traceActivation, err := ueConn.handoverTraceActivation()
	if err != nil {
		ueConn.Log(ctx).Warn("could not build Trace Activation for the Handover Request", zap.Error(err))
	}

	pkt, err := handoverRequestBytes(ngap.AMFUENGAPID(ueConn.AmfUeNgapID), opts, allowed, guami, traceActivation)
	if err != nil {
		return err
	}

	ueConn.holdUEAMBR(opts.UplinkAmbr, opts.DownlinkAmbr)

	return amfInstance.SendToRadio(ctx, conn, NGAPProcedureHandoverRequest, pkt)
}

// handoverCommandBytes builds a HANDOVER COMMAND (TS 38.413 §9.2.3.2).
func handoverCommandBytes(
	amfID ngap.AMFUENGAPID,
	ranID ngap.RANUENGAPID,
	handoverType ngap.HandoverType,
	admitted ngap.PDUSessionResourceHandoverList,
	toRelease ngap.PDUSessionResourceToReleaseListHOCmd,
	targetToSource ngap.TargetToSourceTransparentContainer,
	nasSecurityParameters ngap.NASSecurityParametersFromNGRAN,
) ([]byte, error) {
	msg := &ngap.HandoverCommand{
		AMFUENGAPID:                        amfID,
		RANUENGAPID:                        ranID,
		HandoverType:                       handoverType,
		NASSecurityParametersFromNGRAN:     nasSecurityParameters,
		PDUSessionResourceHandoverList:     admitted,
		PDUSessionResourceToReleaseList:    toRelease,
		TargetToSourceTransparentContainer: targetToSource,
	}

	return msg.Marshal()
}

func (ueConn *UeConn) SendHandoverCommand(
	ctx context.Context,
	admitted ngap.PDUSessionResourceHandoverList,
	toRelease ngap.PDUSessionResourceToReleaseListHOCmd,
	targetToSource ngap.TargetToSourceTransparentContainer,
) {
	pkt, err := handoverCommandBytes(
		ngap.AMFUENGAPID(ueConn.AmfUeNgapID), ngap.RANUENGAPID(ueConn.RanUeNgapID()),
		ueConn.HandOverType, admitted, toRelease, targetToSource, nil,
	)
	if err != nil {
		ueConn.Log(ctx).Error("failed to build Handover Command", zap.Error(err))
		return
	}

	ueConn.SendNGAP(ctx, NGAPProcedureHandoverCommand, pkt)
}

func (ueConn *UeConn) SendHandoverCommandToEPS(
	ctx context.Context,
	toRelease ngap.PDUSessionResourceToReleaseListHOCmd,
	targetToSource ngap.TargetToSourceTransparentContainer,
	nasSecurityParameters ngap.NASSecurityParametersFromNGRAN,
) {
	pkt, err := handoverCommandBytes(
		ngap.AMFUENGAPID(ueConn.AmfUeNgapID), ngap.RANUENGAPID(ueConn.RanUeNgapID()),
		ngap.HandoverTypeFiveGSToEPS, nil, toRelease, targetToSource, nasSecurityParameters,
	)
	if err != nil {
		ueConn.Log(ctx).Error("failed to build Handover Command to EPS", zap.Error(err))
		return
	}

	ueConn.SendNGAP(ctx, NGAPProcedureHandoverCommand, pkt)
}

func ReportProtectFailure(ctx context.Context, ue *UeContext, what string, err error) {
	log := logger.From(ctx, logger.AmfLog)

	if !errors.Is(err, nas.ErrCountExhausted) {
		log.Error("failed to build "+what, zap.Error(err))
		return
	}

	log.Error("downlink NAS COUNT exhausted, releasing the connection",
		zap.String("procedure", what), zap.Error(err))

	if conn := ue.Conn(); conn != nil {
		conn.SendUEContextReleaseCommand(ctx, ngap.CauseNASNormalRelease.Cause())
	}
}

// downlinkRANStatusTransferBytes builds a DOWNLINK RAN STATUS TRANSFER
// (TS 38.413 §9.2.3.14).
func downlinkRANStatusTransferBytes(amfID ngap.AMFUENGAPID, ranID ngap.RANUENGAPID, container ngap.StatusTransferContainer) ([]byte, error) {
	msg := &ngap.DownlinkRANStatusTransfer{
		AMFUENGAPID: amfID,
		RANUENGAPID: ranID,
		Container:   container,
	}

	return msg.Marshal()
}

// SendDownlinkRANStatusTransfer relays the source node's PDCP SN/HFN status to
// the handover target. The container is opaque to the AMF (TS 38.413 §9.3.1.108).
func (ueConn *UeConn) SendDownlinkRANStatusTransfer(ctx context.Context, container ngap.StatusTransferContainer) {
	pkt, err := downlinkRANStatusTransferBytes(ngap.AMFUENGAPID(ueConn.AmfUeNgapID), ngap.RANUENGAPID(ueConn.RanUeNgapID()), container)
	if err != nil {
		ueConn.Log(ctx).Error("failed to build Downlink RAN Status Transfer", zap.Error(err))
		return
	}

	ueConn.SendNGAP(ctx, NGAPProcedureDownlinkRANStatusTransfer, pkt)
}

// pathSwitchRequestAcknowledgeBytes builds a PATH SWITCH REQUEST ACKNOWLEDGE
// (TS 38.413 §9.2.3.9). The {NH, NCC} pair is the AS key chain the target
// derives its next keys from (TS 33.501 §6.9.5).
func pathSwitchRequestAcknowledgeBytes(
	amfID ngap.AMFUENGAPID,
	ranID ngap.RANUENGAPID,
	ueSecurityCapability *fgs.UESecurityCapability,
	ncc uint8,
	nh []byte,
	switched ngap.PDUSessionResourceSwitchedList,
	released ngap.PDUSessionResourceReleasedListPSAck,
	allowedNSSAI ngap.AllowedNSSAI,
	ceModeB *ngap.CEmodeBrestricted,
) ([]byte, error) {
	var nextHop ngap.SecurityKey

	if len(nh) != len(nextHop) {
		return nil, fmt.Errorf("next hop is %d octets, want %d", len(nh), len(nextHop))
	}

	copy(nextHop[:], nh)

	msg := &ngap.PathSwitchRequestAcknowledge{
		AMFUENGAPID:                    &amfID,
		RANUENGAPID:                    &ranID,
		SecurityContext:                ngap.SecurityContext{NextHopChainingCount: ncc, NextHopNH: nextHop},
		PDUSessionResourceSwitchedList: switched,
		PDUSessionResourceReleased:     released,
		AllowedNSSAI:                   allowedNSSAI,
		CEmodeBrestricted:              ceModeB,
	}

	if ueSecurityCapability != nil {
		msg.UESecurityCapabilities = ngap.Ptr(util.SecurityCapabilitiesToNGAP(ueSecurityCapability))
	}

	return msg.Marshal()
}

func (ueConn *UeConn) SendPathSwitchRequestAcknowledge(
	ctx context.Context,
	ueSecurityCapability *fgs.UESecurityCapability,
	ncc uint8,
	nh []byte,
	switched ngap.PDUSessionResourceSwitchedList,
	released ngap.PDUSessionResourceReleasedListPSAck,
	snssaiList []models.Snssai,
) {
	allowed, err := util.AllowedNSSAIToNGAP(snssaiList)
	if err != nil {
		ueConn.Log(ctx).Error("could not convert Allowed NSSAI", zap.Error(err))
		return
	}

	pkt, err := pathSwitchRequestAcknowledgeBytes(
		ngap.AMFUENGAPID(ueConn.AmfUeNgapID), ngap.RANUENGAPID(ueConn.RanUeNgapID()),
		ueSecurityCapability, ncc, nh, switched, released, allowed, ceModeBOf(ueConn),
	)
	if err != nil {
		ueConn.Log(ctx).Error("failed to build Path Switch Request Acknowledge", zap.Error(err))
		return
	}

	ueConn.SendNGAP(ctx, NGAPProcedurePathSwitchRequestAcknowledge, pkt)
}

// locationReportingControlBytes builds a LOCATION REPORTING CONTROL
// (TS 38.413 §9.2.11.1).
func locationReportingControlBytes(amfID ngap.AMFUENGAPID, ranID ngap.RANUENGAPID, eventType ngap.EventType) ([]byte, error) {
	msg := &ngap.LocationReportingControl{
		AMFUENGAPID: amfID,
		RANUENGAPID: ranID,
		LocationReportingRequestType: &ngap.LocationReportingRequestType{
			EventType:  eventType,
			ReportArea: ngap.ReportAreaCell,
		},
	}

	return msg.Marshal()
}

// SendLocationReportingControl asks the NG-RAN node to start, change or stop
// reporting this UE's location (TS 38.413 §8.12.1).
func (ueConn *UeConn) SendLocationReportingControl(ctx context.Context, eventType ngap.EventType) error {
	pkt, err := locationReportingControlBytes(ngap.AMFUENGAPID(ueConn.AmfUeNgapID), ngap.RANUENGAPID(ueConn.RanUeNgapID()), eventType)
	if err != nil {
		return fmt.Errorf("build LocationReportingControl: %w", err)
	}

	ueConn.SendNGAP(ctx, NGAPProcedureLocationReportingControl, pkt)

	return nil
}

func ueNGAPIDs(amfID ngap.AMFUENGAPID, ranID ngap.RANUENGAPID) ngap.UENGAPIDs {
	if ranID == ngap.RANUENGAPID(models.RanUeNgapIDUnspecified) {
		return ngap.UENGAPIDs{AMFUENGAPID: &amfID}
	}

	return ngap.UENGAPIDs{UENGAPIDPair: &ngap.UENGAPIDPair{AMFUENGAPID: amfID, RANUENGAPID: ranID}}
}

func ceModeBOf(ueConn *UeConn) *ngap.CEmodeBrestricted {
	if ue := ueConn.UeContext(); ue != nil {
		return ue.CEModeBRestricted()
	}

	return nil
}
