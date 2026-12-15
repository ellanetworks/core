// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"context"
	"fmt"
	"strconv"

	"github.com/ellanetworks/core/internal/amf/util"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/pws"
	"github.com/ellanetworks/core/ngap"
	"go.uber.org/zap"
)

func (r *Radio) servedTAIs() []models.Tai {
	supported := r.SupportedTAIList()

	out := make([]models.Tai, 0, len(supported))
	for _, s := range supported {
		out = append(out, s.Tai)
	}

	return out
}

func (amf *AMF) warningTargets(ctx context.Context, w *pws.Warning) []*Radio {
	var (
		out    []*Radio
		served []models.Tai
	)

	for _, radio := range amf.SetupCompleteRadios() {
		tais := radio.servedTAIs()
		served = append(served, tais...)

		if w.Targets(tais) {
			out = append(out, radio)
		}
	}

	logUnknownTrackingAreas(ctx, w, served)

	return out
}

func (amf *AMF) WriteReplaceWarning(ctx context.Context, w *pws.Warning, target *pws.Target) {
	var radios []*Radio

	if target == nil {
		radios = amf.warningTargets(ctx, w)
	} else if radio, ok := target.Radio.(*Radio); ok {
		radios = []*Radio{radio}
	}

	if len(radios) == 0 {
		return
	}

	req, err := BuildWriteReplaceWarningRequest(w)
	if err != nil {
		warningLog(ctx, w).Error("failed to build Write-Replace Warning Request", zap.Error(err))
		return
	}

	if target != nil && req.WarningAreaList == nil {
		req.WarningAreaList = cellWarningAreaList(target.Cells)
	}

	b, err := req.Marshal()
	if err != nil {
		warningLog(ctx, w).Error("failed to marshal Write-Replace Warning Request", zap.Error(err))
		return
	}

	for _, radio := range radios {
		_ = amf.SendToRadio(ctx, radio.Conn, NGAPProcedureWriteReplaceWarningRequest, b)
	}
}

func cellWarningAreaList(cells []pws.CellID) *ngap.WarningAreaList {
	var (
		eutra ngap.EUTRACGIListForWarning
		nr    ngap.NRCGIListForWarning
	)

	for _, c := range cells {
		if c.NR {
			nr = append(nr, ngap.NRCGI{PLMNIdentity: ngap.PLMNIdentity(c.PLMN), NRCellIdentity: ngap.NRCellIdentity(c.Identity)})
		} else {
			eutra = append(eutra, ngap.EUTRACGI{PLMNIdentity: ngap.PLMNIdentity(c.PLMN), EUTRACellIdentity: ngap.EUTRACellIdentity(c.Identity)})
		}
	}

	switch {
	case len(nr) > 0 && len(eutra) == 0:
		return &ngap.WarningAreaList{NRCGIListForWarning: &nr}
	case len(eutra) > 0 && len(nr) == 0:
		return &ngap.WarningAreaList{EUTRACGIListForWarning: &eutra}
	default:
		return nil
	}
}

func (amf *AMF) StopWarning(ctx context.Context, w *pws.Warning) {
	radios := amf.SetupCompleteRadios()
	if len(radios) == 0 {
		return
	}

	area, err := warningAreaList(w)
	if err != nil {
		warningLog(ctx, w).Error("failed to build the warning area list", zap.Error(err))
		return
	}

	req := &ngap.PWSCancelRequest{
		MessageIdentifier: ngap.MessageIdentifier(w.MessageIdentifier),
		SerialNumber:      ngap.SerialNumber(w.SerialNumber),
		WarningAreaList:   area,
	}

	b, err := req.Marshal()
	if err != nil {
		warningLog(ctx, w).Error("failed to marshal PWS Cancel Request", zap.Error(err))
		return
	}

	for _, radio := range radios {
		_ = amf.SendToRadio(ctx, radio.Conn, NGAPProcedurePWSCancelRequest, b)
	}
}

func (amf *AMF) SynchronizeWarnings(ctx context.Context, radio *Radio) {
	if amf.CBC != nil {
		amf.CBC.RadioSetup(ctx, amf, radio, radio.servedTAIs())
	}
}

func (amf *AMF) PWSRestartIndication(ctx context.Context, radio *Radio, ind *ngap.PWSRestartIndication) {
	if amf.CBC == nil {
		return
	}

	restart := pws.RestartIndication{Radio: radio}

	if l := ind.CellIDListForRestart.EUTRACGIListforRestart; l != nil {
		for _, c := range *l {
			restart.Cells = append(restart.Cells, pws.CellID{PLMN: c.PLMNIdentity, Identity: uint64(c.EUTRACellIdentity)})
		}
	}

	if l := ind.CellIDListForRestart.NRCGIListforRestart; l != nil {
		for _, c := range *l {
			restart.Cells = append(restart.Cells, pws.CellID{PLMN: c.PLMNIdentity, NR: true, Identity: uint64(c.NRCellIdentity)})
		}
	}

	for _, t := range ind.TAIListForRestart {
		plmn, err := util.PLMNToModels(t.PLMNIdentity)
		if err != nil {
			continue
		}

		restart.TAIs = append(restart.TAIs, models.Tai{PlmnID: &plmn, Tac: fmt.Sprintf("%06x", uint32(t.TAC))})
	}

	amf.CBC.RestartIndication(ctx, amf, restart)
}

func BuildWriteReplaceWarningRequest(w *pws.Warning) (*ngap.WriteReplaceWarningRequest, error) {
	area, err := warningAreaList(w)
	if err != nil {
		return nil, err
	}

	cwm := ngap.ConcurrentWarningMessageIndTrue

	req := &ngap.WriteReplaceWarningRequest{
		MessageIdentifier:           ngap.MessageIdentifier(w.MessageIdentifier),
		SerialNumber:                ngap.SerialNumber(w.SerialNumber),
		WarningAreaList:             area,
		RepetitionPeriod:            ngap.RepetitionPeriod(w.RepetitionPeriod),
		NumberOfBroadcastsRequested: ngap.NumberOfBroadcastsRequested(w.NumberOfBroadcasts),
		ConcurrentWarningMessageInd: &cwm,
	}

	if t, ok := w.WarningType(); ok {
		wt := ngap.WarningType(t)
		req.WarningType = &wt
	}

	content, err := w.Content()
	if err != nil {
		return nil, err
	}

	if content != nil {
		dcs := ngap.DataCodingScheme(content.DataCodingScheme)
		req.DataCodingScheme = &dcs
		req.WarningMessageContents = ngap.WarningMessageContents(content.CBData)
	}

	return req, nil
}

func warningAreaList(w *pws.Warning) (*ngap.WarningAreaList, error) {
	if len(w.TrackingAreas) == 0 {
		return nil, nil
	}

	tais := make(ngap.TAIListForWarning, 0, len(w.TrackingAreas))

	for _, t := range w.TrackingAreas {
		if t.PlmnID == nil {
			return nil, fmt.Errorf("tracking area %s has no PLMN", t.Tac)
		}

		plmn, err := util.PLMNToNGAP(*t.PlmnID)
		if err != nil {
			return nil, fmt.Errorf("encode PLMN: %w", err)
		}

		tac, err := strconv.ParseUint(t.Tac, 16, 24)
		if err != nil {
			return nil, fmt.Errorf("invalid TAC %q: %w", t.Tac, err)
		}

		tais = append(tais, ngap.TAI{PLMNIdentity: plmn, TAC: ngap.TAC(tac)})
	}

	return &ngap.WarningAreaList{TAIListForWarning: &tais}, nil
}

func logUnknownTrackingAreas(ctx context.Context, w *pws.Warning, served []models.Tai) {
	var unknown []string

	for _, t := range w.TrackingAreas {
		known := false

		for _, s := range served {
			if s.Equal(t) {
				known = true
				break
			}
		}

		if !known && t.PlmnID != nil {
			unknown = append(unknown, t.PlmnID.Mcc+t.PlmnID.Mnc+"-"+t.Tac)
		}
	}

	if len(unknown) > 0 {
		warningLog(ctx, w).Warn("no connected RAN node serves these tracking areas", zap.Strings("tracking_areas", unknown))
	}
}

func warningLog(ctx context.Context, w *pws.Warning) *zap.Logger {
	return logger.From(ctx, logger.AmfLog).With(zap.String("warning_id", w.ID), zap.Uint16("message_identifier", w.MessageIdentifier), zap.Uint16("serial_number", w.SerialNumber))
}
