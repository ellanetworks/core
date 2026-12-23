// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"context"
	"fmt"
	"strconv"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/amf/procedure"
	"github.com/ellanetworks/core/internal/amf/util"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/ngap"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// SendPaging pages an idle UE and arms its paging-supervision timer. The timer is
// per-UE and persistent (T3513, TS 24.501 §5.6.2): paging targets a UE with no NAS
// connection, so the timer cannot live on the connection object.
func (amf *AMF) SendPaging(ctx context.Context, ue *UeContext, ngapBuf []byte) error {
	if ue == nil {
		return fmt.Errorf("amf ue is nil")
	}

	tmsi := ue.Tmsi()
	logger.From(ctx, logger.AmfLog).Info("Paging", logger.SUPI(ue.Supi().String()), zap.Uint32("5g_tmsi", tmsi.Uint32()))

	amf.pageRadios(ctx, ue, ngapBuf)
	amf.armPaging(ctx, ue, ngapBuf)

	return nil
}

// pageRadios sends the paging PDU to every radio whose supported TAIs intersect
// the UE's registration area.
func (amf *AMF) pageRadios(ctx context.Context, ue *UeContext, ngapBuf []byte) {
	taiList := ue.RegistrationArea()
	ctx = withPagedUE(ctx, ue)

	for _, ran := range amf.ConnectedRadios() {
		for _, item := range ran.SupportedTAIList() {
			if InTaiList(item.Tai, taiList) {
				if err := amf.SendToRadio(ctx, ran.Conn, NGAPProcedurePaging, ngapBuf); err != nil {
					// The send failure is logged at the chokepoint.
					continue
				}

				break
			}
		}
	}
}

// armPaging starts the paging-supervision guard for a UE just paged: retransmit Paging on
// each interval up to a bound, then abandon (T3513, TS 24.501 §5.6.2). Check-and-arm under
// the UE lock so a second downlink trigger cannot reset an in-flight supervision. No-op when
// T3513 is disabled.
func (amf *AMF) armPaging(ctx context.Context, ue *UeContext, ngapBuf []byte) {
	ue.paging.mu.Lock()
	defer ue.paging.mu.Unlock()

	if ue.paging.guard.Active() || ue.paging.state != PagingAttempting || ue.Conn() != nil {
		return
	}

	link := trace.SpanContextFromContext(ctx)
	pagingAttempt := ue.paging.attempt

	ue.paging.guard.ArmWith(amf.pagingCfgFor(ue),
		func(attempt int32) { amf.retransmitPaging(link, ue, ngapBuf, attempt) },
		func() { amf.abandonPaging(link, ue, pagingAttempt) })
}

// retransmitPaging resends the Paging each guard interval (T3513, TS 24.501 §5.6.2), or
// stops the guard once the UE has answered by re-establishing its connection.
func (amf *AMF) retransmitPaging(link trace.SpanContext, ue *UeContext, ngapBuf []byte, attempt int32) {
	if ue.Conn() != nil {
		ue.paging.guard.Stop()
		return
	}

	ctx, span := guardSpan(link, "amf/paging_retransmit", "T3513 (Paging)", attempt)
	defer span.End()

	logger.From(ctx, logger.AmfLog).Info("paging unanswered, retransmitting", logger.SUPI(ue.Supi().String()), zap.Int32("attempt", attempt))
	amf.pageRadios(ctx, ue, ngapBuf)
}

// abandonPaging suppresses the anchor's downlink data notification so further
// downlink packets do not re-page an unreachable UE (TS 23.502 §4.2.3.3).
func (amf *AMF) abandonPaging(link trace.SpanContext, ue *UeContext, attempt uint64) {
	ctx, span := guardSpan(link, "amf/paging_abandon", "T3513 (Paging)", 0)
	defer span.End()

	// TS 23.502 4.2.3.3 step 3b: the SMF reissues the N2 payload once the UE is reachable.
	dropped, abandoned := ue.PagingUnanswered(ctx, attempt, models.N1N2UENotResponding)
	if abandoned {
		ue.controlPlaneDownlink.take()
	}

	if abandoned && dropped.SignallingOnly() && dropped.Req.N1Class == models.N1ClassSM && dropped.Req.PduSessionID != 0 && amf.Session != nil {
		if err := amf.Session.HandleN1N2TransferFailure(ctx, ue.Supi(), dropped.Req.PduSessionID, models.N1N2UENotResponding); err != nil {
			logger.From(ctx, logger.AmfLog).Warn("failed to discard control plane data after paging failure",
				logger.SUPI(ue.Supi().String()), zap.Error(err))
		}

		return
	}

	if !abandoned || dropped.SignallingOnly() {
		return
	}

	logger.From(ctx, logger.AmfLog).Info("paging unanswered, abandoning procedure", logger.SUPI(ue.Supi().String()))

	if amf.Session == nil {
		return
	}

	supi := ue.Supi()

	for id := range ue.SmContextSnapshot() {
		if dropped != nil && !dropped.Req.Standalone() && dropped.Req.PduSessionID == id {
			continue
		}

		if err := amf.Session.HandleN1N2TransferFailure(ctx, supi, id, models.N1N2UENotResponding); err != nil {
			logger.From(ctx, logger.AmfLog).Warn("failed to suppress downlink notification after paging failure",
				logger.SUPI(supi.String()), zap.Error(err))
		}
	}
}

// pageIdleUE pages an idle UE and starts paging supervision (TS 23.502 §4.2.3.3). A
// non-nil req is buffered for delivery when the UE answers. Callers should guard
// first, via guardIdlePaging.
func (amf *AMF) pageIdleUE(ctx context.Context, ue *UeContext, req *MTRequest) (models.N1N2MessageTransferCause, error) {
	pkg, err := amf.pagingPDU(ctx, ue)
	if err != nil {
		return "", err
	}

	// Buffer immediately before the send: the UE may answer on another goroutine the
	// moment the Paging leaves the AMF.
	cause, err := ue.beginPaging(ctx, req)
	if err != nil {
		return "", err
	}

	if err := amf.SendPaging(ctx, ue, pkg); err != nil {
		ue.PagingAttemptFailed(ctx, req, models.N1N2FailureCauseUnspecified)

		return "", fmt.Errorf("send paging: %w", err)
	}

	return cause, nil
}

func (amf *AMF) pagingPDU(ctx context.Context, ue *UeContext) ([]byte, error) {
	if amf.DBInstance == nil {
		return nil, fmt.Errorf("AMF not configured with database, cannot page")
	}

	operatorInfo, err := amf.OperatorInfo(ctx)
	if err != nil {
		return nil, fmt.Errorf("get operator info: %w", err)
	}

	paging, err := amf.buildPaging(operatorInfo.Guami, ue)
	if err != nil {
		return nil, fmt.Errorf("build paging: %w", err)
	}

	pkg, err := paging.Marshal()
	if err != nil {
		return nil, fmt.Errorf("marshal paging: %w", err)
	}

	return pkg, nil
}

func (amf *AMF) holdUntilReleased(ctx context.Context, ue *UeContext, releasing *UeConn, req *MTRequest) (models.N1N2MessageTransferCause, error) {
	if err := guardPageable(ue); err != nil {
		return "", err
	}

	cause, err := ue.bufferMT(ctx, req, releasing)
	if err != nil {
		return "", err
	}

	releasing.Log(ctx).Info("downlink request held until the UE Context Release completes; the UE will be paged")

	return cause, nil
}

func (amf *AMF) pageHeldForRelease(ctx context.Context, ue *UeContext, released *UeConn) {
	if ue == nil {
		return
	}

	req := ue.takeHeldForRelease()
	if req == nil {
		return
	}

	if released.ReleaseAction() != UeContextN2NormalRelease || guardIdlePaging(ue) != nil {
		ue.controlPlaneDownlink.take()
		ue.PagingAttemptFailed(ctx, req, models.N1N2FailureCauseUnspecified)

		return
	}

	pkg, err := amf.pagingPDU(ctx, ue)
	if err != nil {
		logger.From(ctx, logger.AmfLog).Warn("could not page the UE for a downlink request held across its release",
			logger.SUPI(ue.Supi().String()), zap.Error(err))
		ue.controlPlaneDownlink.take()
		ue.PagingAttemptFailed(ctx, req, models.N1N2FailureCauseUnspecified)

		return
	}

	if err := amf.SendPaging(ctx, ue, pkg); err != nil {
		ue.controlPlaneDownlink.take()
		ue.PagingAttemptFailed(ctx, req, models.N1N2FailureCauseUnspecified)
	}
}

// guardIdlePaging rejects paging a UE that is already connected, mid-registration,
// mid-handover, or not registered.
func guardIdlePaging(ue *UeContext) error {
	if ue.Conn() != nil {
		return errUEConnected
	}

	if err := guardPageable(ue); err != nil {
		return err
	}

	if ue.Asleep() {
		return errUEUnreachable
	}

	return nil
}

func guardPageable(ue *UeContext) error {
	if ue.State() == RegistrationInitiated {
		return &models.N1N2MessageTransferError{Cause: models.N1N2ErrTemporaryRejectRegistrationOngoing}
	}

	if ue.Procedures().Active(procedure.N2Handover) {
		return &models.N1N2MessageTransferError{Cause: models.N1N2ErrTemporaryRejectHandoverOngoing}
	}

	if ue.State() != Registered {
		return &models.N1N2MessageTransferError{Cause: models.N1N2ErrContextNotFound}
	}

	return nil
}

// buildPaging assembles the Paging message for a UE (TS 38.413 §9.2.4.1). The
// TAI list for paging is the UE's registration area. Mirrors the MME's
// buildPaging.
func (amf *AMF) buildPaging(guami *models.Guami, ue *UeContext) (*ngap.Paging, error) {
	guti, err := amf.PagingGuti(guami, ue)
	if err != nil {
		return nil, fmt.Errorf("paging: build 5G-GUTI: %w", err)
	}

	taiList, err := areaToNGAPTAIs(ue.RegistrationArea())
	if err != nil {
		return nil, fmt.Errorf("paging: %w", err)
	}

	stmsi, err := fiveGSTMSIFor(guti)
	if err != nil {
		return nil, fmt.Errorf("paging: %w", err)
	}

	nbIoT := ue.NBIoT()
	edrx := ue.pagingExtendedDRX()

	return &ngap.Paging{
		UEPagingIdentity: &ngap.UEPagingIdentity{FiveGSTMSI: stmsi},
		TAIListForPaging: taiList,
		// Replay the gNB-reported paging capability so it can apply paging
		// optimisations (TS 38.413 §9.3.1.68); omitted when none was reported.
		UERadioCapabilityForPaging: util.RadioCapabilityForPagingToNGAP(ue.pagingRadioCapability()),
		AssistanceDataForPaging:    ue.pagingAssistance(),
		EUTRAPagingeDRXInformation: eutraPagingEDRXInformation(edrx, nbIoT),
		NBIoTPagingeDRXInfo:        nbIoTPagingEDRXInfo(edrx, nbIoT),
		NBIoTPagingDRX:             nbIoTPagingDRX(ue.PowerSaving().NBN1DRX, nbIoT),
		CEmodeBrestricted:          ue.CEModeBRestricted(),
	}, nil
}

func fiveGSTMSIFor(guti etsi.GUTI5G) (*ngap.FiveGSTMSI, error) {
	_, setID, pointer, err := util.AMFIDToNGAP(guti.Amfid)
	if err != nil {
		return nil, fmt.Errorf("split AMF id: %w", err)
	}

	tmsi, err := strconv.ParseUint(guti.Tmsi.String(), 16, 32)
	if err != nil {
		return nil, fmt.Errorf("parse 5G-TMSI: %w", err)
	}

	return &ngap.FiveGSTMSI{
		AMFSetID:   setID,
		AMFPointer: pointer,
		FiveGTMSI:  ngap.FiveGTMSI(tmsi),
	}, nil
}

func areaToNGAPTAIs(area []models.Tai) (ngap.TAIListForPaging, error) {
	if len(area) == 0 {
		return nil, fmt.Errorf("empty registration area")
	}

	out := make(ngap.TAIListForPaging, 0, len(area))

	for _, t := range area {
		if t.PlmnID == nil {
			return nil, fmt.Errorf("registration-area TAI with no PLMN")
		}

		plmn, err := util.PLMNToNGAP(*t.PlmnID)
		if err != nil {
			return nil, fmt.Errorf("encode PLMN: %w", err)
		}

		tac, err := strconv.ParseUint(t.Tac, 16, 32)
		if err != nil {
			return nil, fmt.Errorf("parse TAC %q: %w", t.Tac, err)
		}

		out = append(out, ngap.TAIListForPagingItem{TAI: ngap.TAI{PLMNIdentity: plmn, TAC: ngap.TAC(tac)}})
	}

	return out, nil
}
