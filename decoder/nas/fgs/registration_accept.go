// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package fgs

import (
	"encoding/hex"
	"fmt"

	nasie "github.com/ellanetworks/core/decoder/nas"
	"github.com/ellanetworks/core/decoder/utils"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
)

type PLMNID struct {
	Mcc string `json:"mcc"`
	Mnc string `json:"mnc"`
}

type TAI struct {
	PLMNID PLMNID `json:"plmn_id"`
	TAC    string `json:"tac"`
}

// GUTI5GContent is a decoded 5G-GUTI (TS 24.501 §9.11.3.4).
type GUTI5GContent struct {
	Mcc         string `json:"mcc"`
	Mnc         string `json:"mnc"`
	AMFRegionID uint8  `json:"amf_region_id"`
	AMFSetID    uint16 `json:"amf_set_id"`
	AMFPointer  uint8  `json:"amf_pointer"`
	TMSI        string `json:"tmsi"`
}

type NetworkFeatureSupport5GS struct {
	Emc                uint8 `json:"emc"`
	EmcN3              uint8 `json:"emc_n3"`
	Emf                uint8 `json:"emf"`
	ImsVoPS            uint8 `json:"ims_vops"`
	IwkN26             uint8 `json:"iwk_n26"`
	Mcsi               uint8 `json:"mcsi"`
	Mpsi               uint8 `json:"mpsi"`
	IMSVoPS3GPP        uint8 `json:"ims_vops_3gpp"`
	IMSVoPSN3GPP       uint8 `json:"ims_vops_n3gpp"`
	RestrictEC         uint8 `json:"restrict_ec,omitempty"`
	CPCIoT5G           uint8 `json:"5g_cp_ciot,omitempty"`
	N3DataNotSupported uint8 `json:"n3_data_not_supported,omitempty"`
	IPHCCPCIoT5G       uint8 `json:"5g_iphc_cp_ciot,omitempty"`
	UPCIoT5G           uint8 `json:"5g_up_ciot,omitempty"`
	LCS5G              uint8 `json:"5g_lcs,omitempty"`
	ATSIND             uint8 `json:"ats_ind,omitempty"`
	EHCCPCIoT5G        uint8 `json:"5g_ehc_cp_ciot,omitempty"`
	NCR                uint8 `json:"ncr,omitempty"`
	PIV                uint8 `json:"piv,omitempty"`
	RPR                uint8 `json:"rpr,omitempty"`
	PR                 uint8 `json:"pr,omitempty"`
	UNPER              uint8 `json:"un_per,omitempty"`
}

type SNSSAI struct {
	SST            int32   `json:"sst"`
	SD             *string `json:"sd,omitempty"`
	MappedHPLMNSST *int32  `json:"mapped_hplmn_sst,omitempty"`
	MappedHPLMNSD  *string `json:"mapped_hplmn_sd,omitempty"`
}

type RegistrationAccept struct {
	RegistrationResult5GS                  utils.EnumField           `json:"registration_result_5gs"`
	SMSAllowed                             bool                      `json:"sms_allowed"`
	NSSAAToBePerformed                     bool                      `json:"nssaa_to_be_performed"`
	EmergencyRegistered                    bool                      `json:"emergency_registered"`
	DisasterRoamingResult                  bool                      `json:"disaster_roaming_result"`
	RegistrationResultRestHex              string                    `json:"registration_result_rest_hex,omitempty"`
	GUTI5G                                 *GUTI5GContent            `json:"guti_5g,omitempty"`
	EquivalentPLMNs                        []PLMNID                  `json:"equivalent_plmns,omitempty"`
	PDUSessionReactivationResultErrorCause []PDUSessionCause         `json:"pdu_session_reactivation_result_error_cause,omitempty"`
	TAIList                                []TAI                     `json:"tai_list,omitempty"`
	AllowedNSSAI                           []SNSSAI                  `json:"allowed_nssai,omitempty"`
	NetworkFeatureSupport5GS               *NetworkFeatureSupport5GS `json:"network_feature_support_5gs,omitempty"`

	ConfiguredNSSAI                 []SNSSAI                           `json:"configured_nssai,omitempty"`
	PDUSessionStatus                []PDUSessionStatusPDU              `json:"pdu_session_status,omitempty"`
	PDUSessionReactivationResult    []PDUSessionReactivateResultPDU    `json:"pdu_session_reactivation_result,omitempty"`
	MICOIndication                  *MICOIndication                    `json:"mico_indication,omitempty"`
	T3512Value                      *nasie.GPRSTimer3Value             `json:"t3512_value,omitempty"`
	Non3GppDeregistrationTimerValue *nasie.GPRSTimer2Value             `json:"non_3gpp_deregistration_timer_value,omitempty"`
	T3502Value                      *nasie.GPRSTimer2Value             `json:"t3502_value,omitempty"`
	SORTransparentContainer         *utils.RawOctets                   `json:"sor_transparent_container,omitempty"`
	EAPMessage                      *utils.RawOctets                   `json:"eap_message,omitempty"`
	NegotiatedDRXParameters         *DRXParameter                      `json:"negotiated_drx_parameters,omitempty"`
	EPSBearerContextStatus          []nasie.EPSBearerContextStatusItem `json:"eps_bearer_context_status,omitempty"`
	NegotiatedExtendedDRX           *nasie.ExtendedDRXValue            `json:"negotiated_extended_drx_parameters,omitempty"`
	T3324Value                      *nasie.GPRSTimer3Value             `json:"t3324_value,omitempty"`
	NegotiatedNBN1DRX               *utils.EnumField                   `json:"negotiated_nb_n1_mode_drx_parameters,omitempty"`

	UnrecognizedIEs []utils.RawIE `json:"unrecognized_ies,omitempty"`
}

func registrationResult5GSEnum(value fgs.RegistrationResult) utils.EnumField {
	value &= 0x07

	return utils.NamedEnum(uint8(value), value.Name())
}

func buildRegistrationAccept(msg *fgs.RegistrationAccept) *RegistrationAccept {
	out := &RegistrationAccept{
		RegistrationResult5GS: registrationResult5GSEnum(msg.RegistrationResult),
		SMSAllowed:            msg.SMSAllowed,
		NSSAAToBePerformed:    msg.NSSAAToBePerformed,
		EmergencyRegistered:   msg.EmergencyRegistered,
		DisasterRoamingResult: msg.DisasterRoamingResult,
	}

	if msg.GUTI != nil {
		out.GUTI5G = buildGUTI5G(*msg.GUTI)
	}

	out.EquivalentPLMNs = equivalentPLMNs(msg.EquivalentPLMNs)
	out.PDUSessionReactivationResultErrorCause = reactivationErrors(msg.ReactivationResultErrorCause)

	if msg.TAIList != nil {
		out.TAIList = taiList(*msg.TAIList)
	}

	if msg.AllowedNSSAI != nil {
		out.AllowedNSSAI = nssai(msg.AllowedNSSAI)
	}

	if msg.NetworkFeatureSupport != nil {
		nfs := networkFeatureSupport(*msg.NetworkFeatureSupport)
		out.NetworkFeatureSupport5GS = &nfs
	}

	out.RegistrationResultRestHex = hex.EncodeToString(msg.RegistrationResultRest)
	out.SORTransparentContainer = utils.NewRawOctets(msg.SORTransparentContainer)
	out.EAPMessage = utils.NewRawOctets(msg.EAP)
	out.ConfiguredNSSAI = nssai(msg.ConfiguredNSSAI)
	out.EPSBearerContextStatus = nasie.EPSBearerContextStatus(msg.EPSBearerContextStatus)
	out.MICOIndication = micoIndication(msg.MICOIndication)
	out.NegotiatedDRXParameters = drxParameter(msg.NegotiatedDRX)
	out.T3512Value = nasie.GPRSTimer3(msg.T3512)
	out.Non3GppDeregistrationTimerValue = nasie.GPRSTimer2(msg.Non3GppDeregistrationTimer)
	out.T3502Value = nasie.GPRSTimer2(msg.T3502)
	out.NegotiatedExtendedDRX = nasie.ExtendedDRX(msg.NegotiatedExtendedDRX)
	out.T3324Value = nasie.GPRSTimer3(msg.T3324)
	out.NegotiatedNBN1DRX = nasie.NBDRX(msg.NegotiatedNBN1DRX, "not specified")
	out.PDUSessionStatus = decodePDUSessionStatus(msg.PDUSessionStatus)
	out.PDUSessionReactivationResult = decodePDUSessionReactivationResult(msg.PDUSessionReactivationResult)

	out.UnrecognizedIEs = utils.RawIEs(msg.Unrecognized)

	return out
}

func buildGUTI5G(id fgs.MobileIdentity) *GUTI5GContent {
	g := id.GUTI
	if g == nil {
		return nil
	}

	return &GUTI5GContent{
		Mcc:         g.PLMN.MCC,
		Mnc:         g.PLMN.MNC,
		AMFRegionID: g.AMFRegionID,
		AMFSetID:    g.AMFSetID,
		AMFPointer:  g.AMFPointer,
		TMSI:        hex.EncodeToString(g.TMSI[:]),
	}
}

func taiList(list fgs.TAIList) []TAI {
	tais := list.TAIs()

	out := make([]TAI, 0, len(tais))
	for _, t := range tais {
		out = append(out, TAI{
			PLMNID: PLMNID{Mcc: t.PLMN.MCC, Mnc: t.PLMN.MNC},
			TAC:    fmt.Sprintf("%06x", t.TAC),
		})
	}

	return out
}

// equivalentPLMNs renders the equivalent PLMN list (TS 24.008 §10.5.1.13). The
// codec models the element, so it arrives parsed rather than preserved.
func equivalentPLMNs(list nas.PLMNList) []PLMNID {
	if len(list) == 0 {
		return nil
	}

	out := make([]PLMNID, 0, len(list))
	for _, p := range list {
		out = append(out, PLMNID{Mcc: p.MCC, Mnc: p.MNC})
	}

	return out
}

// nssai decodes an NSSAI IE value: a sequence of length-prefixed S-NSSAIs
// (TS 24.501 §9.11.3.37), used for the allowed, requested and configured lists.
func nssai(list fgs.NSSAI) []SNSSAI {
	if len(list) == 0 {
		return nil
	}

	out := make([]SNSSAI, 0, len(list))
	for _, s := range list {
		out = append(out, snssaiFromNAS(s))
	}

	return out
}

func networkFeatureSupport(nfs fgs.NetworkFeatureSupport) NetworkFeatureSupport5GS {
	return NetworkFeatureSupport5GS{
		Emc:                nfs.EMC,
		Emf:                nfs.EMF,
		IwkN26:             b2u(nfs.IWKN26),
		Mpsi:               b2u(nfs.MPSI),
		EmcN3:              b2u(nfs.EMCN3),
		Mcsi:               b2u(nfs.MCSI),
		IMSVoPS3GPP:        b2u(nfs.IMSVoPS3GPP),
		IMSVoPSN3GPP:       b2u(nfs.IMSVoPSN3GPP),
		RestrictEC:         nfs.RestrictEC,
		CPCIoT5G:           b2u(nfs.CPCIoT5G),
		N3DataNotSupported: b2u(nfs.N3DataNotSupported),
		IPHCCPCIoT5G:       b2u(nfs.IPHCCPCIoT5G),
		UPCIoT5G:           b2u(nfs.UPCIoT5G),
		LCS5G:              b2u(nfs.LCS5G),
		ATSIND:             b2u(nfs.ATSIND),
		EHCCPCIoT5G:        b2u(nfs.EHCCPCIoT5G),
		NCR:                b2u(nfs.NCR),
		PIV:                b2u(nfs.PIV),
		RPR:                b2u(nfs.RPR),
		PR:                 b2u(nfs.PR),
		UNPER:              b2u(nfs.UNPER),
	}
}

// reactivationErrors renders the per-session cause the network gives for a
// failed user-plane establishment (TS 24.501 §9.11.3.43).
func reactivationErrors(errs fgs.ReactivationResultErrorCause) []PDUSessionCause {
	if len(errs) == 0 {
		return nil
	}

	out := make([]PDUSessionCause, 0, len(errs))
	for _, e := range errs {
		out = append(out, PDUSessionCause{
			PDUSessionID: uint8(e.PDUSessionID),
			Cause:        utils.NamedEnum(uint8(e.Cause), e.Cause.Name()),
		})
	}

	return out
}
