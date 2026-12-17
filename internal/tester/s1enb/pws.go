// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"fmt"
	"time"

	"github.com/ellanetworks/core/s1ap"
)

func (e *ENB) WaitForWriteReplaceWarningRequest(timeout time.Duration) (*s1ap.WriteReplaceWarningRequest, error) {
	frame, err := e.WaitForMessage(NoUEID, Initiating, s1ap.ProcWriteReplaceWarning, timeout)
	if err != nil {
		return nil, err
	}

	req, err := s1ap.ParseWriteReplaceWarningRequest(frame.Value)
	if err != nil {
		return nil, fmt.Errorf("s1enb: parse Write-Replace Warning Request: %w", err)
	}

	return req, nil
}

func (e *ENB) SendWriteReplaceWarningResponse(req *s1ap.WriteReplaceWarningRequest) error {
	b, err := (&s1ap.WriteReplaceWarningResponse{MessageIdentifier: req.MessageIdentifier, SerialNumber: req.SerialNumber}).Marshal()
	if err != nil {
		return fmt.Errorf("s1enb: build Write-Replace Warning Response: %w", err)
	}

	return e.SendMessage(b, false)
}

func (e *ENB) WaitForKillRequest(timeout time.Duration) (*s1ap.KillRequest, error) {
	frame, err := e.WaitForMessage(NoUEID, Initiating, s1ap.ProcKill, timeout)
	if err != nil {
		return nil, err
	}

	req, err := s1ap.ParseKillRequest(frame.Value)
	if err != nil {
		return nil, fmt.Errorf("s1enb: parse Kill Request: %w", err)
	}

	return req, nil
}

func (e *ENB) SendKillResponse(req *s1ap.KillRequest) error {
	b, err := (&s1ap.KillResponse{MessageIdentifier: req.MessageIdentifier, SerialNumber: req.SerialNumber}).Marshal()
	if err != nil {
		return fmt.Errorf("s1enb: build Kill Response: %w", err)
	}

	return e.SendMessage(b, false)
}

func (e *ENB) SendPWSRestartIndication() error {
	b, err := (&s1ap.PWSRestartIndication{
		ECGIListForRestart: []s1ap.EUTRANCGI{e.eutranCGI()},
		GlobalENBID:        s1ap.GlobalENBID{PLMNIdentity: e.plmn, ENBID: e.enbNodeID()},
		TAIListForRestart:  []s1ap.TAI{e.tai()},
	}).Marshal()
	if err != nil {
		return fmt.Errorf("s1enb: build PWS Restart Indication: %w", err)
	}

	return e.SendMessage(b, false)
}
