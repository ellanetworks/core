// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"context"
	"fmt"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/internal/tester/s1enb"
	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
)

const (
	cpDataTimeout   = 10 * time.Second
	cpPagingTimeout = 30 * time.Second
)

type controlPlaneUE struct {
	enb   *s1enb.ENB
	ue    *s1enb.UE
	res   *s1enb.AttachResult
	link  *s1enb.DataLink
	addrs scenarios.UEAddresses
}

func attachControlPlane(env scenarios.Env, imsi string) (*controlPlaneUE, error) {
	k, opc, err := defaultKeyAndOPc()
	if err != nil {
		return nil, err
	}

	e, err := startENBOn(env, env.FirstCore(), 0, false, func(o *s1enb.StartOpts) { o.NBIoT = true })
	if err != nil {
		return nil, fmt.Errorf("start NB-IoT S1 eNB: %w", err)
	}

	ue := e.NewUE(imsi, k, opc)
	ue.RequestPDNType(env.PDUSessionType())
	ue.RequestControlPlaneCIoT()

	res, err := e.Attach(ue, attachTimeout)
	if err != nil {
		_ = e.Close()
		return nil, fmt.Errorf("attach: %w", err)
	}

	cp := &controlPlaneUE{enb: e, ue: ue, res: res, link: e.DataLink(ue, uint8(res.ERABID))}

	if err := cp.checkAttach(); err != nil {
		_ = e.Close()
		return nil, err
	}

	if cp.addrs, err = scenarios.ResolveUEAddresses(cp.link, res.UEIPv4, res.UEIPv6, cpDataTimeout); err != nil {
		_ = e.Close()
		return nil, err
	}

	return cp, nil
}

func (cp *controlPlaneUE) checkAttach() error {
	res := cp.res

	if res.GUTI == nil {
		return fmt.Errorf("attach completed without a GUTI")
	}

	if !res.CPCIoT {
		return fmt.Errorf("attach accept did not accept control plane CIoT EPS optimisation")
	}

	if !res.S1UData {
		return fmt.Errorf("attach accept did not mirror the UE's S1-U data transfer support")
	}

	if !res.ControlPlaneOnly {
		return fmt.Errorf("activate default EPS bearer context request carries no control plane only indication")
	}

	if _, err := cp.enb.WaitForMessage(res.ENBUES1APID, s1enb.Initiating, s1ap.ProcInitialContextSetup, time.Second); err == nil {
		return fmt.Errorf("the MME set up an E-RAB for a control plane only PDN connection")
	}

	return nil
}

func (cp *controlPlaneUE) close() { _ = cp.enb.Close() }

func (cp *controlPlaneUE) releaseToIdle() error {
	return cp.enb.ReleaseContext(cp.res.MMEUES1APID, cp.res.ENBUES1APID, s1enb.CauseUserInactivity, releaseTimeout)
}

func runS1ENBControlPlanePing(_ context.Context, env scenarios.Env, _ *client.Client) error {
	cp, err := attachControlPlane(env, cpPingIMSI)
	if err != nil {
		return err
	}

	defer cp.close()

	return scenarios.PingEachFamily(cp.link, cp.addrs, 0x4301, cpDataTimeout)
}

func runS1ENBControlPlaneIdleUplink(_ context.Context, env scenarios.Env, _ *client.Client) error {
	cp, err := attachControlPlane(env, cpIdleIMSI)
	if err != nil {
		return err
	}

	defer cp.close()

	if err := cp.releaseToIdle(); err != nil {
		return fmt.Errorf("release to ECM-IDLE: %w", err)
	}

	const id, seq = 0x4401, 1

	src, dst := cp.addrs.Primary()
	payload := scenarios.EchoPayload(id, seq)

	res, err := cp.enb.ControlPlaneServiceRequest(cp.ue, cp.res.GUTI, s1enb.ControlPlaneServiceRequestOpts{
		EBI:  uint8(cp.res.ERABID),
		Data: scenarios.ICMPEchoRequest(src, dst, id, seq, payload),
		RAI:  new(eps.DDXSingleDownlinkTransmission),
	}, releaseTimeout)
	if err != nil {
		return fmt.Errorf("control plane service request with uplink data: %w", err)
	}

	if err := scenarios.AwaitEchoReply(cp.link, id, seq, payload, cpDataTimeout); err != nil {
		return err
	}

	if err := cp.enb.AwaitContextRelease(res.ENBUES1APID, releaseTimeout); err != nil {
		return fmt.Errorf("await the release after the single downlink transmission: %w", err)
	}

	return nil
}

func runS1ENBControlPlanePaging(_ context.Context, env scenarios.Env, _ *client.Client) error {
	cp, err := attachControlPlane(env, cpPagingIMSI)
	if err != nil {
		return err
	}

	defer cp.close()

	if err := cp.releaseToIdle(); err != nil {
		return fmt.Errorf("release to ECM-IDLE: %w", err)
	}

	const clientPort, seq = 40501, 0x45010000

	client, server := cp.addrs.PrimaryTCP(clientPort)

	res, err := cp.enb.ControlPlaneServiceRequest(cp.ue, cp.res.GUTI, s1enb.ControlPlaneServiceRequestOpts{
		EBI:  uint8(cp.res.ERABID),
		Data: scenarios.TCPSyn(client, server, seq),
		RAI:  new(eps.DDXNoFurtherData),
	}, releaseTimeout)
	if err != nil {
		return fmt.Errorf("control plane service request with the last uplink data: %w", err)
	}

	if !res.Released {
		return fmt.Errorf("the MME kept the connection after uplink data with no further data expected")
	}

	if _, err := cp.enb.WaitForPaging(cpPagingTimeout); err != nil {
		return fmt.Errorf("await Paging for the retransmitted SYN-ACK: %w", err)
	}

	if _, err := cp.enb.ControlPlaneServiceRequest(cp.ue, cp.res.GUTI, s1enb.ControlPlaneServiceRequestOpts{AnsweringPage: true}, releaseTimeout); err != nil {
		return fmt.Errorf("control plane service request answering the page: %w", err)
	}

	return scenarios.AwaitSynAck(cp.link, client, server, seq, cpPagingTimeout)
}
