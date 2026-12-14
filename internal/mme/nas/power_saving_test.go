// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
)

func TestAttachAcceptGrantsPowerSaving(t *testing.T) {
	m := newTestMME(t)
	ue, _ := securedUE(t, m)
	testPDN(ue).PdnType = eps.PDNTypeIPv4
	testPDN(ue).UeIP = testUEIP

	t3324 := nas.GPRSTimer2{Unit: nas.GPRSTimer2Unit1Minute, Value: 1}
	ext := nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit1Hour, Value: 3}
	edrx := nas.ExtendedDRXParameters{PagingTimeWindow: 1, Value: 9}

	ue.Conn().PowerSavingRequest = mme.PowerSavingRequest{
		PowerSavingRequest:    eps.PowerSavingRequest{T3324: &t3324, T3412Extended: &ext, ExtendedDRX: &edrx},
		ExtendedPeriodicTimer: true,
	}

	wire, err := buildProtectedAttachAccept(context.Background(), m, ue, models.EPSBearer{QoS: models.EPSBearerQoS{QCI: 9}, MTU: 1400})
	if err != nil {
		t.Fatal(err)
	}

	plain, err := unprotected(eps.Unprotect(wire, nas.MakeCount(0, wire[5]), nas.DirectionDownlink, mustSecurityContext(t, ue.EIA(), ue.EEA(), ue.KnasIntForTest(), ue.KnasEncForTest())))
	if err != nil {
		t.Fatal(err)
	}

	accept, err := eps.ParseAttachAccept(plain)
	if err != nil {
		t.Fatal(err)
	}

	want := eps.PowerSavingGrant{T3412Extended: &ext, T3324: &t3324, ExtendedDRX: &edrx}
	if !reflect.DeepEqual(accept.PowerSavingGrant, want) {
		t.Fatalf("Attach Accept power saving %+v, want %+v", accept.PowerSavingGrant, want)
	}

	ps := ue.PowerSaving()
	if ps.ActiveTime == nil || *ps.ActiveTime != time.Minute || ps.PeriodicTAU != 3*time.Hour || ps.ExtendedDRX == nil {
		t.Fatalf("stored power saving %+v, want the granted values", ps)
	}
}

func TestTrackingAreaUpdateAcceptCarriesTimers(t *testing.T) {
	m := newTestMME(t)
	ue, _ := securedUE(t, m)

	served, err := m.ServedTAIs(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	ue.AllocateRegistrationArea(served)

	operator, err := m.Operator(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	t3324 := nas.GPRSTimer2{Unit: nas.GPRSTimer2Unit2Seconds, Value: 10}

	accept, err := buildTrackingAreaUpdateAccept(t.Context(), m, ue, operator, tauAcceptOptions{
		powerSaving: mme.PowerSavingRequest{PowerSavingRequest: eps.PowerSavingRequest{T3324: &t3324}},
		updateType:  eps.EPSUpdateTypeTA,
	})
	if err != nil {
		t.Fatal(err)
	}

	if accept.T3412 == nil {
		t.Fatal("Tracking Area Update Accept without T3412")
	}

	if d, ok := accept.T3412.Duration(); !ok || d != mme.T3412PeriodicTAU {
		t.Fatalf("T3412 %v, want %v", d, mme.T3412PeriodicTAU)
	}

	if accept.T3324 == nil || *accept.T3324 != t3324 || accept.T3412Extended != nil {
		t.Fatalf("power saving grant %+v, want T3324 only", accept.PowerSavingGrant)
	}
}
