// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"context"
	"fmt"
	"strconv"
	"time"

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

func (amf *AMF) warningTargets(w *pws.Warning) []*Radio {
	var out []*Radio

	for _, radio := range amf.SetupCompleteRadios() {
		if w.Targets(radio.servedTAIs()) {
			out = append(out, radio)
		}
	}

	return out
}

func (amf *AMF) BroadcastWarning(ctx context.Context, w *pws.Warning) {
	targets := amf.warningTargets(w)
	if len(targets) == 0 {
		return
	}

	req, err := BuildWriteReplaceWarningRequest(w)
	if err != nil {
		warningLog(ctx, w).Error("failed to build Write-Replace Warning Request", zap.Error(err))
		return
	}

	b, err := req.Marshal()
	if err != nil {
		warningLog(ctx, w).Error("failed to marshal Write-Replace Warning Request", zap.Error(err))
		return
	}

	for _, radio := range targets {
		_ = amf.SendToRadio(ctx, radio.Conn, NGAPProcedureWriteReplaceWarningRequest, b)
	}
}

func (amf *AMF) CancelWarning(ctx context.Context, w *pws.Warning) {
	targets := amf.warningTargets(w)
	if len(targets) == 0 {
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

	for _, radio := range targets {
		_ = amf.SendToRadio(ctx, radio.Conn, NGAPProcedurePWSCancelRequest, b)
	}
}

func (amf *AMF) ReloadWarnings(ctx context.Context, radio *Radio, cells ngap.CellIDListForRestart) {
	var keys []string

	if cells.EUTRACGIListforRestart != nil {
		for _, c := range *cells.EUTRACGIListforRestart {
			keys = append(keys, fmt.Sprintf("eutra/%x/%07x", c.PLMNIdentity, uint32(c.EUTRACellIdentity)))
		}
	}

	if cells.NRCGIListforRestart != nil {
		for _, c := range *cells.NRCGIListforRestart {
			keys = append(keys, fmt.Sprintf("nr/%x/%09x", c.PLMNIdentity, uint64(c.NRCellIdentity)))
		}
	}

	if len(amf.pwsRestarts.Fresh(keys)) == 0 {
		radio.Log(ctx).Info("ignoring duplicate PWS Restart Indication")
		return
	}

	if amf.Warnings == nil {
		return
	}

	warnings, err := amf.Warnings.ListWarnings(ctx)
	if err != nil {
		radio.Log(ctx).Error("failed to read public warnings to reload", zap.Error(err))
		return
	}

	served := radio.servedTAIs()
	active := pws.ActiveFor(warnings, func(w *pws.Warning) bool { return w.Targets(served) }, time.Now())

	radio.Log(ctx).Info("reloading public warnings after PWS restart", zap.Int("warnings", len(active)), zap.Int("cells", len(keys)))

	for i := range active {
		w := &active[i]

		req, err := BuildWriteReplaceWarningRequest(w)
		if err != nil {
			warningLog(ctx, w).Error("failed to build Write-Replace Warning Request", zap.Error(err))
			continue
		}

		b, err := req.Marshal()
		if err != nil {
			warningLog(ctx, w).Error("failed to marshal Write-Replace Warning Request", zap.Error(err))
			continue
		}

		_ = amf.SendToRadio(ctx, radio.Conn, NGAPProcedureWriteReplaceWarningRequest, b)
	}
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

func warningLog(ctx context.Context, w *pws.Warning) *zap.Logger {
	return logger.From(ctx, logger.AmfLog).With(zap.String("warning_id", w.ID), zap.Uint16("message_identifier", w.MessageIdentifier), zap.Uint16("serial_number", w.SerialNumber))
}
