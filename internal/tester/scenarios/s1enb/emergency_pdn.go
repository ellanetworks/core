// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"context"
	"fmt"

	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/spf13/pflag"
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
		BindFlags: func(fs *pflag.FlagSet) any { return struct{}{} },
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

func runS1ENBEmergencyPDN(_ context.Context, env scenarios.Env, _ any) error {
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
