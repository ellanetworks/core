// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package ngap

import (
	"github.com/ellanetworks/core/per"
	"github.com/ellanetworks/core/per/ap/apimpl"
)

// TS 38.413 §9.2.2.11.
type ConnectionEstablishmentIndication struct {
	AMFUENGAPID                 AMFUENGAPID
	RANUENGAPID                 RANUENGAPID
	UERadioCapability           UERadioCapability
	EndIndication               *EndIndication
	SNSSAI                      *SNSSAI
	AllowedNSSAI                AllowedNSSAI
	UEDifferentiationInfo       *UEDifferentiationInfo
	DLCPSecurityInformation     *DLCPSecurityInformation
	NBIoTUEPriority             *NBIoTUEPriority
	EnhancedCoverageRestriction *EnhancedCoverageRestriction
	CEmodeBrestricted           *CEmodeBrestricted
	UERadioCapabilityID         *UERadioCapabilityID
	MaskedIMEISV                *MaskedIMEISV
	OldAMF                      *Name
	PartiallyAllowedNSSAI       PartiallyAllowedNSSAI
	ExtendedOldAMF              *ExtendedAMFName

	messageMeta
}

var connectionEstablishmentIndicationIEs = []ieSpec[ConnectionEstablishmentIndication]{
	{
		ID: IDAMFUENGAPID, Presence: presenceMandatory, Criticality: CriticalityReject,
		Decode: func(m *ConnectionEstablishmentIndication, r *per.Reader, enc per.Encoding) error {
			return decodeIE(r, &m.AMFUENGAPID)
		},
		Encode: func(m *ConnectionEstablishmentIndication) (per.Marshaler, bool) { return &m.AMFUENGAPID, true },
	},
	{
		ID: IDRANUENGAPID, Presence: presenceMandatory, Criticality: CriticalityReject,
		Decode: func(m *ConnectionEstablishmentIndication, r *per.Reader, enc per.Encoding) error {
			return decodeIE(r, &m.RANUENGAPID)
		},
		Encode: func(m *ConnectionEstablishmentIndication) (per.Marshaler, bool) { return &m.RANUENGAPID, true },
	},
	apimpl.ListIE(IDUERadioCapability, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) *UERadioCapability { return &m.UERadioCapability }),
	apimpl.OptionalIE(IDEndIndication, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **EndIndication { return &m.EndIndication }),
	apimpl.OptionalIE(IDSNSSAI, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **SNSSAI { return &m.SNSSAI }),
	apimpl.ListIE(IDAllowedNSSAI, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) *AllowedNSSAI { return &m.AllowedNSSAI }),
	apimpl.OptionalIE(IDUEDifferentiationInfo, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **UEDifferentiationInfo { return &m.UEDifferentiationInfo }),
	apimpl.OptionalIE(IDDLCPSecurityInformation, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **DLCPSecurityInformation {
		return &m.DLCPSecurityInformation
	}),
	apimpl.OptionalIE(IDNBIoTUEPriority, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **NBIoTUEPriority { return &m.NBIoTUEPriority }),
	apimpl.OptionalIE(IDEnhancedCoverageRestriction, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **EnhancedCoverageRestriction {
		return &m.EnhancedCoverageRestriction
	}),
	apimpl.OptionalIE(IDCEmodeBrestricted, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **CEmodeBrestricted { return &m.CEmodeBrestricted }),
	apimpl.OptionalIE(IDUERadioCapabilityID, CriticalityReject, func(m *ConnectionEstablishmentIndication) **UERadioCapabilityID { return &m.UERadioCapabilityID }),
	apimpl.OptionalIE(IDMaskedIMEISV, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **MaskedIMEISV { return &m.MaskedIMEISV }),
	apimpl.OptionalIE(IDOldAMF, CriticalityReject, func(m *ConnectionEstablishmentIndication) **Name { return &m.OldAMF }),
	apimpl.ListIE(IDPartiallyAllowedNSSAI, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) *PartiallyAllowedNSSAI { return &m.PartiallyAllowedNSSAI }),
	apimpl.OptionalIE(IDExtendedOldAMF, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **ExtendedAMFName { return &m.ExtendedOldAMF }),
}

func (m *ConnectionEstablishmentIndication) encodeBody(w *per.Writer, enc per.Encoding) error {
	return encodeMessageBody(w, enc, ProcConnectionEstablishmentIndication, connectionEstablishmentIndicationIEs, m)
}

func (m *ConnectionEstablishmentIndication) Marshal() ([]byte, error) {
	w := per.NewWriter()

	if err := m.encodeBody(w, per.Aligned); err != nil {
		return nil, err
	}

	w.AlignToByte()

	return Marshal(&InitiatingMessage{
		ProcedureCode: ProcConnectionEstablishmentIndication,
		Criticality:   CriticalityReject,
		Value:         w.Bytes(),
	})
}

func ParseConnectionEstablishmentIndication(value []byte) (*ConnectionEstablishmentIndication, error) {
	return parseMessageBody[ConnectionEstablishmentIndication](ProcConnectionEstablishmentIndication, TriggeringInitiatingMessage, connectionEstablishmentIndicationIEs, value)
}

func DecodeConnectionEstablishmentIndication(value []byte) (*ConnectionEstablishmentIndication, error) {
	return decodeMessageBody[ConnectionEstablishmentIndication](ProcConnectionEstablishmentIndication, connectionEstablishmentIndicationIEs, value)
}
