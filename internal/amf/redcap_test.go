// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"testing"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/roaming/wire"
)

func redCapUE() *UeContext {
	ue := NewUeContext()

	ue.mu.Lock()
	ue.setRadioAccessLocked(false, false, true)
	ue.mu.Unlock()

	return ue
}

func TestRedCapRATType(t *testing.T) {
	ue := redCapUE()

	if got := ue.RATType(); got != wire.RatNRRedCap {
		t.Fatalf("RAT type %v, want NR RedCap", got)
	}

	ue.SetLocation(models.UserLocation{EutraLocation: &models.EutraLocation{}}, models.Tai{})

	if got := ue.RATType(); got != wire.RatEUTRA {
		t.Fatalf("RAT type %v on E-UTRA, want E-UTRA", got)
	}
}

func TestRedCapIndicationClearedByANewConnection(t *testing.T) {
	ue := redCapUE()

	ue.mu.Lock()
	ue.setRadioAccessLocked(false, false, false)
	ue.mu.Unlock()

	if got := ue.RATType(); got != wire.RatNR {
		t.Fatalf("RAT type %v, want NR", got)
	}
}

func TestRedCapIndicationFromHandover(t *testing.T) {
	ue := NewUeContext()
	ue.MarkRedCap()

	if got := ue.RATType(); got != wire.RatNRRedCap {
		t.Fatalf("RAT type %v, want NR RedCap", got)
	}
}

func TestRedCapRATRestriction(t *testing.T) {
	ue := redCapUE()

	if r := hplmnSubscriptionRestriction(&wire.AccessAndMobilitySubscriptionData{RatRestrictions: []wire.RatType{wire.RatNR}}, ue.RATType()); r != nil {
		t.Fatalf("an NR restriction rejected a RedCap UE: %+v", r)
	}

	if r := hplmnSubscriptionRestriction(&wire.AccessAndMobilitySubscriptionData{RatRestrictions: []wire.RatType{wire.RatNRRedCap}}, ue.RATType()); r == nil {
		t.Fatal("an NR RedCap restriction admitted a RedCap UE")
	}
}
