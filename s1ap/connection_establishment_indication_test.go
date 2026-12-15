// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1ap

import (
	"testing"
)

func connectionEstablishmentIndicationGoldenCases() []newMessageCase {
	return []newMessageCase{
		{
			name:   "ConnectionEstablishmentIndication",
			msg:    &ConnectionEstablishmentIndication{MMEUES1APID: Ptr(MMEUES1APID(1)), ENBUES1APID: Ptr(ENBUES1APID(2))},
			parse:  func(b []byte) (any, error) { return ParseConnectionEstablishmentIndication(b) },
			choice: isInitiating,
			golden: "0036000f000002000040020001000840020002",
		},
		{
			name: "ConnectionEstablishmentIndicationAllIEs",
			msg: &ConnectionEstablishmentIndication{
				MMEUES1APID:                Ptr(MMEUES1APID(1)),
				ENBUES1APID:                Ptr(ENBUES1APID(2)),
				UERadioCapability:          &UERadioCapability{0x70},
				EnhancedCoverageRestricted: Ptr(EnhancedCoverageRestrictedRestricted),
				DLCPSecurityInformation:    &DLCPSecurityInformation{DLNASMAC: 0xabcd},
				CEModeBRestricted:          Ptr(CEModeBRestrictedNotRestricted),
				EndIndication:              Ptr(EndIndicationNoFurtherData),
				SubscriptionBasedUEDifferentiationInfo: &SubscriptionBasedUEDifferentiationInfo{
					PeriodicCommunicationIndicator: Ptr(SubscriptionBasedUEDifferentiationInfoPeriodicCommunicationIndicatorPeriodically),
				},
				UELevelQoSParameters: Ptr(goldQoS()),
				UERadioCapabilityID:  &UERadioCapabilityID{0x11, 0x22},
				MaskedIMEISV:         Ptr(MaskedIMEISV(0x0123456789abcdef)),
				CoarseUELocation:     &CoarseUELocation{0x00, 0x00, 0x01, 0x00, 0x00, 0x02},
			},
			parse:  func(b []byte) (any, error) { return ParseConnectionEstablishmentIndication(b) },
			choice: isInitiating,
			golden: "0036005600000c000040020001000840020002004a4002017000fb40010000fd40032af340010f400140011840010001164002400000fc4003000904013a000302112200c040080123456789abcdef0162400706000001000002",
		},
	}
}

func TestConnectionEstablishmentIndicationMissingIEs(t *testing.T) {
	msg, err := ParseConnectionEstablishmentIndication(container(t,
		ieField{ID: IDEndIndication, Criticality: CriticalityIgnore, Value: EndIndicationNoFurtherData},
	))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if msg.MMEUES1APID != nil || msg.ENBUES1APID != nil || msg.EndIndication == nil || *msg.EndIndication != EndIndicationNoFurtherData {
		t.Fatalf("decoded %+v", msg)
	}

	var missing int

	for _, ie := range msg.Diagnostics().IEs {
		if typeOfError(ie) == TypeOfErrorMissing && (ie.ID == IDMMEUES1APID || ie.ID == IDENBUES1APID) {
			missing++
		}
	}

	if missing != 2 {
		t.Errorf("reported %d missing IEs, want 2: %+v", missing, msg.Diagnostics().IEs)
	}
}
