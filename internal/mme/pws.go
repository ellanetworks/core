// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"
	"fmt"
	"strconv"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/pws"
	"github.com/ellanetworks/core/s1ap"
	"go.uber.org/zap"
)

const maxS1APRepetitionPeriod = 4095

func (r *Radio) servedTAIs() []models.Tai {
	r.m.mu.RLock()
	defer r.m.mu.RUnlock()

	out := make([]models.Tai, 0, len(r.supportedTAIs))
	for _, s := range r.supportedTAIs {
		out = append(out, s.Tai)
	}

	return out
}

func (m *MME) warningTargets(ctx context.Context, w *pws.Warning) []*Radio {
	var (
		out    []*Radio
		served []models.Tai
	)

	for _, radio := range m.ConnectedRadios() {
		if !radio.SetupComplete() {
			continue
		}

		tais := radio.servedTAIs()
		served = append(served, tais...)

		if w.Targets(tais) {
			out = append(out, radio)
		}
	}

	logUnknownTrackingAreas(ctx, w, served)

	return out
}

func (m *MME) WriteReplaceWarning(ctx context.Context, w *pws.Warning, target *pws.Target) {
	var radios []*Radio

	if target == nil {
		radios = m.warningTargets(ctx, w)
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
		cells := make(s1ap.ECGIList, 0, len(target.Cells))
		for _, c := range target.Cells {
			if !c.NR {
				cells = append(cells, s1ap.EUTRANCGI{PLMNIdentity: s1ap.PLMNIdentity(c.PLMN), CellID: s1ap.CellIdentity(c.Identity)})
			}
		}

		if len(cells) > 0 {
			req.WarningAreaList = &s1ap.WarningAreaList{CellIDList: &cells}
		}
	}

	b, err := req.Marshal()
	if err != nil {
		warningLog(ctx, w).Error("failed to marshal Write-Replace Warning Request", zap.Error(err))
		return
	}

	for _, radio := range radios {
		_ = m.SendToRadio(ctx, radio.Conn, S1APProcedureWriteReplaceWarningRequest, b)
	}
}

func (m *MME) StopWarning(ctx context.Context, w *pws.Warning) {
	var radios []*Radio

	for _, radio := range m.ConnectedRadios() {
		if radio.SetupComplete() {
			radios = append(radios, radio)
		}
	}

	if len(radios) == 0 {
		return
	}

	area, err := warningAreaList(w)
	if err != nil {
		warningLog(ctx, w).Error("failed to build the warning area list", zap.Error(err))
		return
	}

	req := &s1ap.KillRequest{
		MessageIdentifier: s1ap.MessageIdentifier(w.MessageIdentifier),
		SerialNumber:      s1ap.SerialNumber(w.SerialNumber),
		WarningAreaList:   area,
	}

	b, err := req.Marshal()
	if err != nil {
		warningLog(ctx, w).Error("failed to marshal Kill Request", zap.Error(err))
		return
	}

	for _, radio := range radios {
		_ = m.SendToRadio(ctx, radio.Conn, S1APProcedureKillRequest, b)
	}
}

func (m *MME) SynchronizeWarnings(ctx context.Context, radio *Radio) {
	if m.CBC != nil {
		m.CBC.RadioSetup(ctx, m, radio, radio.servedTAIs())
	}
}

func (m *MME) PWSRestartIndication(ctx context.Context, radio *Radio, ind *s1ap.PWSRestartIndication) {
	if m.CBC == nil {
		return
	}

	restart := pws.RestartIndication{Radio: radio}

	for _, c := range ind.ECGIListForRestart {
		restart.Cells = append(restart.Cells, pws.CellID{PLMN: c.PLMNIdentity, Identity: uint64(c.CellID)})
	}

	for _, t := range ind.TAIListForRestart {
		plmn, err := decodePLMN(t.PLMNIdentity)
		if err != nil {
			continue
		}

		restart.TAIs = append(restart.TAIs, models.Tai{PlmnID: &plmn, Tac: fmt.Sprintf("%06x", uint16(t.TAC))})
	}

	m.CBC.RestartIndication(ctx, m, restart)
}

func BuildWriteReplaceWarningRequest(w *pws.Warning) (*s1ap.WriteReplaceWarningRequest, error) {
	area, err := warningAreaList(w)
	if err != nil {
		return nil, err
	}

	cwm := s1ap.ConcurrentWarningMessageIndicatorTrue

	req := &s1ap.WriteReplaceWarningRequest{
		MessageIdentifier:                 s1ap.MessageIdentifier(w.MessageIdentifier),
		SerialNumber:                      s1ap.SerialNumber(w.SerialNumber),
		WarningAreaList:                   area,
		NumberofBroadcastRequest:          w.NumberOfBroadcasts,
		ConcurrentWarningMessageIndicator: &cwm,
	}

	if w.RepetitionPeriod > maxS1APRepetitionPeriod {
		extended := w.RepetitionPeriod
		req.RepetitionPeriod = maxS1APRepetitionPeriod
		req.ExtendedRepetitionPeriod = &extended
	} else {
		req.RepetitionPeriod = uint16(w.RepetitionPeriod)
	}

	if t, ok := w.WarningType(); ok {
		wt := s1ap.WarningType(t)
		req.WarningType = &wt
	}

	content, err := w.Content()
	if err != nil {
		return nil, err
	}

	if content != nil {
		dcs := s1ap.DataCodingScheme(content.DataCodingScheme)
		contents := s1ap.WarningMessageContents(content.CBData)
		req.DataCodingScheme = &dcs
		req.WarningMessageContents = &contents
	}

	return req, nil
}

func warningAreaList(w *pws.Warning) (*s1ap.WarningAreaList, error) {
	if len(w.TrackingAreas) == 0 {
		return nil, nil
	}

	tais := make(s1ap.TAIListforWarning, 0, len(w.TrackingAreas))

	for _, t := range w.TrackingAreas {
		if t.PlmnID == nil {
			return nil, fmt.Errorf("tracking area %s has no PLMN", t.Tac)
		}

		tac, err := strconv.ParseUint(t.Tac, 16, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid TAC %q: %w", t.Tac, err)
		}

		if tac > 0xffff {
			continue
		}

		plmn, err := EncodePLMN(*t.PlmnID)
		if err != nil {
			return nil, fmt.Errorf("encode PLMN: %w", err)
		}

		tais = append(tais, s1ap.TAI{PLMNIdentity: plmn, TAC: s1ap.TAC(tac)})
	}

	if len(tais) == 0 {
		return nil, fmt.Errorf("no tracking area has a 16-bit TAC")
	}

	return &s1ap.WarningAreaList{TrackingAreaListforWarning: &tais}, nil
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
		warningLog(ctx, w).Warn("no connected eNB serves these tracking areas", zap.Strings("tracking_areas", unknown))
	}
}

func warningLog(ctx context.Context, w *pws.Warning) *zap.Logger {
	return logger.From(ctx, logger.MmeLog).With(zap.String("warning_id", w.ID), zap.Uint16("message_identifier", w.MessageIdentifier), zap.Uint16("serial_number", w.SerialNumber))
}

func BroadcastCompletedCells(l *s1ap.BroadcastCompletedAreaList) int {
	if l == nil {
		return 0
	}

	n := 0

	switch {
	case l.CellIDBroadcast != nil:
		n = len(*l.CellIDBroadcast)
	case l.TAIBroadcast != nil:
		for _, t := range *l.TAIBroadcast {
			n += len(t.CompletedCellInTAI)
		}
	case l.EmergencyAreaIDBroadcast != nil:
		for _, e := range *l.EmergencyAreaIDBroadcast {
			n += len(e.CompletedCellInEAI)
		}
	}

	return n
}

func BroadcastCancelledCells(l *s1ap.BroadcastCancelledAreaList) int {
	if l == nil {
		return 0
	}

	n := 0

	switch {
	case l.CellIDCancelled != nil:
		n = len(*l.CellIDCancelled)
	case l.TAICancelled != nil:
		for _, t := range *l.TAICancelled {
			n += len(t.CancelledCellInTAI)
		}
	case l.EmergencyAreaIDCancelled != nil:
		for _, e := range *l.EmergencyAreaIDCancelled {
			n += len(e.CancelledCellInEAI)
		}
	}

	return n
}
