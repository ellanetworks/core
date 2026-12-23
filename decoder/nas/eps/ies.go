// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package eps

import (
	"encoding/hex"

	nasie "github.com/ellanetworks/core/decoder/nas"
	"github.com/ellanetworks/core/decoder/utils"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
)

// MSNetworkCapability is the GPRS capability a UE reports (TS 24.008 §10.5.5.12).
type MSNetworkCapability struct {
	Hex string   `json:"hex"`
	GEA []string `json:"gea,omitempty"`
}

func msNetworkCapability(c *eps.MSNetworkCapability) *MSNetworkCapability {
	if c == nil {
		return nil
	}

	out := &MSNetworkCapability{Hex: hex.EncodeToString(c.Rest)}
	if c.GEA1 {
		out.GEA = append(out.GEA, "GEA1")
	}

	out.GEA = append(out.GEA, utils.AlgorithmNames("GEA", c.GEAExtended)...)

	return out
}

type AdditionalUpdateType struct {
	AUTV    bool            `json:"autv"`
	SAF     bool            `json:"saf"`
	PNBCIoT utils.EnumField `json:"pnb_ciot"`
}

func additionalUpdateType(a *eps.AdditionalUpdateType) *AdditionalUpdateType {
	if a == nil {
		return nil
	}

	return &AdditionalUpdateType{
		AUTV:    a.AUTV,
		SAF:     a.SAF,
		PNBCIoT: utils.NamedEnum(uint8(a.PNBCIoT), a.PNBCIoT.String()),
	}
}

type ExtendedEMMCause struct {
	EUTRANNotAllowed            bool `json:"eutran_not_allowed"`
	EPSOptimizationNotSupported bool `json:"eps_optimization_not_supported"`
	NBIoTNotAllowed             bool `json:"nb_iot_not_allowed"`
}

func extendedEMMCause(c *eps.ExtendedEMMCause) *ExtendedEMMCause {
	if c == nil {
		return nil
	}

	return &ExtendedEMMCause{
		EUTRANNotAllowed:            c.EUTRANNotAllowed,
		EPSOptimizationNotSupported: c.EPSOptimizationNotSupported,
		NBIoTNotAllowed:             c.NBIoTNotAllowed,
	}
}

type UEStatus struct {
	S1ModeReg bool `json:"s1_mode_reg"`
	N1ModeReg bool `json:"n1_mode_reg"`
}

func ueStatus(s *eps.UEStatus) *UEStatus {
	if s == nil {
		return nil
	}

	return &UEStatus{S1ModeReg: s.S1ModeReg, N1ModeReg: s.N1ModeReg}
}

type NetworkFeatureSupport struct {
	IMSVoPS      bool            `json:"ims_vops"`
	EMCBS        bool            `json:"emc_bs"`
	EPCLCS       bool            `json:"epc_lcs"`
	CSLCS        utils.EnumField `json:"cs_lcs"`
	ESRPS        bool            `json:"esr_ps"`
	ERwoPDN      bool            `json:"er_wo_pdn"`
	CPCIoT       bool            `json:"cp_ciot"`
	UPCIoT       bool            `json:"up_ciot,omitempty"`
	S1UData      bool            `json:"s1u_data,omitempty"`
	HCCPCIoT     bool            `json:"hc_cp_ciot,omitempty"`
	IWKN26       bool            `json:"iwk_n26,omitempty"`
	EPCO         bool            `json:"epco,omitempty"`
	RestrictEC   bool            `json:"restrict_ec,omitempty"`
	RestrictDCNR bool            `json:"restrict_dcnr,omitempty"`
	Bearers15    bool            `json:"bearers_15,omitempty"`
	RestHex      string          `json:"rest_hex,omitempty"`
}

func networkFeatureSupport(n *eps.NetworkFeatureSupport) *NetworkFeatureSupport {
	if n == nil {
		return nil
	}

	return &NetworkFeatureSupport{
		IMSVoPS: n.IMSVoPS, EMCBS: n.EMCBS, EPCLCS: n.EPCLCS, CSLCS: utils.NamedEnum(n.CSLCS, n.CSLCSName()),
		ESRPS: n.ESRPS, ERwoPDN: n.ERwoPDN, CPCIoT: n.CPCIoT,
		UPCIoT: n.UPCIoT, S1UData: n.S1UData, HCCPCIoT: n.HCCPCIoT,
		IWKN26: n.IWKN26, EPCO: n.EPCO, RestrictEC: n.RestrictEC, RestrictDCNR: n.RestrictDCNR,
		Bearers15: n.Bearers15, RestHex: hex.EncodeToString(n.Rest),
	}
}

type TAI struct {
	PLMN string `json:"plmn"`
	TAC  uint16 `json:"tac"`
}

func taiList(list eps.TAIList) []TAI {
	var out []TAI

	for _, partial := range list {
		for _, t := range partial.TAIs {
			out = append(out, TAI{PLMN: t.PLMN.String(), TAC: t.TAC})
		}
	}

	return out
}

type EPSQoS struct {
	QCI                    uint8   `json:"qci"`
	BitRatesHex            string  `json:"bit_rates_hex,omitempty"`
	MaxUplinkKbps          *uint64 `json:"max_uplink_kbps,omitempty"`
	MaxDownlinkKbps        *uint64 `json:"max_downlink_kbps,omitempty"`
	GuaranteedUplinkKbps   *uint64 `json:"guaranteed_uplink_kbps,omitempty"`
	GuaranteedDownlinkKbps *uint64 `json:"guaranteed_downlink_kbps,omitempty"`
}

func epsQoS(q eps.EPSQoS) *EPSQoS {
	out := &EPSQoS{QCI: q.QCI, BitRatesHex: hex.EncodeToString(q.BitRates)}

	if r, ok := q.GBRBitRates(); ok {
		out.MaxUplinkKbps, out.MaxDownlinkKbps = &r.MaxUplinkKbps, &r.MaxDownlinkKbps
		out.GuaranteedUplinkKbps, out.GuaranteedDownlinkKbps = &r.GuaranteedUplinkKbps, &r.GuaranteedDownlinkKbps
	}

	return out
}

// APNAMBR is the aggregate maximum bit rate for the APN (TS 24.301 §9.9.4.2).
// The octets are kept as sent: the coding is piecewise and the extended octets
// override the first two.
type APNAMBR struct {
	DownlinkOctet uint8  `json:"downlink_octet"`
	UplinkOctet   uint8  `json:"uplink_octet"`
	ExtendedHex   string `json:"extended_hex,omitempty"`
}

func apnAMBR(a *eps.APNAMBR) *APNAMBR {
	if a == nil {
		return nil
	}

	return &APNAMBR{
		DownlinkOctet: a.DownlinkOctet,
		UplinkOctet:   a.UplinkOctet,
		ExtendedHex:   hex.EncodeToString(a.Extended),
	}
}

type LocationAreaIdentification struct {
	MCC string `json:"mcc"`
	MNC string `json:"mnc"`
	LAC uint16 `json:"lac"`
}

func locationAreaIdentification(l *nas.LAI) *LocationAreaIdentification {
	if l == nil {
		return nil
	}

	return &LocationAreaIdentification{MCC: l.PLMN.MCC, MNC: l.PLMN.MNC, LAC: l.LAC}
}

func msIdentity(m *eps.MobileIdentity) *string {
	if m == nil {
		return nil
	}

	s := m.String()

	return &s
}

func additionalUpdateResult(r *eps.AdditionalUpdateResult) *utils.EnumField {
	if r == nil {
		return nil
	}

	e := utils.NamedEnum(uint8(*r), r.Name())

	return &e
}

func smsServicesStatus(s *eps.SMSServicesStatus) *utils.EnumField {
	if s == nil {
		return nil
	}

	e := utils.NamedEnum(uint8(*s), s.Name())

	return &e
}

type VoiceDomainPreference struct {
	UsageSetting          utils.EnumField `json:"usage_setting"`
	VoiceDomainPreference utils.EnumField `json:"voice_domain_preference"`
}

var voiceDomainPreferenceNames = [...]string{
	"CS voice only",
	"IMS PS voice only",
	"CS voice preferred, IMS PS voice as secondary",
	"IMS PS voice preferred, CS voice as secondary",
}

func voiceDomainPreference(v *eps.VoiceDomainPreference) *VoiceDomainPreference {
	if v == nil {
		return nil
	}

	usage := v.UsageSetting

	return &VoiceDomainPreference{
		UsageSetting:          *nasie.UsageSetting(&usage),
		VoiceDomainPreference: utils.NamedEnum(v.VoiceDomainPreference, voiceDomainPreferenceNames[v.VoiceDomainPreference&0x03]),
	}
}
