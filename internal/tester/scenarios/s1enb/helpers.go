// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/ellanetworks/core/internal/tester/probe"
	"github.com/ellanetworks/core/internal/tester/s1enb"
	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/ellanetworks/core/s1ap"
)

const s1enbName = "Ella-Core-Tester-S1eNB"

func startENB(env scenarios.Env) (*s1enb.ENB, error) {
	return startENBOpts(env, false)
}

// startENBWithDatapath starts an eNB with the S1-U datapath enabled, for
// scenarios that move user-plane packets rather than only signalling.
func startENBWithDatapath(env scenarios.Env) (*s1enb.ENB, error) {
	return startENBOpts(env, true)
}

func startENBOpts(env scenarios.Env, datapath bool) (*s1enb.ENB, error) {
	return startENBOn(env, env.FirstCore(), 0, datapath)
}

func startENBOn(env scenarios.Env, core string, index int, datapath bool, configure ...func(*s1enb.StartOpts)) (*s1enb.ENB, error) {
	s1mme, err := s1mmeAddress(core)
	if err != nil {
		return nil, err
	}

	name := s1enbName
	if index > 0 {
		name = fmt.Sprintf("%s-%d", s1enbName, index)
	}

	enbID, err := strconv.ParseUint(scenarios.DefaultGNBID, 16, 32)
	if err != nil {
		return nil, fmt.Errorf("parse eNB ID %q: %w", scenarios.DefaultGNBID, err)
	}

	g := env.FirstGNB()

	opts := &s1enb.StartOpts{
		ENBID:            uint32(enbID) + uint32(index), // #nosec G115 -- index is a small core position
		MCC:              scenarios.DefaultMCC,
		MNC:              scenarios.DefaultMNC,
		TAC:              scenarios.DefaultTAC,
		Name:             name,
		CoreS1MMEAddress: s1mme,
		ENBAddress:       g.N2Address,
		ENBN3Address:     g.N3Address,
		EnableDatapath:   datapath,
	}

	for _, c := range configure {
		c(opts)
	}

	return s1enb.Start(opts)
}

func awaitDownlinkReady() {
	time.Sleep(scenarios.DatapathSettleDelay)
}

func wantsIPv6Probe(env scenarios.Env) bool {
	return env.IPFamily() == scenarios.IPv6Only
}

func handoverTunnelOpts(env scenarios.Env, res *s1enb.AttachResult, dlTEID uint32, iface string) (*s1enb.TunnelOpts, error) {
	opts := &s1enb.TunnelOpts{
		UpfAddress: res.UpfAddress, ULTEID: res.ULTEID, DLTEID: dlTEID, TunInterfaceName: iface,
	}

	if wantsIPv6Probe(env) {
		if res.UEIPv6 == "" {
			return nil, fmt.Errorf("attach assigned no IPv6 address")
		}

		opts.UEIPv6 = res.UEIPv6 + "/64"

		return opts, nil
	}

	if res.UEIPv4 == "" {
		return nil, fmt.Errorf("attach assigned no IPv4 address")
	}

	opts.UEIPv4 = res.UEIPv4 + "/16"

	return opts, nil
}

func awaitHandoverTunnelReady(env scenarios.Env, iface string) error {
	if !wantsIPv6Probe(env) {
		awaitDownlinkReady()

		return nil
	}

	if err := s1enb.WaitForULAAddr(iface, scenarios.DefaultUEIPv6Pool, 5*time.Second); err != nil {
		return fmt.Errorf("timeout waiting for a ULA address on %s: %w", iface, err)
	}

	return nil
}

func handoverProbe(ctx context.Context, env scenarios.Env, iface string) error {
	return probe.Run(ctx, probe.ICMP, iface, env.PingDestination(), scenarios.DefaultProbePort, wantsIPv6Probe(env))
}

func assertSourceToTargetRelayed(req *s1ap.HandoverRequest) error {
	want := s1enb.SourceToTargetContainer()
	if !bytes.Equal(req.SourceToTarget, want) {
		return fmt.Errorf("the Handover Request carried a %d-byte Source-to-Target container, want the source's %d bytes", len(req.SourceToTarget), len(want))
	}

	return nil
}

func assertTargetToSourceRelayed(cmd *s1ap.HandoverCommand) error {
	want := s1enb.TargetToSourceContainer()
	if !bytes.Equal(cmd.TargetToSource, want) {
		return fmt.Errorf("the Handover Command carried a %d-byte Target-to-Source container, want the target's %d bytes", len(cmd.TargetToSource), len(want))
	}

	return nil
}

func assertStatusTransferRelayed(mst *s1ap.MMEStatusTransfer) error {
	want := s1enb.ENBStatusTransferContainer()
	if !bytes.Equal(mst.Container, want) {
		return fmt.Errorf("the MME Status Transfer carried a %d-byte container, want the source's %d bytes", len(mst.Container), len(want))
	}

	return nil
}

func ueMMEID(ids s1ap.UES1APIDs) int64 {
	mme, _ := ids.MMEID()

	return int64(mme)
}

func ueS1APIDs(ids s1ap.UES1APIDs) (int64, int64) {
	enb, _ := ids.ENBID()

	return ueMMEID(ids), int64(enb)
}
