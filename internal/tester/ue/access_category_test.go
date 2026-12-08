// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package ue

import (
	"testing"

	"github.com/ellanetworks/core/internal/tester/air"
	"github.com/ellanetworks/core/internal/tester/logger"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
	"go.uber.org/zap/zapcore"
)

func TestRRCEstablishmentCauseFollowsTheAccessCategory(t *testing.T) {
	tests := []struct {
		category accessCategory
		nr       ngap.RRCEstablishmentCause
		eutra    ngap.RRCEstablishmentCause
	}{
		{accessCategoryMTAccess, ngap.RRCCauseMTAccess, ngap.RRCCauseMTAccess},
		{accessCategoryEmergency, ngap.RRCCauseEmergency, ngap.RRCCauseEmergency},
		{accessCategoryMOSignalling, ngap.RRCCauseMOSignalling, ngap.RRCCauseMOSignalling},
		{accessCategoryMOMMTelVoice, ngap.RRCCauseMOVoiceCall, ngap.RRCCauseMOVoiceCall},
		{accessCategoryMOMMTelVideo, ngap.RRCCauseMOVideoCall, ngap.RRCCauseMOVoiceCall},
		{accessCategoryMOSMSAndSMSoIP, ngap.RRCCauseMOSMS, ngap.RRCCauseMOData},
		{accessCategoryMOData, ngap.RRCCauseMOData, ngap.RRCCauseMOData},
		{accessCategoryMOIMSRegistration, ngap.RRCCauseMOData, ngap.RRCCauseMOData},
	}

	for _, tt := range tests {
		if got := rrcEstablishmentCause(air.RATNR, tt.category); got != tt.nr {
			t.Errorf("NR, access category %d: cause %d, want %d", tt.category, got, tt.nr)
		}

		if got := rrcEstablishmentCause(air.RATEUTRA, tt.category); got != tt.eutra {
			t.Errorf("E-UTRA, access category %d: cause %d, want %d", tt.category, got, tt.eutra)
		}
	}
}

func TestRegistrationAccessCategory(t *testing.T) {
	tests := []struct {
		registration fgs.RegistrationType
		want         accessCategory
	}{
		{fgs.RegistrationTypeInitial, accessCategoryMOSignalling},
		{fgs.RegistrationTypeMobilityUpdating, accessCategoryMOSignalling},
		{fgs.RegistrationTypePeriodicUpdating, accessCategoryMOSignalling},
		{fgs.RegistrationTypeEmergency, accessCategoryEmergency},
	}

	for _, tt := range tests {
		if got := registrationAccessCategory(tt.registration); got != tt.want {
			t.Errorf("%s: access category %d, want %d", tt.registration, got, tt.want)
		}
	}
}

func TestServiceRequestAccessCategory(t *testing.T) {
	tests := []struct {
		service fgs.ServiceType
		want    accessCategory
	}{
		{fgs.ServiceTypeMobileTerminatedServices, accessCategoryMTAccess},
		{fgs.ServiceTypeEmergencyServices, accessCategoryEmergency},
		{fgs.ServiceTypeEmergencyServicesFallback, accessCategoryEmergency},
		{fgs.ServiceTypeSignalling, accessCategoryMOData},
		{fgs.ServiceTypeData, accessCategoryMOData},
		{fgs.ServiceTypeElevatedSignalling, accessCategoryMOData},
		{fgs.ServiceTypeHighPriorityAccess, accessCategoryMOData},
	}

	for _, tt := range tests {
		if got := serviceRequestAccessCategory(tt.service); got != tt.want {
			t.Errorf("%s: access category %d, want %d", tt.service, got, tt.want)
		}
	}
}

type initialUECapture struct {
	rat   air.RAT
	cause ngap.RRCEstablishmentCause
}

func (c *initialUECapture) SendUplinkNAS([]byte, int64, int64) error { return nil }

func (c *initialUECapture) SendInitialUEMessage(_ []byte, _ int64, _ []byte, cause ngap.RRCEstablishmentCause) error {
	c.cause = cause

	return nil
}

func (c *initialUECapture) RAT() air.RAT { return c.rat }

func TestEmergencyServiceRequestFromIdleCarriesTheEmergencyCause(t *testing.T) {
	logger.Init(zapcore.ErrorLevel)

	for _, rat := range []air.RAT{air.RATNR, air.RATEUTRA} {
		radio := &initialUECapture{rat: rat, cause: ngap.RRCCauseMOData}
		u := &UE{UeSecurity: goldenUESecurity(), Gnb: radio}

		if err := u.SendServiceRequest(1, [16]bool{1: true}, uint8(fgs.ServiceTypeEmergencyServices)); err != nil {
			t.Fatalf("send Service Request: %v", err)
		}

		if radio.cause != ngap.RRCCauseEmergency {
			t.Errorf("RAT %d: cause %d, want emergency", rat, radio.cause)
		}
	}
}
