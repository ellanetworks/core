// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"context"
	"errors"
	"fmt"

	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/spf13/pflag"
)

const (
	imsEmergencyAPN    = "sos"
	imsEmergencyPool   = "10.63.0.0/24"
	imsEmergencyV6Pool = "fd63::/48"
)

var imsEmergencyCaller = scenarios.IMSSubscriber("001017400000040", "+15557400040")

func init() {
	scenarios.Register(scenarios.Scenario{
		Name:      "ims/4g_emergency_call",
		BindFlags: func(fs *pflag.FlagSet) any { return struct{}{} },
		Run: func(ctx context.Context, env scenarios.Env, _ any) error {
			return runIMSEmergencyCall(ctx, env)
		},
		Fixture: func(env scenarios.Env) scenarios.FixtureSpec {
			emergency := "sim_required"

			f := scenarios.IMSFixture(env, imsEmergencyCaller)
			f.DataNetworks = append(f.DataNetworks, scenarios.DataNetworkSpec{
				Name: imsEmergencyAPN, IPv4Pool: imsEmergencyPool, DNS: scenarios.DefaultDNS, MTU: scenarios.DefaultMTU,
				Emergency: &emergency, Slice: scenarios.DefaultSliceName,
			})

			return f
		},
	})
}

func runIMSEmergencyCall(ctx context.Context, env scenarios.Env) error {
	k, opc, err := defaultKeyAndOPc()
	if err != nil {
		return err
	}

	e, err := startENBWithDatapath(env)
	if err != nil {
		return fmt.Errorf("start S1 eNB: %w", err)
	}

	defer func() { _ = e.Close() }()

	tunIface := imsTunIface + "sos"

	att, err := attachAndTunnelIMSUE(env, e, imsEmergencyCaller, k, opc, tunIface, imsEmergencyAPN, imsEmergencyPool, imsEmergencyV6Pool)
	if err != nil {
		return err
	}

	defer e.CloseTunnel(att.res.DLTEID)

	if att.res.QCI != 5 || att.res.ARP != 1 {
		return fmt.Errorf("emergency PDN connection at QCI %d, ARP %d, want QCI 5, ARP 1", att.res.QCI, att.res.ARP)
	}

	pcscf, err := scenarios.SelectPCSCF(att.res.PCSCF, false)
	if err != nil {
		return err
	}

	unroute, err := scenarios.RouteFromUE(tunIface, att.local, pcscf, imsRouteTable)
	if err != nil {
		return err
	}

	defer unroute()

	u := imsCallUE{ue: att.ue, res: att.res, internet: att.internet, emergency: true}
	bearers := expectVoiceBearers(e, []imsCallUE{u})

	answered := func(ctx context.Context) error {
		select {
		case b, ok := <-bearers.active[0]:
			if !ok || b == nil {
				return errors.New("no emergency voice bearer")
			}

			return nil
		case <-ctx.Done():
			return fmt.Errorf("no emergency voice bearer: %w", ctx.Err())
		}
	}

	ep := scenarios.IMSEndpoint{Subscriber: imsEmergencyCaller, PCSCF: pcscf, Local: att.local}

	if err := scenarios.RequireEmergencyCallToPSAP(ctx, ep, scenarios.IMSTransports[0], answered); err != nil {
		return errors.Join(err, bearers.wait())
	}

	return bearers.wait()
}
