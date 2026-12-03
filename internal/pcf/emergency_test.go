// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package pcf_test

import (
	"context"
	"slices"
	"testing"

	"github.com/ellanetworks/core/diameter/rx"
	"github.com/ellanetworks/core/diameter/tgpp"
	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/pcf"
	"github.com/ellanetworks/core/internal/smf"
	"go.uber.org/zap"
)

func newEmergencyPCF(t *testing.T) (*pcf.PCF, *notifyingEnforcer) {
	t.Helper()

	p := pcf.New(policyStore{}, zap.NewNop())
	establish(t, p, testRef, smf.PolicyContext{Supi: supi(t, "001010000000001"), Dnn: "sos", IMS: true, Emergency: true, IPv4: testUEv4})

	n := &notifyingEnforcer{pcf: p, decisions: make(chan *smf.PolicyDecision, 8)}
	p.SetEnforcer(n)
	n.revision = n.probe(t)

	return p, n
}

func TestEmergencyCallGetsTheEmergencyARP(t *testing.T) {
	p, n := newEmergencyPCF(t)

	r := callAAR(50000, rx.ServiceInfoFinal)
	r.ServiceURN = "sos.police"

	requireResult(t, aa(t, p, "af;sos", r), success)

	d := n.next(t)
	if len(d.Rules) != 1 || d.Rules[0].QCI != models.EmergencyVoice5QI || d.Rules[0].ARP != models.EmergencyARP {
		t.Fatalf("rules %+v, want one voice rule at QCI 1 with the emergency ARP", d.Rules)
	}
}

func TestEmergencyDataNetworkRefusesNonEmergencySessions(t *testing.T) {
	p, _ := newEmergencyPCF(t)

	for name, urn := range map[string]string{"no Service-URN": "", "another service": "counseling"} {
		r := callAAR(50000, rx.ServiceInfoFinal)
		r.ServiceURN = urn

		ans := aa(t, p, "af;"+name, r)
		requireResult(t, ans, tgpp.Experimental(tgpp.ResultUnauthorizedNonEmergencySession))
	}
}

func TestServiceURNChangesNothingElsewhere(t *testing.T) {
	p, n := newEnforcedPCF(t)

	r := callAAR(50000, rx.ServiceInfoFinal)
	r.ServiceURN = "sos"

	requireResult(t, aa(t, p, "af;sos", r), success)

	d := n.next(t)
	if len(d.Rules) != 1 || d.Rules[0].ARP.PriorityLevel != 2 {
		t.Fatalf("rules %+v, want the normal voice ARP 2", d.Rules)
	}
}

type fixedIdentities struct{}

func (fixedIdentities) Identities(context.Context, etsi.SUPI) (string, string) {
	return "15550001", "3569380356438901"
}

func TestEmergencyAAACarriesTheCallerIdentities(t *testing.T) {
	p, _ := newEmergencyPCF(t)
	p.SetIdentities(fixedIdentities{})

	r := callAAR(50000, rx.ServiceInfoFinal)
	r.ServiceURN = "sos"
	r.AFRequestedData = rx.AFRequestedEPCLevelIdentities

	ans := aa(t, p, "af;sos", r)
	requireResult(t, ans, success)

	a, err := rx.ParseAAAnswer(ans)
	if err != nil {
		t.Fatalf("parse AAA: %v", err)
	}

	want := []rx.SubscriptionID{{Type: rx.SubscriptionIDIMSI, Data: "001010000000001"}, {Type: rx.SubscriptionIDE164, Data: "15550001"}}
	if !slices.Equal(a.SubscriptionIDs, want) || a.UserEquipmentInfo == nil ||
		a.UserEquipmentInfo.Type != rx.UserEquipmentIMEISV || string(a.UserEquipmentInfo.Value) != "3569380356438901" {
		t.Fatalf("AAA identities %+v, %+v, want the IMSI, MSISDN and IMEISV", a.SubscriptionIDs, a.UserEquipmentInfo)
	}
}
