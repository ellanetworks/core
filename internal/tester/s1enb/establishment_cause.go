// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
)

type emmProcedure uint8

const (
	emmAttach emmProcedure = iota
	emmTrackingAreaUpdate
	emmServiceRequest
)

type accessAttempt struct {
	procedure emmProcedure
	emergency bool
	paging    bool
}

func (a accessAttempt) rrcEstablishmentCause() s1ap.RRCEstablishmentCause {
	switch {
	case a.emergency:
		return s1ap.RRCCauseEmergency
	case a.procedure == emmAttach:
		return s1ap.RRCCauseMOSignalling
	case a.paging:
		return s1ap.RRCCauseMTAccess
	case a.procedure == emmServiceRequest:
		return s1ap.RRCCauseMOData
	default:
		return s1ap.RRCCauseMOSignalling
	}
}

func (ue *UE) attachAttempt() accessAttempt {
	return accessAttempt{procedure: emmAttach, emergency: ue.attachType == eps.AttachTypeEPSEmergency}
}

func (ue *UE) trackingAreaUpdateAttempt() accessAttempt {
	return accessAttempt{procedure: emmTrackingAreaUpdate, emergency: ue.emergencyBearer != 0}
}

func serviceRequestAttempt(answeringPage bool, opts *ServiceRequestOpts) accessAttempt {
	return accessAttempt{
		procedure: emmServiceRequest,
		emergency: opts != nil && opts.EmergencyBearerServices,
		paging:    answeringPage,
	}
}
