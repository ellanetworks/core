// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"
	"fmt"
	"strconv"
	"time"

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

func (m *MME) warningTargets(w *pws.Warning) []*Radio {
	var out []*Radio

	for _, radio := range m.ConnectedRadios() {
		if radio.SetupComplete() && w.Targets(radio.servedTAIs()) {
			out = append(out, radio)
		}
	}

	return out
}

func (m *MME) BroadcastWarning(ctx context.Context, w *pws.Warning) {
	for _, radio := range m.warningTargets(w) {
		m.sendWriteReplaceWarning(ctx, radio, w)
	}
}

func (m *MME) CancelWarning(ctx context.Context, w *pws.Warning) {
	targets := m.warningTargets(w)
	if len(targets) == 0 {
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

	for _, radio := range targets {
		_ = m.SendToRadio(ctx, radio.Conn, S1APProcedureKillRequest, b)
	}
}

func (m *MME) ReloadWarnings(ctx context.Context, radio *Radio, cells []s1ap.EUTRANCGI) {
	keys := make([]string, 0, len(cells))
	for _, c := range cells {
		keys = append(keys, fmt.Sprintf("%x/%07x", c.PLMNIdentity, uint32(c.CellID)))
	}

	if len(m.pwsRestarts.Fresh(keys)) == 0 {
		radio.Log(ctx).Info("ignoring duplicate PWS Restart Indication")
		return
	}

	if m.Warnings == nil {
		return
	}

	warnings, err := m.Warnings.ListWarnings(ctx)
	if err != nil {
		radio.Log(ctx).Error("failed to read public warnings to reload", zap.Error(err))
		return
	}

	served := radio.servedTAIs()
	active := pws.ActiveFor(warnings, func(w *pws.Warning) bool { return w.Targets(served) }, time.Now())

	radio.Log(ctx).Info("reloading public warnings after PWS restart", zap.Int("warnings", len(active)), zap.Int("cells", len(cells)))

	for i := range active {
		m.sendWriteReplaceWarning(ctx, radio, &active[i])
	}
}

func (m *MME) sendWriteReplaceWarning(ctx context.Context, radio *Radio, w *pws.Warning) {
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

	_ = m.SendToRadio(ctx, radio.Conn, S1APProcedureWriteReplaceWarningRequest, b)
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
