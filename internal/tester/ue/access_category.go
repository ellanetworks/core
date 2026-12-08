// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package ue

import (
	"github.com/ellanetworks/core/internal/tester/air"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
)

type accessCategory uint8

const (
	accessCategoryMTAccess          accessCategory = 0
	accessCategoryEmergency         accessCategory = 2
	accessCategoryMOSignalling      accessCategory = 3
	accessCategoryMOMMTelVoice      accessCategory = 4
	accessCategoryMOMMTelVideo      accessCategory = 5
	accessCategoryMOSMSAndSMSoIP    accessCategory = 6
	accessCategoryMOData            accessCategory = 7
	accessCategoryMOIMSRegistration accessCategory = 9
)

func registrationAccessCategory(t fgs.RegistrationType) accessCategory {
	if t == fgs.RegistrationTypeEmergency {
		return accessCategoryEmergency
	}

	return accessCategoryMOSignalling
}

func serviceRequestAccessCategory(t fgs.ServiceType) accessCategory {
	switch t {
	case fgs.ServiceTypeMobileTerminatedServices:
		return accessCategoryMTAccess
	case fgs.ServiceTypeEmergencyServices, fgs.ServiceTypeEmergencyServicesFallback:
		return accessCategoryEmergency
	default:
		return accessCategoryMOData
	}
}

func rrcEstablishmentCause(rat air.RAT, c accessCategory) ngap.RRCEstablishmentCause {
	switch c {
	case accessCategoryMTAccess:
		return ngap.RRCCauseMTAccess
	case accessCategoryEmergency:
		return ngap.RRCCauseEmergency
	case accessCategoryMOSignalling:
		return ngap.RRCCauseMOSignalling
	case accessCategoryMOMMTelVoice:
		return ngap.RRCCauseMOVoiceCall
	case accessCategoryMOMMTelVideo:
		if rat == air.RATEUTRA {
			return ngap.RRCCauseMOVoiceCall
		}

		return ngap.RRCCauseMOVideoCall
	case accessCategoryMOSMSAndSMSoIP:
		if rat == air.RATEUTRA {
			return ngap.RRCCauseMOData
		}

		return ngap.RRCCauseMOSMS
	default:
		return ngap.RRCCauseMOData
	}
}

func (ue *UE) rrcEstablishmentCause(c accessCategory) ngap.RRCEstablishmentCause {
	return rrcEstablishmentCause(ue.Gnb.RAT(), c)
}
