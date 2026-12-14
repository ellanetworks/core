// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-FileCopyrightText: 2022-present Intel Corporation
// SPDX-FileCopyrightText: 2021 Open Networking Foundation <info@opennetworking.org>
// Copyright 2019 free5GC.org
// Modified by Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"encoding/hex"
	"fmt"
	"math"
	"net"
	"net/netip"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/nas/fgs"
)

const (
	DefaultQosRuleID uint8 = 1
	defaultSSCMode   uint8 = 1
)

type ProtocolConfigurationOptions struct {
	DNSIPv4Request     bool
	DNSIPv6Request     bool
	IPv4LinkMTURequest bool
	PCSCFRequest       nas.PCSCFRequest
	ProtocolRequests   []nas.PCOContainer
}

// PDUSessionAddresses holds the address information for a PDU session.
// For IPv4-only, only IPv4Address is set. For IPv6-only, only IPv6IID is set.
// For IPv4v6, both are set.
type PDUSessionAddresses struct {
	PDUSessionType fgs.PDUSessionType
	IPv4Address    net.IP
	IPv6IID        [8]byte
}

func BuildGSMPDUSessionEstablishmentAccept(
	ambr *models.Ambr,
	qosData *models.QosData,
	pduSessionID uint8,
	pti uint8,
	snssai *models.Snssai,
	mapped *models.Snssai,
	dnn string,
	pco *ProtocolConfigurationOptions,
	dns net.IP,
	pcscf []netip.Addr,
	mtu uint16,
	cause *fgs.GSMCause,
	addrs *PDUSessionAddresses,
	alwaysOn *bool,
	epsBearerIdentity uint8,
	controlPlaneOnly bool,
) ([]byte, error) {
	pduSessionType := fgs.PDUSessionTypeIPv4
	if addrs != nil {
		pduSessionType = addrs.PDUSessionType
	}

	sessAMBR, err := ModelsToSessionAMBR(ambr)
	if err != nil {
		return nil, fmt.Errorf("failed to convert models to SessionAMBR: %v", err)
	}

	snssaiIE, err := sessionSNSSAI(snssai, mapped)
	if err != nil {
		return nil, err
	}

	var dnnIE *fgs.DNN

	if dnn != "" {
		dnnIE = new(fgs.DNN(dnn))
	}

	flow, err := qosFlow(qosData, epsBearerIdentity)
	if err != nil {
		return nil, err
	}

	m := &fgs.PDUSessionEstablishmentAccept{
		PDUSessionID:        fgs.PDUSessionID(pduSessionID),
		PTI:                 nas.ProcedureTransactionIdentity(pti),
		PDUSessionType:      pduSessionType,
		SSCMode:             fgs.SSCMode(defaultSSCMode),
		QoSRules:            fgs.QoSRules{fgs.DefaultQoSRule(DefaultQosRuleID, qosData.QFI)},
		SessionAMBR:         sessAMBR,
		Cause:               cause,
		SNSSAI:              snssaiIE,
		QoSFlowDescriptions: fgs.QoSFlowDescriptions{flow},
		AlwaysOn:            alwaysOn,
		DNN:                 dnnIE,
		ControlPlaneOnly:    controlPlaneOnly,
	}

	if addrs != nil {
		m.PDUAddress = pduAddress(addrs)
	}

	if epsBearerIdentity != 0 {
		mapped, err := mappedEPSBearerContexts(epsBearerIdentity, fgs.MappedEPSBearerOpCreate, qosData, ambr)
		if err != nil {
			return nil, err
		}

		m.MappedEPSBearerContexts = mapped
	}

	var dnsServers [][]byte

	dnsAddr, _ := netip.AddrFromSlice(dns)

	if pco.DNSIPv4Request || pco.DNSIPv6Request {
		dnsServers = nas.DNSServers(dnsAddr)
	}

	// No meaning on a session with no IPv4, matching the PDN-type guard both
	// EPS builders apply. The IPv6 link MTU rides the RA instead (TS 24.501).
	var linkMTU uint16
	if pco.IPv4LinkMTURequest &&
		(pduSessionType == fgs.PDUSessionTypeIPv4 || pduSessionType == fgs.PDUSessionTypeIPv4v6) {
		linkMTU = mtu
	}

	var ueIPv4 netip.Addr

	if addrs != nil {
		ueIPv4, _ = netip.AddrFromSlice(addrs.IPv4Address)
	}

	opts := nas.NewProtocolConfigurationOptions(dnsServers, linkMTU)
	opts.Containers = append(opts.Containers, nas.NewPCSCFContainers(pcscf, nas.PCSCFRequest{
		IPv4: pco.PCSCFRequest.IPv4 && (pduSessionType == fgs.PDUSessionTypeIPv4 || pduSessionType == fgs.PDUSessionTypeIPv4v6),
		IPv6: pco.PCSCFRequest.IPv6 && (pduSessionType == fgs.PDUSessionTypeIPv6 || pduSessionType == fgs.PDUSessionTypeIPv4v6),
	})...)
	opts.PrependProtocolOptions(nas.AnswerProtocolOptions(pco.ProtocolRequests, dnsAddr, ueIPv4))

	if !opts.Empty() {
		m.ExtendedPCO = &opts
	}

	return m.MarshalBinary()
}

// ModelsToSessionAMBR converts a policy AMBR to the NAS session AMBR
// representation.
func ModelsToSessionAMBR(ambr *models.Ambr) (fgs.SessionAMBR, error) {
	var out fgs.SessionAMBR

	up, upUnit, err := sessionAMBRFields(ambr.Uplink)
	if err != nil {
		return out, fmt.Errorf("uplink session AMBR: %w", err)
	}

	down, downUnit, err := sessionAMBRFields(ambr.Downlink)
	if err != nil {
		return out, fmt.Errorf("downlink session AMBR: %w", err)
	}

	out.Uplink, out.UplinkUnit = up, upUnit
	out.Downlink, out.DownlinkUnit = down, downUnit

	return out, nil
}

// sessionAMBRUnits are the TS 24.501 §9.11.4.14 unit codes, ascending.
var sessionAMBRUnits = []struct {
	multiplier uint64
	code       fgs.SessionAMBRUnit
}{
	{1e3, fgs.SessionAMBRUnit1Kbps},
	{1e6, fgs.SessionAMBRUnit1Mbps},
	{1e9, fgs.SessionAMBRUnit1Gbps},
	{1e12, fgs.SessionAMBRUnit1Tbps},
	{1e15, fgs.SessionAMBRUnit1Pbps},
}

// sessionAMBRFields splits a rate into the value and unit of TS 24.501
// §9.11.4.14. It picks the widest unit that divides the rate evenly and still
// leaves a value inside the field's 16 bits; a rate below 1 Kbps, or one no
// unit divides, has no representation.
func sessionAMBRFields(r models.BitRate) (uint16, fgs.SessionAMBRUnit, error) {
	bps := r.Bps()

	value, unit := uint64(0), fgs.SessionAMBRUnitNotUsed

	for _, u := range sessionAMBRUnits {
		if bps%u.multiplier != 0 {
			continue
		}

		if v := bps / u.multiplier; v >= 1 && v <= math.MaxUint16 {
			value, unit = v, u.code
		}
	}

	if unit == fgs.SessionAMBRUnitNotUsed {
		return 0, unit, fmt.Errorf("%s has no TS 24.501 §9.11.4.14 representation", r)
	}

	return uint16(value), unit, nil
}

func sessionSNSSAI(snssai, mapped *models.Snssai) (*fgs.SNSSAI, error) {
	sd, err := parseSD(snssai.Sd)
	if err != nil {
		return nil, err
	}

	ie := &fgs.SNSSAI{SST: uint8(snssai.Sst), SD: sd}

	if mapped == nil {
		return ie, nil
	}

	mappedSD, err := parseSD(mapped.Sd)
	if err != nil {
		return nil, err
	}

	ie.MappedHPLMNSST = new(uint8(mapped.Sst))
	ie.MappedHPLMNSD = mappedSD

	return ie, nil
}

func parseSD(sd string) (*[3]byte, error) {
	if sd == "" {
		return nil, nil
	}

	b, err := hex.DecodeString(sd)
	if err != nil {
		return nil, fmt.Errorf("failed to decode sd: %v", err)
	}

	var out [3]byte

	copy(out[:], b)

	return &out, nil
}

func pduAddress(addrs *PDUSessionAddresses) *fgs.PDUAddress {
	a := &fgs.PDUAddress{SessionType: addrs.PDUSessionType, IPv6IID: addrs.IPv6IID}
	copy(a.IPv4[:], addrs.IPv4Address.To4())

	return a
}

// TS 24.501 §9.11.4.12
func qosFlow(qosData *models.QosData, epsBearerIdentity uint8) (fgs.QoSFlowDescription, error) {
	flow := fgs.FiveQIQoSFlow(qosData.QFI, uint8(qosData.Var5qi), fgs.QoSFlowOpCreate)
	if epsBearerIdentity == 0 {
		return flow, nil
	}

	param, err := fgs.EPSBearerIDQoSFlowParameter(epsBearerIdentity)
	if err != nil {
		return flow, fmt.Errorf("EPS bearer identity parameter: %w", err)
	}

	flow.Parameters = append(flow.Parameters, param)

	return flow, nil
}

func mappedEPSBearerContexts(epsBearerIdentity uint8, op fgs.MappedEPSBearerOperation, qosData *models.QosData, ambr *models.Ambr) (fgs.MappedEPSBearerContexts, error) {
	epsQoS, err := eps.EPSQoS{QCI: uint8(qosData.Var5qi)}.MarshalBinary()
	if err != nil {
		return nil, fmt.Errorf("mapped EPS QoS: %w", err)
	}

	apnAMBR, err := eps.APNAMBRFromKbps(ambr.Downlink.Kbps(), ambr.Uplink.Kbps())
	if err != nil {
		return nil, fmt.Errorf("APN-AMBR: %w", err)
	}

	apnAMBRValue, err := apnAMBR.MarshalBinary()
	if err != nil {
		return nil, fmt.Errorf("APN-AMBR: %w", err)
	}

	return fgs.MappedEPSBearerContexts{{
		EPSBearerIdentity: epsBearerIdentity,
		Operation:         op,
		EBit:              true,
		Parameters: []fgs.EPSParameter{
			{Identifier: fgs.EPSParameterMappedEPSQoS, Contents: epsQoS},
			{Identifier: fgs.EPSParameterAPNAMBR, Contents: apnAMBRValue},
		},
	}}, nil
}
