// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package scenarios

import (
	"context"
	"fmt"

	"github.com/ellanetworks/ims/sip"
	"github.com/ellanetworks/ims/testue"
)

const EmergencyServiceURN = "urn:service:sos"

func RequireEmergencyCallToPSAP(ctx context.Context, ep IMSEndpoint, transport sip.Transport, answered func(context.Context) error) error {
	u, err := newIMSUEConfigured(ep.Subscriber, ep.PCSCF, ep.Local, transport, 0, func(cfg *testue.Config) {
		cfg.Emergency = true
	})
	if err != nil {
		return err
	}

	defer u.close()

	if err := u.Register(ctx); err != nil {
		return fmt.Errorf("IMS emergency registration of %s: %w", ep.Subscriber.IMSI, err)
	}

	psap, err := PSAPLogin(ctx)
	if err != nil {
		return err
	}

	last, err := psap.LastCallID(ctx)
	if err != nil {
		return err
	}

	call, err := u.MMTel().Invite(EmergencyServiceURN, testue.CallOptions{})
	if err != nil {
		return fmt.Errorf("emergency INVITE: %w", err)
	}

	at, err := psap.NextCall(ctx, last)
	if err != nil {
		return err
	}

	if at.Trunk != PSAPTrunk || at.Service != EmergencyServiceURN || at.Number != ep.Subscriber.MSISDN || at.State != "ringing" {
		return fmt.Errorf("PSAP call %+v, want a ringing %s call from %s on the %s trunk", at, EmergencyServiceURN, ep.Subscriber.MSISDN, PSAPTrunk)
	}

	if err := psap.Answer(ctx, at.ID); err != nil {
		return fmt.Errorf("answer at the PSAP: %w", err)
	}

	res, err := call.Wait(ctx)
	if err != nil || res.StatusCode != 200 {
		return fmt.Errorf("emergency call final response %v, %v, want 200", res, err)
	}

	if err := answered(ctx); err != nil {
		return err
	}

	if err := call.Bye(ctx); err != nil {
		return fmt.Errorf("BYE: %w", err)
	}

	if _, err := psap.WaitState(ctx, at.ID, "ended"); err != nil {
		return err
	}

	return nil
}

func EmergencyDataNetwork(env Env, name, ipv4Pool, ipv6Pool string) DataNetworkSpec {
	emergency := true

	dn := DataNetworkSpec{Name: name, IPv4Pool: ipv4Pool, DNS: DefaultDNS, MTU: DefaultMTU, Emergency: &emergency, Slice: DefaultSliceName}
	if env.HasIPv6() {
		dn.IPv6Pool = ipv6Pool
	}

	return dn
}
