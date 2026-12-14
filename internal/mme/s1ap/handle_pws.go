// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1ap

import (
	"context"

	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/s1ap"
	"go.uber.org/zap"
)

func handleWriteReplaceWarningResponse(ctx context.Context, radio *mme.Radio, value []byte) {
	resp, err := s1ap.ParseWriteReplaceWarningResponse(value)
	if err != nil {
		radio.Log(ctx).Warn("failed to decode Write-Replace Warning Response", zap.Error(err))
		return
	}

	fields := []zap.Field{
		zap.Uint16("message_identifier", uint16(resp.MessageIdentifier)),
		zap.Uint16("serial_number", uint16(resp.SerialNumber)),
	}

	if resp.BroadcastCompletedAreaList == nil {
		radio.Log(ctx).Warn("public warning broadcast failed in every cell of the eNB", fields...)
		return
	}

	radio.Log(ctx).Info("public warning broadcast scheduled", append(fields, zap.Int("cells", mme.BroadcastCompletedCells(resp.BroadcastCompletedAreaList)))...)
}

func handleKillResponse(ctx context.Context, radio *mme.Radio, value []byte) {
	resp, err := s1ap.ParseKillResponse(value)
	if err != nil {
		radio.Log(ctx).Warn("failed to decode Kill Response", zap.Error(err))
		return
	}

	radio.Log(ctx).Info("public warning broadcast stopped",
		zap.Uint16("message_identifier", uint16(resp.MessageIdentifier)),
		zap.Uint16("serial_number", uint16(resp.SerialNumber)),
		zap.Int("cells", mme.BroadcastCancelledCells(resp.BroadcastCancelledAreaList)))
}

func handlePWSRestartIndication(ctx context.Context, m *mme.MME, radio *mme.Radio, value []byte) {
	ind, err := s1ap.ParsePWSRestartIndication(value)
	if err != nil {
		radio.Log(ctx).Warn("failed to decode PWS Restart Indication", zap.Error(err))
		return
	}

	m.ReloadWarnings(ctx, radio, ind.ECGIListForRestart)
}

func handlePWSFailureIndication(ctx context.Context, radio *mme.Radio, value []byte) {
	ind, err := s1ap.ParsePWSFailureIndication(value)
	if err != nil {
		radio.Log(ctx).Warn("failed to decode PWS Failure Indication", zap.Error(err))
		return
	}

	radio.Log(ctx).Warn("public warning operation failed in cells of the eNB", zap.Int("cells", len(ind.PWSFailedECGIList)))
}
