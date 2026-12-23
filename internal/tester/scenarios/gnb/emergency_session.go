// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package gnb

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/ellanetworks/core/internal/tester/gnb"
	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/ellanetworks/core/internal/tester/testutil/validate"
	"github.com/ellanetworks/core/internal/tester/ue"
	"github.com/ellanetworks/core/nas/fgs"
)

const (
	emergencySessionIMSI = "001017271246950"
	emergencyDNN         = "sos"
	emergencyUEIPv4Pool  = "10.47.0.0/24"
	emergencyUEIPv6Pool  = "fd57::/48"
	emergencyPDUSession  = 2
)

func init() {
	scenarios.Register(scenarios.Scenario{
		Name:      "gnb/emergency_session",
		BindFlags: scenarios.BindEmergencySessionFlags,
		Run: func(ctx context.Context, env scenarios.Env, raw any) error {
			p, _ := raw.(*scenarios.EmergencySessionParams)
			return runEmergencySession(ctx, env, p)
		},
		Fixture: fixtureEmergencySession,
	})
}

func fixtureEmergencySession(env scenarios.Env) scenarios.FixtureSpec {
	return scenarios.FixtureSpec{
		DataNetworks:   []scenarios.DataNetworkSpec{scenarios.EmergencyDataNetwork(env, emergencyDNN, emergencyUEIPv4Pool, emergencyUEIPv6Pool)},
		Subscribers:    []scenarios.SubscriberSpec{scenarios.DefaultSubscriberWith(emergencySessionIMSI, scenarios.DefaultProfileName)},
		PCSCFAddresses: scenarios.PCSCFAddresses,
	}
}

func runEmergencySession(_ context.Context, env scenarios.Env, p *scenarios.EmergencySessionParams) error {
	gNodeB, err := startGNB(env)
	if err != nil {
		return err
	}

	defer gNodeB.Close()

	sub := subscriber{IMSI: emergencySessionIMSI, Key: scenarios.DefaultKey, SequenceNumber: scenarios.DefaultSequenceNumber, OPc: scenarios.DefaultOPC, ProfileName: scenarios.DefaultProfileName}

	newUE, err := newSubscriberUE(gNodeB, sub, scenarios.DefaultDNN, env.PDUSessionType())
	if err != nil {
		return err
	}

	gNodeB.AddUE(scenarios.DefaultRANUENGAPID, newUE)

	registration, err := gNodeB.Register(newUE, scenarios.DefaultRANUENGAPID, scenarios.DefaultPDUSessionID, registrationTimeout)
	if err != nil {
		return fmt.Errorf("registration failed: %v", err)
	}

	if nfs := registration.Accept.NetworkFeatureSupport; nfs == nil || nfs.EMC != 1 {
		return fmt.Errorf("network feature support %+v, want EMC 1 (emergency services in NR)", nfs)
	}

	if p.FromIdle {
		if err := emergencyServiceRequestFromIdle(gNodeB, newUE, scenarios.DefaultRANUENGAPID); err != nil {
			return err
		}
	}

	session, err := gNodeB.EstablishEmergencyPDUSession(newUE, scenarios.DefaultRANUENGAPID, emergencyPDUSession, registrationTimeout)
	if err != nil {
		return fmt.Errorf("emergency PDU session: %v", err)
	}

	err = validate.PDUSessionEstablishmentAccept(session.Accept, &validate.ExpectedPDUSessionEstablishmentAccept{
		PDUSessionID:               emergencyPDUSession,
		PDUSessionType:             fgs.PDUSessionType(env.PDUSessionType()),
		UeIPSubnet:                 netip.MustParsePrefix(emergencyUEIPv4Pool),
		Dnn:                        emergencyDNN,
		Sst:                        scenarios.DefaultSST,
		Sd:                         scenarios.DefaultSD,
		MaximumBitRateUplinkMbps:   1,
		MaximumBitRateDownlinkMbps: 1,
		Qfi:                        1,
		FiveQI:                     5,
	})
	if err != nil {
		return fmt.Errorf("emergency PDU session: %v", err)
	}

	acc, err := fgs.ParsePDUSessionEstablishmentAccept(session.Accept)
	if err != nil {
		return fmt.Errorf("parse emergency PDU Session Establishment Accept: %v", err)
	}

	var pcscf []netip.Addr
	if acc.ExtendedPCO != nil {
		pcscf = acc.ExtendedPCO.PCSCFAddresses()
	}

	if err := scenarios.CheckPCSCFAddresses(pcscf, scenarios.ExpectedPCSCFAddresses(env)); err != nil {
		return fmt.Errorf("emergency PDU session: %v", err)
	}

	if err := gNodeB.Deregister(newUE, scenarios.DefaultRANUENGAPID, releaseTimeout); err != nil {
		return fmt.Errorf("deregistration failed: %v", err)
	}

	return nil
}

func emergencyServiceRequestFromIdle(g *gnb.GnodeB, u *ue.UE, ranUEID int64) error {
	if err := g.ReleaseContext(u, ranUEID, []uint8{scenarios.DefaultPDUSessionID}, gnb.CauseUserInactivity, releaseTimeout); err != nil {
		return fmt.Errorf("release to CM-IDLE: %w", err)
	}

	if err := g.ServiceRequestForEmergencyServices(u, ranUEID, registrationTimeout); err != nil {
		return fmt.Errorf("service request for emergency services: %w", err)
	}

	return nil
}
