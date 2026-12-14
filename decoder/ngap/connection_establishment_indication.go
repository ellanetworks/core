// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package ngap

import (
	"fmt"

	"github.com/ellanetworks/core/ngap"
)

func buildConnectionEstablishmentIndication(value []byte) NGAPMessageValue {
	m, err := ngap.ParseConnectionEstablishmentIndication(value)
	if err != nil {
		return NGAPMessageValue{Error: fmt.Sprintf("parse Connection Establishment Indication: %v", err)}
	}

	ies := []IE{
		ie(ngap.IDAMFUENGAPID, ngap.CriticalityReject, int64(m.AMFUENGAPID)),
		ie(ngap.IDRANUENGAPID, ngap.CriticalityReject, int64(m.RANUENGAPID)),
	}

	ies = appendTyped(ies, []typedIE{
		{ngap.IDUERadioCapability, ngap.CriticalityIgnore, m.UERadioCapability},
		{ngap.IDEndIndication, ngap.CriticalityIgnore, m.EndIndication},
		{ngap.IDSNSSAI, ngap.CriticalityIgnore, m.SNSSAI},
		{ngap.IDAllowedNSSAI, ngap.CriticalityIgnore, m.AllowedNSSAI},
		{ngap.IDUEDifferentiationInfo, ngap.CriticalityIgnore, m.UEDifferentiationInfo},
		{ngap.IDDLCPSecurityInformation, ngap.CriticalityIgnore, m.DLCPSecurityInformation},
		{ngap.IDNBIoTUEPriority, ngap.CriticalityIgnore, m.NBIoTUEPriority},
		{ngap.IDEnhancedCoverageRestriction, ngap.CriticalityIgnore, m.EnhancedCoverageRestriction},
		{ngap.IDCEmodeBrestricted, ngap.CriticalityIgnore, m.CEmodeBrestricted},
		{ngap.IDUERadioCapabilityID, ngap.CriticalityReject, m.UERadioCapabilityID},
		{ngap.IDMaskedIMEISV, ngap.CriticalityIgnore, m.MaskedIMEISV},
		{ngap.IDOldAMF, ngap.CriticalityReject, m.OldAMF},
		{ngap.IDPartiallyAllowedNSSAI, ngap.CriticalityIgnore, m.PartiallyAllowedNSSAI},
		{ngap.IDExtendedOldAMF, ngap.CriticalityIgnore, m.ExtendedOldAMF},
	})

	return NGAPMessageValue{IEs: wireOrder(value, append(ies, unmodeledIEs(m.UnknownIEs())...))}
}
