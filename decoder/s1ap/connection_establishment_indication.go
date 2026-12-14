// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1ap

import (
	"fmt"

	"github.com/ellanetworks/core/s1ap"
)

func buildConnectionEstablishmentIndication(value []byte) S1APMessageValue {
	m, err := s1ap.ParseConnectionEstablishmentIndication(value)
	if err != nil {
		return S1APMessageValue{Error: fmt.Sprintf("parse Connection Establishment Indication: %v", err)}
	}

	ies := appendTyped(nil, []typedIE{
		{s1ap.IDMMEUES1APID, s1ap.CriticalityIgnore, m.MMEUES1APID},
		{s1ap.IDENBUES1APID, s1ap.CriticalityIgnore, m.ENBUES1APID},
		{s1ap.IDUERadioCapability, s1ap.CriticalityIgnore, m.UERadioCapability},
		{s1ap.IDEnhancedCoverageRestricted, s1ap.CriticalityIgnore, m.EnhancedCoverageRestricted},
		{s1ap.IDDLCPSecurityInformation, s1ap.CriticalityIgnore, m.DLCPSecurityInformation},
		{s1ap.IDCEModeBRestricted, s1ap.CriticalityIgnore, m.CEModeBRestricted},
		{s1ap.IDEndIndication, s1ap.CriticalityIgnore, m.EndIndication},
		{s1ap.IDSubscriptionBasedUEDifferentiationInfo, s1ap.CriticalityIgnore, m.SubscriptionBasedUEDifferentiationInfo},
		{s1ap.IDUELevelQoSParameters, s1ap.CriticalityIgnore, m.UELevelQoSParameters},
		{s1ap.IDUERadioCapabilityID, s1ap.CriticalityReject, m.UERadioCapabilityID},
		{s1ap.IDMaskedIMEISV, s1ap.CriticalityIgnore, m.MaskedIMEISV},
		{s1ap.IDCoarseUELocation, s1ap.CriticalityIgnore, m.CoarseUELocation},
	})

	ies = appendUnknownIEs(ies, m.UnknownIEs())

	return S1APMessageValue{IEs: wireOrder(value, ies)}
}
