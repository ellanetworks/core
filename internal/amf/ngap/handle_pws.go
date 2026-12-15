// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package ngap

import (
	"context"

	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/ngap"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

const (
	writeReplaceWarningResponseMessageType amf.NGAPProcedure = "WriteReplaceWarningResponse"
	pwsCancelResponseMessageType           amf.NGAPProcedure = "PWSCancelResponse"    // #nosec: G101
	pwsRestartIndicationMessageType        amf.NGAPProcedure = "PWSRestartIndication" // #nosec: G101
	pwsFailureIndicationMessageType        amf.NGAPProcedure = "PWSFailureIndication" // #nosec: G101
)

func receiveWriteReplaceWarningResponse(ctx context.Context, amfInstance *amf.AMF, ran *amf.Radio, msg []byte, so *ngap.SuccessfulOutcome, span trace.Span) {
	traceMessage(ctx, amfInstance, ran, msg, writeReplaceWarningResponseMessageType, span)

	resp, err := ngap.ParseWriteReplaceWarningResponse(so.Value)
	if err != nil {
		ran.Log(ctx).Warn("failed to decode Write-Replace Warning Response", zap.Error(err))
		return
	}

	fields := []zap.Field{
		zap.Uint16("message_identifier", uint16(resp.MessageIdentifier)),
		zap.Uint16("serial_number", uint16(resp.SerialNumber)),
	}

	if resp.BroadcastCompletedAreaList == nil {
		ran.Log(ctx).Warn("public warning broadcast failed in every cell of the RAN node", fields...)
		return
	}

	ran.Log(ctx).Info("public warning broadcast scheduled", fields...)
}

func receivePWSCancelResponse(ctx context.Context, amfInstance *amf.AMF, ran *amf.Radio, msg []byte, so *ngap.SuccessfulOutcome, span trace.Span) {
	traceMessage(ctx, amfInstance, ran, msg, pwsCancelResponseMessageType, span)

	resp, err := ngap.ParsePWSCancelResponse(so.Value)
	if err != nil {
		ran.Log(ctx).Warn("failed to decode PWS Cancel Response", zap.Error(err))
		return
	}

	ran.Log(ctx).Info("public warning broadcast stopped",
		zap.Uint16("message_identifier", uint16(resp.MessageIdentifier)),
		zap.Uint16("serial_number", uint16(resp.SerialNumber)),
		zap.Bool("cancelled_area_reported", resp.BroadcastCancelledAreaList != nil))
}

func receivePWSRestartIndication(ctx context.Context, amfInstance *amf.AMF, ran *amf.Radio, msg []byte, im *ngap.InitiatingMessage, span trace.Span) {
	traceMessage(ctx, amfInstance, ran, msg, pwsRestartIndicationMessageType, span)

	ind, err := ngap.ParsePWSRestartIndication(im.Value)
	if err != nil {
		ran.Log(ctx).Warn("failed to decode PWS Restart Indication", zap.Error(err))
		sendParseErrorIndication(ctx, ran, ngap.ProcPWSRestartIndication, err)

		return
	}

	amfInstance.PWSRestartIndication(ctx, ran, ind)
}

func receivePWSFailureIndication(ctx context.Context, amfInstance *amf.AMF, ran *amf.Radio, msg []byte, im *ngap.InitiatingMessage, span trace.Span) {
	traceMessage(ctx, amfInstance, ran, msg, pwsFailureIndicationMessageType, span)

	if _, err := ngap.ParsePWSFailureIndication(im.Value); err != nil {
		ran.Log(ctx).Warn("failed to decode PWS Failure Indication", zap.Error(err))
		sendParseErrorIndication(ctx, ran, ngap.ProcPWSFailureIndication, err)

		return
	}

	ran.Log(ctx).Warn("public warning operation failed in cells of the RAN node")
}
