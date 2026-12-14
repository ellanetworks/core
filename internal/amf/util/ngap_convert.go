// SPDX-FileCopyrightText: Ella Networks Inc.
// Copyright 2019 free5GC.org
// Modified by Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package util

import (
	"encoding/hex"
	"fmt"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
	"github.com/ellanetworks/core/per/ap"
)

// Converters between the in-house NGAP library's types and the AMF's models.

// PLMNToModels renders a PLMN identity as MCC/MNC digit strings. The middle
// octet's high nibble is the first MNC digit, or "f" for a two-digit MNC
// (TS 38.413 §9.3.3.5).
func PLMNToModels(id ngap.PLMNIdentity) (models.PlmnID, error) {
	mcc, mnc, err := ap.DecodePLMNIdentity([3]byte(id))
	if err != nil {
		return models.PlmnID{}, fmt.Errorf("invalid PLMN identity %x: %w", [3]byte(id), err)
	}

	return models.PlmnID{Mcc: mcc, Mnc: mnc}, nil
}

// PLMNToNGAP encodes MCC/MNC digit strings into a PLMN identity.
func PLMNToNGAP(plmn models.PlmnID) (ngap.PLMNIdentity, error) {
	b, err := ap.EncodePLMNIdentity(plmn.Mcc, plmn.Mnc)
	if err != nil {
		return ngap.PLMNIdentity{}, fmt.Errorf("invalid PLMN %q/%q: %w", plmn.Mcc, plmn.Mnc, err)
	}

	return ngap.PLMNIdentity(b), nil
}

// The SD is canonical (lowercase hex), as SnssaiToModels renders it for NAS, so
// a slice resolves identically whichever protocol carried it.
func SNSSAIToModels(s ngap.SNSSAI) models.Snssai {
	out := models.Snssai{Sst: int32(s.SST)}
	if s.SD != nil {
		out.Sd = hex.EncodeToString(s.SD[:])
	}

	return out
}

// SNSSAIToNGAP builds the NGAP S-NSSAI for a model S-NSSAI.
func SNSSAIToNGAP(snssai models.Snssai) (ngap.SNSSAI, error) {
	out := ngap.SNSSAI{SST: ngap.SST(snssai.Sst)}

	if snssai.Sd == "" {
		return out, nil
	}

	sd, err := hex.DecodeString(snssai.Sd)
	if err != nil {
		return out, fmt.Errorf("could not decode SD %q: %w", snssai.Sd, err)
	}

	if len(sd) != 3 {
		return out, fmt.Errorf("SD %q is %d octets, want 3", snssai.Sd, len(sd))
	}

	out.SD = &ngap.SD{sd[0], sd[1], sd[2]}

	return out, nil
}

// RANNodeIDToModels renders a Global RAN Node ID as the model form. The ng-eNB
// prefixes distinguish the three macro variants, which share the models field.
func RANNodeIDToModels(id ngap.GlobalRANNodeID) (models.GlobalRanNodeID, error) {
	h := id.Hex()

	ngapPLMN, ok := id.PLMNIdentity()
	if !ok {
		return models.GlobalRanNodeID{}, fmt.Errorf("empty Global RAN Node ID")
	}

	plmn, err := PLMNToModels(ngapPLMN)
	if err != nil {
		return models.GlobalRanNodeID{}, fmt.Errorf("could not decode the Global RAN Node ID PLMN: %w", err)
	}

	switch {
	case id.GlobalGNBID != nil && id.GlobalGNBID.GNBID.GNBID != nil:
		return models.GlobalRanNodeID{PlmnID: &plmn, GNbID: &models.GNbID{BitLength: int32(id.GlobalGNBID.GNBID.GNBID.Bits), GNBValue: h}}, nil
	case id.GlobalNgENBID != nil && id.GlobalNgENBID.NgENBID.MacroNgENBID != nil:
		return models.GlobalRanNodeID{PlmnID: &plmn, NgeNbID: "MacroNGeNB-" + h}, nil
	case id.GlobalNgENBID != nil && id.GlobalNgENBID.NgENBID.ShortMacroNgENBID != nil:
		return models.GlobalRanNodeID{PlmnID: &plmn, NgeNbID: "SMacroNGeNB-" + h}, nil
	case id.GlobalNgENBID != nil && id.GlobalNgENBID.NgENBID.LongMacroNgENBID != nil:
		return models.GlobalRanNodeID{PlmnID: &plmn, NgeNbID: "LMacroNGeNB-" + h}, nil
	case id.GlobalN3IWFID != nil && id.GlobalN3IWFID.N3IWFID.N3IWFID != nil:
		return models.GlobalRanNodeID{PlmnID: &plmn, N3IwfID: h}, nil
	}

	return models.GlobalRanNodeID{}, fmt.Errorf("unsupported Global RAN Node ID alternative")
}

// GUAMIToNGAP splits a 24-bit AMF identifier into the three bit strings a
// GUAMI carries: an 8-bit region, a 10-bit set and a 6-bit pointer
// (TS 23.003 §2.10.1).
func GUAMIToNGAP(guami models.Guami) (ngap.GUAMI, error) {
	var out ngap.GUAMI

	if guami.PlmnID == nil {
		return out, fmt.Errorf("GUAMI has no PLMN")
	}

	plmn, err := PLMNToNGAP(*guami.PlmnID)
	if err != nil {
		return out, err
	}

	region, set, pointer, err := AMFIDToNGAP(guami.AmfID)
	if err != nil {
		return out, err
	}

	return ngap.GUAMI{
		PLMNIdentity: plmn,
		AMFRegionID:  region,
		AMFSetID:     set,
		AMFPointer:   pointer,
	}, nil
}

// AMFIDToNGAP splits the three-octet AMF identifier into the Region ID, Set ID
// and Pointer that address an AMF (TS 23.003 §2.10.1): 8 bits, then 10, then 6.
func AMFIDToNGAP(amfID string) (ngap.AMFRegionID, ngap.AMFSetID, ngap.AMFPointer, error) {
	b, err := hex.DecodeString(amfID)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("could not decode AMF id %q: %w", amfID, err)
	}

	if len(b) != 3 {
		return 0, 0, 0, fmt.Errorf("AMF id %q is %d octets, want 3", amfID, len(b))
	}

	return ngap.AMFRegionID(b[0]),
		ngap.AMFSetID(uint16(b[1])<<2 | uint16(b[2])>>6),
		ngap.AMFPointer(b[2] & 0x3f),
		nil
}

// AMFIDToModels is AMFIDToNGAP's inverse: it packs the Region ID, Set ID and
// Pointer back into the three-octet AMF identifier (TS 23.003 §2.10.1).
func AMFIDToModels(region ngap.AMFRegionID, set ngap.AMFSetID, pointer ngap.AMFPointer) string {
	return hex.EncodeToString([]byte{
		byte(region),
		byte(set >> 2),
		byte(set&0x3)<<6 | byte(pointer&0x3f),
	})
}

// AllowedNSSAIToNGAP converts the UE's allowed slices. The IE is mandatory in an
// INITIAL CONTEXT SETUP REQUEST and bounded at maxnoofAllowedS-NSSAIs
// (TS 38.413 §9.3.1.31).
func AllowedNSSAIToNGAP(allowed []models.Snssai) (ngap.AllowedNSSAI, error) {
	if len(allowed) == 0 {
		return nil, fmt.Errorf("allowed NSSAI is empty")
	}

	if len(allowed) > 8 {
		return nil, fmt.Errorf("allowed NSSAI has %d entries, want at most 8", len(allowed))
	}

	out := make(ngap.AllowedNSSAI, 0, len(allowed))

	for _, s := range allowed {
		v, err := SNSSAIToNGAP(s)
		if err != nil {
			return nil, fmt.Errorf("could not convert S-NSSAI: %w", err)
		}

		out = append(out, ngap.AllowedNSSAIItem{SNSSAI: v})
	}

	return out, nil
}

// ngapSecurityAlgorithms is the highest algorithm identity the NGAP bitmaps
// carry: TS 38.413 §9.3.1.86 gives the first three bits to 128-xxx1..3 and maps
// the fourth to seventh from bit 4 down to bit 1 of the TS 24.501 octet, leaving
// the rest reserved. Identity 0 has no position — an all-zero bitmap is how the
// IE says the UE supports nothing beyond the null algorithm.
const ngapSecurityAlgorithms = 7

// SecurityCapabilitiesToNGAP maps the UE's 5GS security capability onto the NGAP
// IE. §9.3.1.86 requires the bitmaps received from NAS signalling to reach the
// NG-RAN node whole: they describe the UE, so the E-UTRA pair is what a target
// selects from on EPS fallback and inter-RAT handover, and narrowing it there
// would force the null algorithms.
func SecurityCapabilitiesToNGAP(sc *fgs.UESecurityCapability) ngap.UESecurityCapabilities {
	var nrEA, nrIA, eutraEA, eutraIA uint16

	for n := uint8(1); sc != nil && n <= ngapSecurityAlgorithms; n++ {
		bit := uint16(1) << (16 - n)

		if sc.SupportsEA(n) {
			nrEA |= bit
		}

		if sc.SupportsIA(n) {
			nrIA |= bit
		}

		if sc.SupportsEEA(n) {
			eutraEA |= bit
		}

		if sc.SupportsEIA(n) {
			eutraIA |= bit
		}
	}

	return ngap.UESecurityCapabilities{
		NREncryptionAlgorithms:             ngap.SecurityAlgorithmsFrom(nrEA),
		NRIntegrityProtectionAlgorithms:    ngap.SecurityAlgorithmsFrom(nrIA),
		EUTRAEncryptionAlgorithms:          ngap.SecurityAlgorithmsFrom(eutraEA),
		EUTRAIntegrityProtectionAlgorithms: ngap.SecurityAlgorithmsFrom(eutraIA),
	}
}

// RadioCapabilityForPagingToNGAP converts the UE's stored paging capability,
// returning nil when the UE has none.
func RadioCapabilityForPagingToNGAP(c *models.UERadioCapabilityForPaging) *ngap.UERadioCapabilityForPaging {
	if c == nil || (len(c.NR) == 0 && len(c.EUTRA) == 0 && len(c.NBIoT) == 0) {
		return nil
	}

	out := &ngap.UERadioCapabilityForPaging{}

	if len(c.NBIoT) > 0 {
		out.NBIoT = ngap.Ptr(ngap.UERadioCapabilityForPagingOfNBIoT(c.NBIoT))
	}

	if len(c.NR) > 0 {
		out.NR = ngap.Ptr(ngap.UERadioCapabilityForPagingOfNR(c.NR))
	}

	if len(c.EUTRA) > 0 {
		out.EUTRA = ngap.Ptr(ngap.UERadioCapabilityForPagingOfEUTRA(c.EUTRA))
	}

	return out
}
