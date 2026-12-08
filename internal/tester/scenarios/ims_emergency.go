// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package scenarios

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ellanetworks/core/internal/tester/tpdu"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/sms"
	"github.com/ellanetworks/ims/sip"
	"github.com/ellanetworks/ims/testue"
	"github.com/spf13/pflag"
)

const EmergencyServiceURN = "urn:service:sos"

type EmergencySessionParams struct {
	FromIdle bool
}

func BindEmergencySessionFlags(fs *pflag.FlagSet) any {
	p := &EmergencySessionParams{}
	bindFromIdleFlag(fs, &p.FromIdle)

	return p
}

type EmergencyCallParams struct {
	FromIdle bool
	PSAP     PSAPAccess
}

func BindEmergencyCallFlags(fs *pflag.FlagSet) any {
	p := &EmergencyCallParams{PSAP: DefaultPSAPAccess()}
	bindFromIdleFlag(fs, &p.FromIdle)
	p.PSAP.BindFlags(fs)

	return p
}

func bindFromIdleFlag(fs *pflag.FlagSet, fromIdle *bool) {
	fs.BoolVar(fromIdle, "from-idle", false, "attach or register normally, return to idle, then start the emergency session from idle")
}

func RequireEmergencyCallToPSAP(ctx context.Context, access PSAPAccess, ep IMSEndpoint, transport sip.Transport, answered func(context.Context) error) error {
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

	psap, err := PSAPLogin(ctx, access)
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

	if at.Trunk != access.Trunk || at.Service != EmergencyServiceURN || at.Number != ep.Subscriber.MSISDN || at.State != "ringing" {
		return fmt.Errorf("PSAP call %+v, want a ringing %s call from %s on the %s trunk", at, EmergencyServiceURN, ep.Subscriber.MSISDN, access.Trunk)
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

const EmergencyTextNumber = "911"

func RequireEmergencyTextToPSAP(ctx context.Context, access PSAPAccess, ep IMSEndpoint, transport sip.Transport, serviceCentre string) error {
	ctx, cancel := context.WithTimeout(ctx, imsTestUETimeout)
	defer cancel()

	u, err := newIMSUE(ep.Subscriber, ep.PCSCF, ep.Local, transport, 0)
	if err != nil {
		return err
	}

	defer u.close()

	if err := u.register(ctx, ep.Subscriber, transport); err != nil {
		return err
	}

	time.Sleep(imsSMSRegistrationDelay)

	psap, err := PSAPLogin(ctx, access)
	if err != nil {
		return err
	}

	last, err := psap.LastTextID(ctx)
	if err != nil {
		return err
	}

	sc := strings.TrimPrefix(serviceCentre, "+")
	text := "help over " + string(transport)

	submit, err := tpdu.EncodeSubmitDialled(1, EmergencyTextNumber, text)
	if err != nil {
		return err
	}

	data, err := (&sms.RPData{Direction: nas.DirectionUplink, Reference: 9, Destination: sms.E164Address(sc), UserData: submit}).MarshalBinary()
	if err != nil {
		return err
	}

	res, err := u.SMS().Send(ctx, "tel:+"+sc, data)
	if err != nil {
		return fmt.Errorf("MESSAGE of the emergency text: %w", err)
	}

	if res.StatusCode != 202 {
		return fmt.Errorf("MESSAGE of the emergency text answered %d, want 202", res.StatusCode)
	}

	if _, rp, err := receiveSMS(ctx, u.UE); err != nil {
		return fmt.Errorf("submit report of the emergency text: %w", err)
	} else if ack, ok := rp.(*sms.RPAck); !ok || ack.Reference != 9 {
		return fmt.Errorf("submit report %+v, want an RP-ACK of reference 9", rp)
	}

	got, err := psap.NextText(ctx, last)
	if err != nil {
		return err
	}

	number := strings.TrimPrefix(ep.Subscriber.MSISDN, "+")
	if got.Number != number || got.EmergencyNumber != EmergencyTextNumber || got.Text != text {
		return fmt.Errorf("PSAP text %+v, want %q from %s to %s", got, text, number, EmergencyTextNumber)
	}

	reply := "help is on the way over " + string(transport)

	if _, err := psap.SendText(ctx, got.Number, reply); err != nil {
		return fmt.Errorf("reply from the PSAP: %w", err)
	}

	req, rp, err := receiveSMS(ctx, u.UE)
	if err != nil {
		return fmt.Errorf("reply of the PSAP: %w", err)
	}

	deliver, ok := rp.(*sms.RPData)
	if !ok {
		return fmt.Errorf("reply of the PSAP %+v, want an RP-DATA", rp)
	}

	d, err := tpdu.DecodeDeliver(deliver.UserData)
	if err != nil {
		return fmt.Errorf("SMS-DELIVER %x: %w", deliver.UserData, err)
	}

	body, err := d.Text()
	if err != nil {
		return fmt.Errorf("SMS-DELIVER %x: %w", deliver.UserData, err)
	}

	if body != reply || strings.TrimPrefix(d.OriginatingAddress, "+") != EmergencyTextNumber {
		return fmt.Errorf("SMS-DELIVER from %q of %q, want from %s of %q", d.OriginatingAddress, body, EmergencyTextNumber, reply)
	}

	ack, err := (&sms.RPAck{Direction: nas.DirectionUplink, Reference: deliver.Reference, UserData: []byte{0x00, 0x00}}).MarshalBinary()
	if err != nil {
		return err
	}

	res, err = u.SMS().Send(ctx, "tel:+"+sc, ack, sip.Field{Name: "In-Reply-To", Value: req.Header.CallID()})
	if err != nil {
		return fmt.Errorf("delivery report of the PSAP reply: %w", err)
	}

	if res.StatusCode != 202 {
		return fmt.Errorf("delivery report of the PSAP reply answered %d, want 202", res.StatusCode)
	}

	return u.deregister(ctx, transport)
}
