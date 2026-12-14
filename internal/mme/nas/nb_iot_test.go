// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"testing"

	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/nas/eps"
)

func TestNBIoTAttachAcceptForSMSOnly(t *testing.T) {
	m := newTestMME(t)
	m.SMS = &fakeSMSHandler{allowed: true}
	ue, _ := securedUE(t, m)
	ue.SetNBIoTForTest(true)

	drx := eps.NBS1DRXParameter(3)
	ue.Conn().SMSOnlyRequested = true
	ue.Conn().PowerSavingRequest = mme.PowerSavingRequest{PowerSavingRequest: eps.PowerSavingRequest{NBS1DRX: &drx}}

	accept := smsAttachAccept(t, m, ue)

	if accept.EPSAttachResult != eps.AttachResultEPS {
		t.Fatalf("EPS attach result = %s, want EPS only", accept.EPSAttachResult)
	}

	if accept.AdditionalUpdateResult == nil || *accept.AdditionalUpdateResult != eps.AdditionalUpdateResultSMSOnly || accept.LAI != nil || accept.Cause != nil {
		t.Fatalf("additional update result = %v, LAI = %v, cause = %v, want SMS only alone", accept.AdditionalUpdateResult, accept.LAI, accept.Cause)
	}

	if !ue.SMSOnly() {
		t.Fatal("the UE context does not record the SMS-only grant")
	}

	if accept.NBS1DRX == nil || *accept.NBS1DRX != drx {
		t.Fatalf("negotiated DRX parameter in NB-S1 mode = %v, want %d", accept.NBS1DRX, drx)
	}

	if accept.NetworkFeatureSupport == nil || accept.NetworkFeatureSupport.EMCBS || accept.NetworkFeatureSupport.IMSVoPS {
		t.Fatalf("EPS network feature support %+v, want neither emergency bearer services nor IMS voice", accept.NetworkFeatureSupport)
	}
}

func TestNBIoTAttachAcceptWithoutSMS(t *testing.T) {
	m := newTestMME(t)
	m.SMS = &fakeSMSHandler{allowed: false}
	ue, _ := securedUE(t, m)
	ue.SetNBIoTForTest(true)
	ue.Conn().SMSOnlyRequested = true

	accept := smsAttachAccept(t, m, ue)

	if accept.EPSAttachResult != eps.AttachResultEPS || accept.AdditionalUpdateResult != nil {
		t.Fatalf("attach result = %s, additional update result = %v, want EPS only", accept.EPSAttachResult, accept.AdditionalUpdateResult)
	}

	if accept.SMSServicesStatus == nil || *accept.SMSServicesStatus != eps.SMSServicesNotAvailable {
		t.Fatalf("SMS services status = %v, want SMS services not available", accept.SMSServicesStatus)
	}
}

func TestNBIoTAttachAcceptWithoutSMSFunction(t *testing.T) {
	m := newTestMME(t)
	ue, _ := securedUE(t, m)
	ue.SetNBIoTForTest(true)
	ue.Conn().SMSOnlyRequested = true

	accept := smsAttachAccept(t, m, ue)

	if accept.SMSServicesStatus == nil || *accept.SMSServicesStatus != eps.SMSServicesNotAvailableInPLMN {
		t.Fatalf("SMS services status = %v, want SMS services not available in this PLMN", accept.SMSServicesStatus)
	}
}

func TestNBIoTTrackingAreaUpdateAcceptForSMSOnly(t *testing.T) {
	m := newTestMME(t)
	m.SMS = &fakeSMSHandler{allowed: true}
	ue, _ := securedUE(t, m)
	ue.SetNBIoTForTest(true)

	operator, err := m.Operator(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	drx := eps.NBS1DRXParameter(1)

	accept, err := buildTrackingAreaUpdateAccept(t.Context(), m, ue, operator, tauAcceptOptions{
		powerSaving: mme.PowerSavingRequest{PowerSavingRequest: eps.PowerSavingRequest{NBS1DRX: &drx}},
		updateType:  eps.EPSUpdateTypeTA,
		smsOnly:     true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if accept.EPSUpdateResult != eps.EPSUpdateResultTA {
		t.Fatalf("EPS update result = %d, want TA updated", accept.EPSUpdateResult)
	}

	if accept.AdditionalUpdateResult == nil || *accept.AdditionalUpdateResult != eps.AdditionalUpdateResultSMSOnly || accept.LAI != nil {
		t.Fatalf("additional update result = %v, LAI = %v, want SMS only alone", accept.AdditionalUpdateResult, accept.LAI)
	}

	if accept.NBS1DRX == nil || *accept.NBS1DRX != drx {
		t.Fatalf("negotiated DRX parameter in NB-S1 mode = %v, want %d", accept.NBS1DRX, drx)
	}
}
