// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package enb

import (
	"encoding/binary"
	"fmt"

	"github.com/ellanetworks/core/internal/tester/gnb"
	"github.com/ellanetworks/core/ngap"
)

type InitialUEMessageOpts struct {
	RanUENGAPID           int64
	NasPDU                []byte
	Guti5g                []byte
	Mcc                   string
	Mnc                   string
	SelectedMcc           string
	SelectedMnc           string
	Tac                   string
	EnbID                 string
	RRCEstablishmentCause ngap.RRCEstablishmentCause
	CEModeB               bool
	LTEM                  bool
	NoUEContextRequest    bool
}

func BuildInitialUEMessage(opts *InitialUEMessageOpts) ([]byte, error) {
	if opts.Mcc == "" {
		return nil, fmt.Errorf("MCC is required to build InitialUEMessage")
	}

	if opts.Mnc == "" {
		return nil, fmt.Errorf("MNC is required to build InitialUEMessage")
	}

	if opts.Tac == "" {
		return nil, fmt.Errorf("TAC is required to build InitialUEMessage")
	}

	if opts.EnbID == "" {
		return nil, fmt.Errorf("ENB ID is required to build InitialUEMessage")
	}

	if opts.NasPDU == nil {
		return nil, fmt.Errorf("NAS PDU is required to build InitialUEMessage")
	}

	if opts.RanUENGAPID == 0 {
		return nil, fmt.Errorf("RAN UE NGAP ID is required to build InitialUEMessage")
	}

	uli, err := userLocation(opts.Mcc, opts.Mnc, opts.SelectedMcc, opts.SelectedMnc, opts.EnbID, opts.Tac)
	if err != nil {
		return nil, err
	}

	msg := &ngap.InitialUEMessage{
		RANUENGAPID:             ngap.RANUENGAPID(opts.RanUENGAPID),
		NASPDU:                  ngap.NASPDU(opts.NasPDU),
		UserLocationInformation: uli,
		RRCEstablishmentCause:   ngap.Ptr(opts.RRCEstablishmentCause),
	}

	if !opts.NoUEContextRequest {
		msg.UEContextRequest = ngap.Ptr(ngap.UEContextRequested)
	}

	if opts.CEModeB {
		msg.CEmodeBSupportIndicator = ngap.Ptr(ngap.CEmodeBSupportIndicatorSupported)
	}

	if opts.LTEM {
		msg.LTEMIndication = ngap.Ptr(ngap.LTEMIndicationLteM)
	}

	// The AMF Set ID (10 bits) and AMF Pointer (6 bits) sit in octets 6-7 of the
	// 5G-GUTI value, and the 5G-TMSI in octets 8-11 (TS 24.501 §9.11.3.4).
	if len(opts.Guti5g) >= 11 {
		msg.FiveGSTMSI = &ngap.FiveGSTMSI{
			AMFSetID:   ngap.AMFSetID(uint16(opts.Guti5g[5])<<2 | uint16(opts.Guti5g[6])>>6),
			AMFPointer: ngap.AMFPointer(opts.Guti5g[6] & 0x3f),
			FiveGTMSI:  ngap.FiveGTMSI(binary.BigEndian.Uint32(opts.Guti5g[7:11])),
		}
	}

	return msg.Marshal()
}

// NgENBNodeID builds this simulator's Global RAN Node ID, whose ng-eNB-ID width
// the library needs to place the node in a cell identity.
func NgENBNodeID(mcc, mnc, enbID string) (ngap.GlobalRANNodeID, error) {
	plmn, err := gnb.PLMNIdentity(mcc, mnc)
	if err != nil {
		return ngap.GlobalRANNodeID{}, err
	}

	b, err := gnb.GetGnbIdInBytes(enbID)
	if err != nil {
		return ngap.GlobalRANNodeID{}, fmt.Errorf("could not decode ng-eNB id: %w", err)
	}

	var v uint64
	for _, o := range b {
		v = v<<8 | uint64(o)
	}

	// TS 38.413 §9.3.1.8: the Macro ng-eNB ID is "the 20 leftmost bits of the
	// E-UTRA Cell Identity". BuildNGSetupRequest reads the configured hex string
	// the same way — the top ngENBIDBits of its octets — so the node this
	// announces and the node the cell identity below belongs to are the same one.
	if 8*len(b) < ngENBIDBits {
		return ngap.GlobalRANNodeID{}, fmt.Errorf("ng-eNB id %q is %d octets, too few for a %d-bit node id", enbID, len(b), ngENBIDBits)
	}

	return ngap.NewGlobalNgENBID(plmn, ngap.NgENBID{MacroNgENBID: new(ngap.MacroNgENBID(uint32(v >> uint(8*len(b)-ngENBIDBits))))}), nil
}
