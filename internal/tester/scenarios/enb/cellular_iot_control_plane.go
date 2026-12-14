// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package enb

import (
	"context"
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/tester/enb"
	"github.com/ellanetworks/core/internal/tester/gnb"
	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/ellanetworks/core/internal/tester/testutil"
	"github.com/ellanetworks/core/internal/tester/ue"
	"github.com/ellanetworks/core/internal/tester/ue/sidf"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
	"github.com/spf13/pflag"
)

const (
	cpPingIMSI   = "001017271246652"
	cpIdleIMSI   = "001017271246653"
	cpPagingIMSI = "001017271246654"

	cpDataTimeout   = 10 * time.Second
	cpPagingTimeout = 30 * time.Second
)

func init() {
	for _, s := range []struct {
		name string
		imsi string
		run  func(scenarios.Env) error
	}{
		{"enb/cellular_iot/control_plane_ping", cpPingIMSI, runEnbControlPlanePing},
		{"enb/cellular_iot/control_plane_idle_uplink", cpIdleIMSI, runEnbControlPlaneIdleUplink},
		{"enb/cellular_iot/control_plane_paging", cpPagingIMSI, runEnbControlPlanePaging},
	} {
		scenarios.Register(scenarios.Scenario{
			Name:      s.name,
			BindFlags: func(fs *pflag.FlagSet) any { return struct{}{} },
			Run: func(_ context.Context, env scenarios.Env, _ any) error {
				return s.run(env)
			},
			Fixture: func(_ scenarios.Env) scenarios.FixtureSpec {
				return scenarios.FixtureSpec{
					Subscribers:         []scenarios.SubscriberSpec{scenarios.DefaultSubscriberWith(s.imsi, "")},
					AssertUsageForIMSIs: []string{s.imsi},
				}
			},
		})
	}
}

type controlPlaneUE struct {
	enb   *enb.NgeNB
	ue    *ue.UE
	ranID int64
	link  *gnb.DataLink
	addrs scenarios.UEAddresses
}

func registerControlPlane(env scenarios.Env, imsi string) (*controlPlaneUE, error) {
	g := env.FirstGNB()

	ngeNB, err := enb.StartNBIoT(
		scenarios.DefaultGNBID,
		scenarios.DefaultMCC,
		scenarios.DefaultMNC,
		scenarios.DefaultSST,
		scenarios.DefaultSD,
		scenarios.DefaultDNN,
		scenarios.DefaultTAC,
		"Ella-Core-Tester-ENB",
		env.FirstCore(),
		g.N2Address,
		g.N3Address,
	)
	if err != nil {
		return nil, fmt.Errorf("error starting eNB: %v", err)
	}

	cp, err := registerControlPlaneOn(env, ngeNB, imsi)
	if err != nil {
		ngeNB.Close()
		return nil, err
	}

	return cp, nil
}

func registerControlPlaneOn(env scenarios.Env, ngeNB *enb.NgeNB, imsi string) (*controlPlaneUE, error) {
	if _, err := ngeNB.WaitForMessage(gnb.Successful, ngap.ProcNGSetup, time.Second); err != nil {
		return nil, fmt.Errorf("did not receive NG Setup Response: %v", err)
	}

	newUE, err := ue.NewUE(&ue.UEOpts{
		PDUSessionID:   scenarios.DefaultPDUSessionID,
		PDUSessionType: fgs.PDUSessionType(env.PDUSessionType()),
		GnodeB:         ngeNB,
		Msin:           imsi[5:],
		K:              scenarios.DefaultKey,
		OpC:            scenarios.DefaultOPC,
		Amf:            scenarios.DefaultAMF,
		Sqn:            scenarios.DefaultSequenceNumber,
		Mcc:            scenarios.DefaultMCC,
		Mnc:            scenarios.DefaultMNC,
		HomeNetworkPublicKey: sidf.HomeNetworkPublicKey{
			ProtectionScheme: sidf.NullScheme,
			PublicKeyID:      "0",
		},
		RoutingIndicator: scenarios.DefaultRoutingIndicator,
		DNN:              scenarios.DefaultDNN,
		Sst:              scenarios.DefaultSST,
		Sd:               scenarios.DefaultSD,
		IMEISV:           scenarios.DefaultIMEISV,
		UeSecurityCapability: testutil.GetUESecurityCapability(&testutil.UeSecurityCapability{
			Integrity: testutil.IntegrityAlgorithms{Nia2: true},
			Ciphering: testutil.CipheringAlgorithms{Nea0: true, Nea2: true},
		}),
		ControlPlaneCIoT: true,
	})
	if err != nil {
		return nil, fmt.Errorf("could not create UE: %v", err)
	}

	ranID := int64(scenarios.DefaultRANUENGAPID)
	ngeNB.AddUE(ranID, newUE)

	reg, err := ngeNB.RegisterControlPlane(newUE, ranID, scenarios.DefaultPDUSessionID, registrationTimeout)
	if err != nil {
		return nil, fmt.Errorf("control plane CIoT registration failed: %v", err)
	}

	if f := reg.Accept.NetworkFeatureSupport; f == nil || !f.CPCIoT5G {
		return nil, fmt.Errorf("registration accept did not accept control plane CIoT 5GS optimisation: %+v", f)
	}

	if !reg.Session.ControlPlaneOnly {
		return nil, fmt.Errorf("PDU session establishment accept carries no control plane only indication")
	}

	cp := &controlPlaneUE{enb: ngeNB, ue: newUE, ranID: ranID, link: gnb.NewDataLink(newUE, scenarios.DefaultPDUSessionID)}

	if cp.addrs, err = scenarios.ResolveUEAddresses(cp.link, reg.Session.UEIPv4, reg.Session.UEIPv6, cpDataTimeout); err != nil {
		return nil, err
	}

	return cp, nil
}

func (cp *controlPlaneUE) releaseToIdle() error {
	return cp.enb.ReleaseContext(cp.ue, cp.ranID, nil, gnb.CauseUserInactivity, releaseTimeout)
}

func runEnbControlPlanePing(env scenarios.Env) error {
	cp, err := registerControlPlane(env, cpPingIMSI)
	if err != nil {
		return err
	}

	defer cp.enb.Close()

	return scenarios.PingEachFamily(cp.link, cp.addrs, 0x5201, cpDataTimeout)
}

func runEnbControlPlaneIdleUplink(env scenarios.Env) error {
	cp, err := registerControlPlane(env, cpIdleIMSI)
	if err != nil {
		return err
	}

	defer cp.enb.Close()

	if err := cp.releaseToIdle(); err != nil {
		return fmt.Errorf("release to CM-IDLE: %w", err)
	}

	const id, seq = 0x5301, 1

	src, dst := cp.addrs.Primary()
	payload := scenarios.EchoPayload(id, seq)

	if _, err := cp.enb.ControlPlaneServiceRequest(cp.ue, cp.ranID, ue.ControlPlaneServiceRequestOpts{
		ServiceType:  fgs.ControlPlaneServiceTypeMobileOriginating,
		PDUSessionID: scenarios.DefaultPDUSessionID,
		Data:         scenarios.ICMPEchoRequest(src, dst, id, seq, payload),
		DDX:          fgs.DDXSingleDownlinkTransmission,
	}, releaseTimeout); err != nil {
		return fmt.Errorf("control plane service request with uplink data: %w", err)
	}

	if err := scenarios.AwaitEchoReply(cp.link, id, seq, payload, cpDataTimeout); err != nil {
		return err
	}

	if err := cp.ue.WaitForRRCRelease(releaseTimeout); err != nil {
		return fmt.Errorf("await the release after the single downlink transmission: %w", err)
	}

	return nil
}

func runEnbControlPlanePaging(env scenarios.Env) error {
	cp, err := registerControlPlane(env, cpPagingIMSI)
	if err != nil {
		return err
	}

	defer cp.enb.Close()

	if err := cp.releaseToIdle(); err != nil {
		return fmt.Errorf("release to CM-IDLE: %w", err)
	}

	const clientPort, seq = 40541, 0x54010000

	client, server := cp.addrs.PrimaryTCP(clientPort)

	res, err := cp.enb.ControlPlaneServiceRequest(cp.ue, cp.ranID, ue.ControlPlaneServiceRequestOpts{
		ServiceType:  fgs.ControlPlaneServiceTypeMobileOriginating,
		PDUSessionID: scenarios.DefaultPDUSessionID,
		Data:         scenarios.TCPSyn(client, server, seq),
		DDX:          fgs.DDXNoFurtherData,
	}, releaseTimeout)
	if err != nil {
		return fmt.Errorf("control plane service request with the last uplink data: %w", err)
	}

	if !res.Released {
		return fmt.Errorf("the AMF kept the connection after uplink data with no further data expected")
	}

	if _, err := cp.enb.WaitForMessage(gnb.Initiating, ngap.ProcPaging, cpPagingTimeout); err != nil {
		return fmt.Errorf("await Paging for the retransmitted SYN-ACK: %w", err)
	}

	if _, err := cp.enb.ControlPlaneServiceRequest(cp.ue, cp.ranID, ue.ControlPlaneServiceRequestOpts{
		ServiceType: fgs.ControlPlaneServiceTypeMobileTerminating,
	}, releaseTimeout); err != nil {
		return fmt.Errorf("control plane service request answering the page: %w", err)
	}

	return scenarios.AwaitSynAck(cp.link, client, server, seq, cpPagingTimeout)
}
