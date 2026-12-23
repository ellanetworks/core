// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"context"
	"fmt"

	"github.com/ellanetworks/core/internal/tester/s1enb"
	"github.com/ellanetworks/core/internal/tester/scenarios"
)

const (
	emergencyPDNIMSI    = "001017271246951"
	emergencyAPN        = "sos"
	emergencyUEIPv4Pool = "10.48.0.0/24"
	emergencyUEIPv6Pool = "fd58::/48"
)

func init() {
	scenarios.Register(scenarios.Scenario{
		Name:      "s1enb/emergency_pdn",
		BindFlags: scenarios.BindEmergencySessionFlags,
		Run:       runS1ENBEmergencyPDN,
		Fixture:   fixtureS1ENBEmergencyPDN,
	})
}

func fixtureS1ENBEmergencyPDN(env scenarios.Env) scenarios.FixtureSpec {
	return scenarios.FixtureSpec{
		DataNetworks:   []scenarios.DataNetworkSpec{scenarios.EmergencyDataNetwork(env, emergencyAPN, emergencyUEIPv4Pool, emergencyUEIPv6Pool)},
		Subscribers:    []scenarios.SubscriberSpec{scenarios.DefaultSubscriberWith(emergencyPDNIMSI, "")},
		PCSCFAddresses: scenarios.PCSCFAddresses,
	}
}

func runS1ENBEmergencyPDN(_ context.Context, env scenarios.Env, raw any) error {
	p, _ := raw.(*scenarios.EmergencySessionParams)

	k, opc, err := defaultKeyAndOPc()
	if err != nil {
		return err
	}

	e, err := startENB(env)
	if err != nil {
		return fmt.Errorf("start S1 eNB: %w", err)
	}

	defer func() { _ = e.Close() }()

	ue := e.NewUE(emergencyPDNIMSI, k, opc)
	ue.RequestPDNType(env.PDUSessionType())
	ue.RequestPCSCFAddresses()

	res, err := e.Attach(ue, attachTimeout)
	if err != nil {
		return fmt.Errorf("attach: %w", err)
	}

	if !res.EMCBS {
		return fmt.Errorf("attach accept without EMC BS")
	}

	if p.FromIdle {
		if res, err = emergencyServiceRequestFromIdle(e, ue, res); err != nil {
			return err
		}
	}

	pdn, err := e.OpenEmergencyPDN(ue, res.MMEUES1APID, res.ENBUES1APID, env.PDUSessionType(), attachTimeout)
	if err != nil {
		return fmt.Errorf("open the emergency PDN connection: %w", err)
	}

	exp := familyExpect(env, emergencyAPN, emergencyUEIPv4Pool)
	exp.QCI, exp.ARP, exp.RequireGUTI = 5, 1, false
	exp.SessAmbrUplinkBps, exp.SessAmbrDownlinkBps = 960_000, 960_000

	if err := assertPDN(pdn, exp); err != nil {
		return fmt.Errorf("emergency PDN connection: %w", err)
	}

	if err := scenarios.CheckPCSCFAddresses(pdn.PCSCF, scenarios.ExpectedPCSCFAddresses(env)); err != nil {
		return fmt.Errorf("emergency PDN connection: %w", err)
	}

	return nil
}

func emergencyServiceRequestFromIdle(e *s1enb.ENB, ue *s1enb.UE, attached *s1enb.AttachResult) (*s1enb.AttachResult, error) {
	if attached.GUTI == nil {
		return nil, fmt.Errorf("attach completed without a GUTI")
	}

	if err := e.ReleaseContext(attached.MMEUES1APID, attached.ENBUES1APID, s1enb.CauseUserInactivity, releaseTimeout); err != nil {
		return nil, fmt.Errorf("release to ECM-IDLE: %w", err)
	}

	sr, err := e.ServiceRequest(ue, attached.GUTI, attachTimeout, &s1enb.ServiceRequestOpts{EmergencyBearerServices: true})
	if err != nil {
		return nil, fmt.Errorf("service request for emergency bearer services: %w", err)
	}

	v := *attached
	v.MMEUES1APID, v.ENBUES1APID = sr.MMEUES1APID, sr.ENBUES1APID
	v.UpfAddress, v.ULTEID, v.DLTEID = sr.UpfAddress, sr.ULTEID, sr.DLTEID

	if sr.GUTI != nil {
		v.GUTI = sr.GUTI
	}

	return &v, nil
}
