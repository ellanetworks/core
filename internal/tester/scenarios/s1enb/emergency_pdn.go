// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/spf13/pflag"
)

const (
	emergencyPDNIMSI    = "001017271246951"
	emergencyAPN        = "sos"
	emergencyUEIPv4Pool = "10.48.0.0/24"
)

func init() {
	scenarios.Register(scenarios.Scenario{
		Name:      "s1enb/emergency_pdn",
		BindFlags: func(fs *pflag.FlagSet) any { return struct{}{} },
		Run:       runS1ENBEmergencyPDN,
		Fixture:   fixtureS1ENBEmergencyPDN,
	})
}

func fixtureS1ENBEmergencyPDN(scenarios.Env) scenarios.FixtureSpec {
	emergency := "sim_required"

	return scenarios.FixtureSpec{
		DataNetworks: []scenarios.DataNetworkSpec{{
			Name: emergencyAPN, IPv4Pool: emergencyUEIPv4Pool, DNS: scenarios.DefaultDNS, MTU: scenarios.DefaultMTU,
			Emergency: &emergency, Slice: scenarios.DefaultSliceName,
		}},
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
	ue.RequestPDNType(uint8(eps.PDNTypeIPv4))
	ue.RequestPCSCFAddresses()

	res, err := e.Attach(ue, attachTimeout)
	if err != nil {
		return fmt.Errorf("attach: %w", err)
	}

	if !res.EMCBS {
		return fmt.Errorf("attach accept without EMC BS")
	}

	pdn, err := e.OpenEmergencyPDN(ue, res.MMEUES1APID, res.ENBUES1APID, uint8(eps.PDNTypeIPv4), attachTimeout)
	if err != nil {
		return fmt.Errorf("open the emergency PDN connection: %w", err)
	}

	if err := assertPDN(pdn, expectedAttach{
		UEIPv4Subnet:        netip.MustParsePrefix(emergencyUEIPv4Pool),
		APN:                 emergencyAPN,
		PDNType:             eps.PDNTypeIPv4,
		QCI:                 5,
		ARP:                 1,
		SessAmbrUplinkBps:   960_000,
		SessAmbrDownlinkBps: 960_000,
	}); err != nil {
		return fmt.Errorf("emergency PDN connection: %w", err)
	}

	if err := scenarios.CheckPCSCFAddresses(pdn.PCSCF, scenarios.ExpectedPCSCFAddresses(env)); err != nil {
		return fmt.Errorf("emergency PDN connection: %w", err)
	}

	return nil
}
