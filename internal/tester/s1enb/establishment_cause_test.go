// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"testing"

	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
)

func TestRRCEstablishmentCauseFollowsTheNASProcedure(t *testing.T) {
	tests := []struct {
		name    string
		attempt accessAttempt
		want    s1ap.RRCEstablishmentCause
	}{
		{"attach", accessAttempt{procedure: emmAttach}, s1ap.RRCCauseMOSignalling},
		{"emergency attach", accessAttempt{procedure: emmAttach, emergency: true}, s1ap.RRCCauseEmergency},
		{"tracking area update", accessAttempt{procedure: emmTrackingAreaUpdate}, s1ap.RRCCauseMOSignalling},
		{"tracking area update answering a page", accessAttempt{procedure: emmTrackingAreaUpdate, paging: true}, s1ap.RRCCauseMTAccess},
		{"tracking area update with an emergency PDN connection", accessAttempt{procedure: emmTrackingAreaUpdate, emergency: true}, s1ap.RRCCauseEmergency},
		{"service request", accessAttempt{procedure: emmServiceRequest}, s1ap.RRCCauseMOData},
		{"service request answering a page", accessAttempt{procedure: emmServiceRequest, paging: true}, s1ap.RRCCauseMTAccess},
		{"service request for emergency bearer services", accessAttempt{procedure: emmServiceRequest, emergency: true}, s1ap.RRCCauseEmergency},
	}

	for _, tt := range tests {
		if got := tt.attempt.rrcEstablishmentCause(); got != tt.want {
			t.Errorf("%s: cause %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestAttachAttemptIsEmergencyForAnEmergencyAttach(t *testing.T) {
	ue := &UE{attachType: eps.AttachTypeEPS}
	if ue.attachAttempt().emergency {
		t.Error("EPS attach counted as an emergency attach")
	}

	ue.attachType = eps.AttachTypeEPSEmergency
	if !ue.attachAttempt().emergency {
		t.Error("EPS emergency attach not counted as an emergency attach")
	}
}

func TestTrackingAreaUpdateAttemptFollowsTheEmergencyPDNConnection(t *testing.T) {
	ue := &UE{}
	if ue.trackingAreaUpdateAttempt().emergency {
		t.Error("tracking area update without an emergency PDN connection counted as emergency")
	}

	ue.emergencyBearer = 6
	if !ue.trackingAreaUpdateAttempt().emergency {
		t.Error("tracking area update with an emergency PDN connection not counted as emergency")
	}

	_, _ = ue.buildDeactivateEPSBearerContextAccept(6, 0)

	if ue.emergencyBearer != 0 {
		t.Error("the emergency PDN connection outlived the deactivation of its bearer")
	}
}

func TestServiceRequestAttempt(t *testing.T) {
	if a := serviceRequestAttempt(false, nil); a.emergency || a.paging {
		t.Errorf("plain service request %+v", a)
	}

	if a := serviceRequestAttempt(true, nil); !a.paging {
		t.Errorf("service request answering a page %+v, want paging", a)
	}

	if a := serviceRequestAttempt(false, &ServiceRequestOpts{EmergencyBearerServices: true}); !a.emergency {
		t.Errorf("service request for emergency bearer services %+v, want emergency", a)
	}
}
