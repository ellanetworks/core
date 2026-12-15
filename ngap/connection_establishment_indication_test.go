// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package ngap

import (
	"errors"
	"testing"
)

const (
	goldenConnectionEstablishmentIndication       = "0041000f000002000a00020001005500020002"
	goldenConnectionEstablishmentIndicationAllIEs = "0041008082000010000a0002000100550002000200754002017000e240014000944005402001020300004002000100d14002404000d440032af34000d24002000700cd40010000de40010001080003021122002240080123456789abcdef0030000903006f6c642d616d66019e4002000201bb401240786f6c642d616d662d657874656e646564"
)

func goldConnectionEstablishmentIndication() *ConnectionEstablishmentIndication {
	return &ConnectionEstablishmentIndication{AMFUENGAPID: 1, RANUENGAPID: 2}
}

func goldConnectionEstablishmentIndicationAllIEs() *ConnectionEstablishmentIndication {
	return &ConnectionEstablishmentIndication{
		AMFUENGAPID:       1,
		RANUENGAPID:       2,
		UERadioCapability: UERadioCapability{0x70},
		EndIndication:     Ptr(EndIndicationFurtherDataExists),
		SNSSAI:            &SNSSAI{SST: 1, SD: &SD{0x01, 0x02, 0x03}},
		AllowedNSSAI:      AllowedNSSAI{{SNSSAI: SNSSAI{SST: 1}}},
		UEDifferentiationInfo: &UEDifferentiationInfo{
			PeriodicCommunicationIndicator: Ptr(UEDifferentiationInfoPeriodicCommunicationIndicatorOndemand),
		},
		DLCPSecurityInformation:     &DLCPSecurityInformation{DLNASMAC: 0xabcd},
		NBIoTUEPriority:             Ptr(NBIoTUEPriority(7)),
		EnhancedCoverageRestriction: Ptr(EnhancedCoverageRestrictionRestricted),
		CEmodeBrestricted:           Ptr(CEmodeBrestrictedRestricted),
		UERadioCapabilityID:         &UERadioCapabilityID{0x11, 0x22},
		MaskedIMEISV:                Ptr(MaskedIMEISV(0x0123456789abcdef)),
		OldAMF:                      Ptr(Name("old-amf")),
		PartiallyAllowedNSSAI:       PartiallyAllowedNSSAI{{SNSSAI: SNSSAI{SST: 2}}},
		ExtendedOldAMF:              &ExtendedAMFName{AMFNameVisibleString: Ptr(AMFNameVisibleString("old-amf-extended"))},
	}
}

func connectionEstablishmentIndicationGoldenCases() []goldenRoundTrip {
	return []goldenRoundTrip{
		{
			"ConnectionEstablishmentIndication",
			goldConnectionEstablishmentIndication(),
			func(v []byte) (any, error) { return ParseConnectionEstablishmentIndication(v) },
			goldenConnectionEstablishmentIndication,
		},
		{
			"ConnectionEstablishmentIndicationAllIEs",
			goldConnectionEstablishmentIndicationAllIEs(),
			func(v []byte) (any, error) { return ParseConnectionEstablishmentIndication(v) },
			goldenConnectionEstablishmentIndicationAllIEs,
		},
	}
}

func TestConnectionEstablishmentIndicationGolden(t *testing.T) {
	for _, c := range connectionEstablishmentIndicationGoldenCases() {
		t.Run(c.name, func(t *testing.T) { checkGoldenRoundTrip(t, c) })
	}
}

func TestConnectionEstablishmentIndicationEnvelope(t *testing.T) {
	pdu, err := Unmarshal(mustHex(t, goldenConnectionEstablishmentIndication))
	if err != nil {
		t.Fatal(err)
	}

	im, ok := pdu.(*InitiatingMessage)
	if !ok || im.ProcedureCode != ProcConnectionEstablishmentIndication || im.Criticality != CriticalityReject {
		t.Fatalf("got %T %+v", pdu, pdu)
	}
}

func TestConnectionEstablishmentIndicationMissingRejectIE(t *testing.T) {
	value := container(t, ieField{ID: IDAMFUENGAPID, Criticality: CriticalityReject, Value: Ptr(AMFUENGAPID(1))})

	_, err := ParseConnectionEstablishmentIndication(value)

	var ase *AbstractSyntaxError
	if !errors.As(err, &ase) || len(ase.IEs) != 1 || ase.IEs[0].IEID != IDRANUENGAPID {
		t.Fatalf("err = %v, want the missing RAN UE NGAP ID reported", err)
	}
}
