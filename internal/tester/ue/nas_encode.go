/*
*
// Modified by Ella Networks Inc.
  - SPDX-License-Identifier: BUSL-1.1
  - SPDX-FileCopyrightText: Ella Networks Inc.
  - © Copyright 2023 Hewlett Packard Enterprise Development LP
    *
  - Modified by Ella Networks.
*/
package ue

import (
	"fmt"

	"github.com/ellanetworks/core/internal/fivegskeys"
	"github.com/ellanetworks/core/internal/tester/air"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
)

// EncodeNasPduWithSecurity wraps a plaintext NAS PDU in the given security header,
// ciphering (when the header type indicates), computing the NAS-MAC over the
// sequence-number octet and payload, and advancing the uplink NAS COUNT — the
// mechanism the UE previously hand-rolled (TS 24.501 §4.4).
func (ue *UE) EncodeNasPduWithSecurity(pdu []byte, securityHeaderType uint8) ([]byte, error) {
	if ue == nil {
		return nil, fmt.Errorf("ue is nil")
	}

	if pdu == nil {
		return nil, fmt.Errorf("nas message is nil")
	}

	sc, err := ue.securityContext()
	if err != nil {
		return nil, err
	}

	wire, err := fgs.Protect(pdu, fgs.SecurityHeaderType(securityHeaderType), ue.UeSecurity.ULCount,
		nas.DirectionUplink, sc)
	if err != nil {
		return nil, fmt.Errorf("could not protect NAS message: %w", err)
	}

	ue.kgnbMu.Lock()
	ue.lastProtectedCount = ue.UeSecurity.ULCount

	if fgs.SecurityHeaderType(securityHeaderType) == fgs.SHTIntegrityProtectedCipheredNewContext {
		ue.kgnbCount, ue.kgnbKnown = ue.UeSecurity.ULCount, true
	}
	ue.kgnbMu.Unlock()

	ue.UeSecurity.ULCount = ue.UeSecurity.ULCount.Next()

	return wire, nil
}

var _ air.ASKeyHolder = (*UE)(nil)

// NoteInitialNAS records the uplink NAS COUNT of the message that starts a NAS
// signalling connection, the K_gNB freshness parameter (TS 33.501 §6.8.1.2.2).
func (ue *UE) NoteInitialNAS(pdu []byte) {
	ue.kgnbMu.Lock()
	defer ue.kgnbMu.Unlock()

	ue.kgnbKnown = false

	spm, err := fgs.ParseSecurityProtectedMessage(pdu)
	if err != nil || spm.SequenceNumber != ue.lastProtectedCount.SQN() {
		return
	}

	ue.kgnbCount, ue.kgnbKnown = ue.lastProtectedCount, true
}

// ExpectedKgNB is the K_gNB the UE derives for the current NAS signalling
// connection (TS 33.501 §6.8.1.2.2, Annex A.9).
func (ue *UE) ExpectedKgNB() ([32]byte, bool, error) {
	ue.kgnbMu.Lock()
	count, known := ue.kgnbCount, ue.kgnbKnown
	ue.kgnbMu.Unlock()

	if !known {
		return [32]byte{}, false, nil
	}

	kgnb, err := fivegskeys.DeriveKgNB(ue.UeSecurity.Kamf, count.Value())

	return kgnb, true, err
}
