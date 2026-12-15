// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1ap

import (
	"github.com/ellanetworks/core/per"
	"github.com/ellanetworks/core/per/ap/apimpl"
)

// TS 36.413 §9.1.4.20.
type ConnectionEstablishmentIndication struct {
	MMEUES1APID                            *MMEUES1APID
	ENBUES1APID                            *ENBUES1APID
	UERadioCapability                      *UERadioCapability
	EnhancedCoverageRestricted             *EnhancedCoverageRestricted
	DLCPSecurityInformation                *DLCPSecurityInformation
	CEModeBRestricted                      *CEModeBRestricted
	EndIndication                          *EndIndication
	SubscriptionBasedUEDifferentiationInfo *SubscriptionBasedUEDifferentiationInfo
	UELevelQoSParameters                   *ERABLevelQoSParameters
	UERadioCapabilityID                    *UERadioCapabilityID
	MaskedIMEISV                           *MaskedIMEISV
	CoarseUELocation                       *CoarseUELocation

	messageMeta
}

var connectionEstablishmentIndicationIEs = []ieSpec[ConnectionEstablishmentIndication]{
	{
		ID: IDMMEUES1APID, Presence: presenceMandatory, Criticality: CriticalityIgnore,
		Decode: func(m *ConnectionEstablishmentIndication, r *per.Reader, enc per.Encoding) error {
			var v MMEUES1APID

			if err := decodeIE(r, &v); err != nil {
				return err
			}

			m.MMEUES1APID = &v

			return nil
		},
		Encode: func(m *ConnectionEstablishmentIndication) (per.Marshaler, bool) {
			if m.MMEUES1APID == nil {
				return nil, false
			}

			return m.MMEUES1APID, true
		},
	},
	{
		ID: IDENBUES1APID, Presence: presenceMandatory, Criticality: CriticalityIgnore,
		Decode: func(m *ConnectionEstablishmentIndication, r *per.Reader, enc per.Encoding) error {
			var v ENBUES1APID

			if err := decodeIE(r, &v); err != nil {
				return err
			}

			m.ENBUES1APID = &v

			return nil
		},
		Encode: func(m *ConnectionEstablishmentIndication) (per.Marshaler, bool) {
			if m.ENBUES1APID == nil {
				return nil, false
			}

			return m.ENBUES1APID, true
		},
	},
	apimpl.OptionalIE(IDUERadioCapability, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **UERadioCapability { return &m.UERadioCapability }),
	apimpl.OptionalIE(IDEnhancedCoverageRestricted, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **EnhancedCoverageRestricted {
		return &m.EnhancedCoverageRestricted
	}),
	apimpl.OptionalIE(IDDLCPSecurityInformation, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **DLCPSecurityInformation {
		return &m.DLCPSecurityInformation
	}),
	apimpl.OptionalIE(IDCEModeBRestricted, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **CEModeBRestricted { return &m.CEModeBRestricted }),
	apimpl.OptionalIE(IDEndIndication, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **EndIndication { return &m.EndIndication }),
	apimpl.OptionalIE(IDSubscriptionBasedUEDifferentiationInfo, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **SubscriptionBasedUEDifferentiationInfo {
		return &m.SubscriptionBasedUEDifferentiationInfo
	}),
	apimpl.OptionalIE(IDUELevelQoSParameters, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **ERABLevelQoSParameters { return &m.UELevelQoSParameters }),
	apimpl.OptionalIE(IDUERadioCapabilityID, CriticalityReject, func(m *ConnectionEstablishmentIndication) **UERadioCapabilityID { return &m.UERadioCapabilityID }),
	apimpl.OptionalIE(IDMaskedIMEISV, CriticalityIgnore, func(m *ConnectionEstablishmentIndication) **MaskedIMEISV { return &m.MaskedIMEISV }),
	{
		ID: IDCoarseUELocation, Presence: presenceOptional, Criticality: CriticalityIgnore,
		Decode: func(m *ConnectionEstablishmentIndication, r *per.Reader, enc per.Encoding) error {
			return decodeOptionalIE(r, &m.CoarseUELocation)
		},
		Encode: func(m *ConnectionEstablishmentIndication) (per.Marshaler, bool) {
			return optionalIE(m.CoarseUELocation)
		},
	},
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
