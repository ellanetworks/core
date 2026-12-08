// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package gnb

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/ellanetworks/core/nas/fgs"
)

const (
	imsEmergencyDNN    = "sos"
	imsEmergencyPool   = "10.63.0.0/24"
	imsEmergencyV6Pool = "fd63::/48"
	imsEmergencyIface  = gtpInterfaceNamePrefix + "sos"
)

var imsEmergencyCaller = scenarios.IMSSubscriber("001018400000030", "+15558400030")

func init() {
	scenarios.Register(scenarios.Scenario{
		Name:      "ims/5g_emergency_call",
		BindFlags: scenarios.BindEmergencyCallFlags,
		Run: func(ctx context.Context, env scenarios.Env, raw any) error {
			p, _ := raw.(*scenarios.EmergencyCallParams)
			return runIMSEmergencyCall(ctx, env, p)
		},
		Fixture: func(env scenarios.Env) scenarios.FixtureSpec {
			f := scenarios.IMSFixture(env, imsEmergencyCaller)
			f.DataNetworks = append(f.DataNetworks, scenarios.EmergencyDataNetwork(env, imsEmergencyDNN, imsEmergencyPool, imsEmergencyV6Pool))

			return f
		},
	})
}

func runIMSEmergencyCall(ctx context.Context, env scenarios.Env, p *scenarios.EmergencyCallParams) error {
	g, err := startGNB(env)
	if err != nil {
		return err
	}

	defer g.Close()

	s := imsEmergencyCaller
	sub := subscriber{IMSI: s.IMSI, Key: s.Key, OPc: s.OPc, SequenceNumber: s.SequenceNumber, ProfileName: s.ProfileName}

	u, err := newSubscriberUE(g, sub, scenarios.DefaultDNN, env.PDUSessionType())
	if err != nil {
		return err
	}

	ranUEID := int64(scenarios.DefaultRANUENGAPID)
	g.AddUE(ranUEID, u)

	registration, err := g.Register(u, ranUEID, scenarios.DefaultPDUSessionID, registrationTimeout)
	if err != nil {
		return fmt.Errorf("registration failed: %w", err)
	}

	if nfs := registration.Accept.NetworkFeatureSupport; nfs == nil || nfs.EMC != 1 {
		return fmt.Errorf("network feature support %+v, want EMC 1", nfs)
	}

	if p.FromIdle {
		if err := emergencyServiceRequestFromIdle(g, u, ranUEID); err != nil {
			return err
		}
	}

	session, err := g.EstablishEmergencyPDUSession(u, ranUEID, imsPDUSessionID, registrationTimeout)
	if err != nil {
		return fmt.Errorf("emergency PDU session: %w", err)
	}

	if err := tunnelIMSSession(env, g, *session, imsEmergencyIface, imsEmergencyV6Pool); err != nil {
		return err
	}

	defer g.CloseTunnel(session.DLTEID)

	local, err := scenarios.UEAddress(imsEmergencyIface, netip.MustParsePrefix(imsEmergencyPool))
	if err != nil {
		return err
	}

	acc, err := fgs.ParsePDUSessionEstablishmentAccept(session.Accept)
	if err != nil || acc.ExtendedPCO == nil {
		return fmt.Errorf("emergency PDU Session Establishment Accept without ePCO: %v", err)
	}

	pcscf, err := scenarios.SelectPCSCF(acc.ExtendedPCO.PCSCFAddresses(), false)
	if err != nil {
		return err
	}

	unroute, err := scenarios.RouteFromUE(imsEmergencyIface, local, pcscf, imsRouteTable)
	if err != nil {
		return err
	}

	defer unroute()

	leg := voiceLeg{gnb: g, ranUEID: ranUEID, session: *session}

	voice := func(ctx context.Context) error {
		qfis, err := awaitVoiceQFIs(ctx, []voiceLeg{leg})
		if err != nil {
			return fmt.Errorf("emergency voice: %w", err)
		}

		params, ok := g.QoSFlowQoS(ranUEID, int64(session.PDUSessionID), qfis[0])
		if !ok || params.PriArp != 1 {
			return fmt.Errorf("emergency voice QoS flow %+v, want ARP 1", params)
		}

		return nil
	}

	ep := scenarios.IMSEndpoint{Subscriber: s, PCSCF: pcscf, Local: local}

	if err := scenarios.RequireEmergencyCallToPSAP(ctx, p.PSAP, ep, scenarios.IMSTransports[0], voice); err != nil {
		return err
	}

	return awaitQoSFlowsReleased(ctx, []voiceLeg{leg})
}
