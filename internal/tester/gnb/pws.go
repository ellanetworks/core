// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package gnb

import (
	"fmt"
	"time"

	"github.com/ellanetworks/core/ngap"
)

func (g *GnodeB) WaitForWriteReplaceWarningRequest(timeout time.Duration) (*ngap.WriteReplaceWarningRequest, error) {
	frame, err := g.WaitForMessage(Initiating, ngap.ProcWriteReplaceWarning, timeout)
	if err != nil {
		return nil, err
	}

	req, err := ngap.ParseWriteReplaceWarningRequest(frame.Value)
	if err != nil {
		return nil, fmt.Errorf("gnb: parse Write-Replace Warning Request: %w", err)
	}

	return req, nil
}

func (g *GnodeB) SendWriteReplaceWarningResponse(req *ngap.WriteReplaceWarningRequest) error {
	b, err := (&ngap.WriteReplaceWarningResponse{MessageIdentifier: req.MessageIdentifier, SerialNumber: req.SerialNumber}).Marshal()
	if err != nil {
		return fmt.Errorf("gnb: build Write-Replace Warning Response: %w", err)
	}

	return g.SendMessage(b, NGAPProcedureWriteReplaceWarningResponse)
}

func (g *GnodeB) WaitForPWSCancelRequest(timeout time.Duration) (*ngap.PWSCancelRequest, error) {
	frame, err := g.WaitForMessage(Initiating, ngap.ProcPWSCancel, timeout)
	if err != nil {
		return nil, err
	}

	req, err := ngap.ParsePWSCancelRequest(frame.Value)
	if err != nil {
		return nil, fmt.Errorf("gnb: parse PWS Cancel Request: %w", err)
	}

	return req, nil
}

func (g *GnodeB) SendPWSCancelResponse(req *ngap.PWSCancelRequest) error {
	b, err := (&ngap.PWSCancelResponse{MessageIdentifier: req.MessageIdentifier, SerialNumber: req.SerialNumber}).Marshal()
	if err != nil {
		return fmt.Errorf("gnb: build PWS Cancel Response: %w", err)
	}

	return g.SendMessage(b, NGAPProcedurePWSCancelResponse)
}

func (g *GnodeB) SendPWSRestartIndication() error {
	plmn, err := PLMNIdentity(g.MCC, g.MNC)
	if err != nil {
		return err
	}

	tac, err := TACValue(g.TAC)
	if err != nil {
		return err
	}

	node, err := GNBNodeID(g.MCC, g.MNC, g.GnbID)
	if err != nil {
		return err
	}

	cellID, err := node.NRCellIdentity(0)
	if err != nil {
		return fmt.Errorf("gnb: build NR cell identity: %w", err)
	}

	cells := ngap.NRCGIList{{PLMNIdentity: plmn, NRCellIdentity: ngap.NRCellIdentity(cellID)}}

	b, err := (&ngap.PWSRestartIndication{
		CellIDListForRestart: ngap.CellIDListForRestart{NRCGIListforRestart: &cells},
		GlobalRANNodeID:      node,
		TAIListForRestart:    ngap.TAIListForRestart{{PLMNIdentity: plmn, TAC: tac}},
	}).Marshal()
	if err != nil {
		return fmt.Errorf("gnb: build PWS Restart Indication: %w", err)
	}

	return g.SendMessage(b, NGAPProcedurePWSRestartIndication)
}
