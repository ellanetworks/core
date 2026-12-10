// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/integration/fixture"
	"github.com/ellanetworks/core/integration/suites"
	"github.com/ellanetworks/core/internal/tester/scenarios"
)

func TestIntegrationSplitUPFTrafficAndRouting(t *testing.T) {
	suites.Require(t, suites.SplitUPF)

	e := newSplitEnv(t)
	e.core("core-a", "10.100.0.11", false, false)
	e.start("core-a", "tester", "router", "gobgp")
	cl := e.client(5501)
	e.bootstrap(cl, false)
	e.enroll(cl, "worker-a", "10.101.0.11:9443")
	e.workerState(cl, "worker-a", "ready")

	if err := setNATOnAllDataNetworks(e.ctx, cl, true); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"gnb/connectivity_dualstack", "s1enb/connectivity_dualstack"} {
		scenario, ok := scenarios.Get(name)
		if !ok {
			t.Fatalf("scenario %s is not registered", name)
		}

		fixture.New(t, e.ctx, cl).Apply(scenario.Fixture(scenarios.Env{}))
		awaitDatapath(e.ctx, t, cl)

		args := []string{
			"core-tester", "run", name, "--ip-version", "dualstack",
			"--ella-core-n2-address", "10.100.0.11:38412", "--gnb", "gnb1,n2=10.100.0.21,n3=10.3.0.21",
		}
		if out, err := e.dc.Exec(e.ctx, e.container("tester"), args, false, 90*time.Second, nil); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}

	if err := setNATOnAllDataNetworks(e.ctx, cl, false); err != nil {
		t.Fatal(err)
	}

	if err := cl.UpdateBGPSettings(e.ctx, &client.UpdateBGPSettingsOptions{
		Enabled: true, LocalAS: 64512, RouterID: "10.100.0.11", ListenAddress: "10.100.0.11:179",
	}); err != nil {
		t.Fatal(err)
	}

	if err := cl.CreateBGPPeer(e.ctx, &client.CreateBGPPeerOptions{Address: "10.100.0.4", RemoteAS: 65001, HoldTime: 90}); err != nil {
		t.Fatal(err)
	}

	peer := e.container("gobgp")
	waitForBGPSession(e.ctx, t, cl, "10.100.0.4", time.Minute)

	imsi := e.subscriber(cl, 1)
	ue := e.hold(cl, imsi, "10.100.0.11", workerAN3, 1)
	prefix := ue.ip + "/32"
	e.awaitWorkerRoutes(peer, true, prefix)

	router := e.container("router")
	e.exec(router, "ip", "route", "replace", prefix, "via", workerAN6, "dev", "n6")
	e.ping(ue, scenarios.DefaultPingDestination, true)

	e.exec(router, "ip", "route", "replace", "blackhole", prefix)
	e.ping(ue, scenarios.DefaultPingDestination, false)

	if err := setNATOnAllDataNetworks(e.ctx, cl, true); err != nil {
		t.Fatal(err)
	}

	e.ping(ue, scenarios.DefaultPingDestination, true)
	e.awaitWorkerRoutes(peer, false, prefix)

	setDefaultPolicyRules(e.ctx, t, cl, &client.PolicyRules{Uplink: []client.PolicyRule{{
		Description: "Block ICMP to the N6 router", RemotePrefix: ptr(scenarios.DefaultPingDestination + "/32"), Protocol: 1, Action: "deny",
	}}})
	e.ping(ue, scenarios.DefaultPingDestination, false)
	setDefaultPolicyRules(e.ctx, t, cl, &client.PolicyRules{})
	e.ping(ue, scenarios.DefaultPingDestination, true)

	if err := setNATOnAllDataNetworks(e.ctx, cl, false); err != nil {
		t.Fatal(err)
	}

	e.awaitWorkerRoutes(peer, true, prefix)
	e.exec(router, "ip", "route", "replace", prefix, "via", workerAN6, "dev", "n6")
	e.ping(ue, scenarios.DefaultPingDestination, true)
	ue.stop()
	e.awaitWorkerRoutes(peer, false, prefix)

	framedIMSI := e.subscriber(cl, 2)

	const framed = "192.168.60.0/24"
	if err := cl.CreateDataNetworkFramedRoute(e.ctx, scenarios.DefaultDNN, &client.CreateFramedRouteOptions{IMSI: framedIMSI, IPv4: []string{framed}}); err != nil {
		t.Fatal(err)
	}

	framedUE := e.hold(cl, framedIMSI, "10.100.0.11", workerAN3, 2, "--expect-release")
	framedPrefix := framedUE.ip + "/32"
	e.awaitWorkerRoutes(peer, true, framedPrefix, framed)
	e.exec(router, "ip", "route", "replace", framedPrefix, "via", workerAN6, "dev", "n6")
	e.ping(framedUE, scenarios.DefaultPingDestination, true)
	e.exec(router, "ip", "route", "replace", framed, "via", workerAN6, "dev", "n6")
	e.exec(e.container("tester"), "ip", "addr", "add", "192.168.60.1/24", "dev", framedUE.tunnel)
	e.exec(router, "ping", "-c", "3", "-W", "1", "192.168.60.1")

	if err := e.dc.ComposeStopWithFile(e.ctx, splitComposeDir, splitComposeFile, "worker-a"); err != nil {
		t.Fatal(err)
	}

	e.awaitWorkerRoutes(peer, false, framedPrefix, framed)
	framedUE.stop()
}

func (e *splitEnv) awaitWorkerRoutes(peer string, advertised bool, prefixes ...string) {
	e.t.Helper()

	e.await(time.Minute, fmt.Sprintf("external BGP paths %v to have advertised=%t", prefixes, advertised), func() error {
		out, err := gobgpCmd(e.ctx, e.dc, peer, "global", "rib", "-a", "ipv4")
		if err != nil {
			return err
		}

		for _, prefix := range prefixes {
			found := false

			for _, line := range strings.Split(out, "\n") {
				fields := strings.Fields(line)
				if i := slices.Index(fields, prefix); i >= 0 {
					if !advertised || i+1 == len(fields) || fields[i+1] != workerAN6 {
						return fmt.Errorf("unexpected path for %s: %s", prefix, line)
					}

					found = true

					break
				}
			}

			if advertised && !found {
				return fmt.Errorf("path %s missing:\n%s", prefix, out)
			}
		}

		return nil
	})
}

func TestIntegrationSplitUPFHA(t *testing.T) {
	suites.Require(t, suites.SplitUPF)

	e := newSplitEnv(t)
	e.core("core-a", "10.100.0.11", true, false)
	e.core("core-b", "10.100.0.12", true, false)
	e.start("core-a", "tester", "router")
	a, b := e.client(5501), e.client(5502)
	e.bootstrap(a, false)

	token, err := a.MintClusterJoinToken(e.ctx, &client.MintJoinTokenOptions{TTLSeconds: 600})
	if err != nil {
		t.Fatal(err)
	}

	e.start("core-b")

	if err := joinViaAPI(e.ctx, "http://127.0.0.1:5502", token.Token, []string{"10.100.0.11:7000"}, ""); err != nil {
		t.Fatal(err)
	}

	b.SetToken(a.GetToken())

	if err := waitForClusterReady(e.ctx, []*client.Client{a, b}); err != nil {
		t.Fatal(err)
	}

	awaitDatapath(e.ctx, t, a, b)
	e.await(30*time.Second, "the joining core's enrollment key to be published", func() error {
		return splitUPFRequest(e.ctx, b, http.MethodPost, "", map[string]string{"name": "worker-b"}, nil)
	})

	if err := splitUPFRequest(e.ctx, b, http.MethodDelete, "/worker-b", nil, nil); err != nil {
		t.Fatal(err)
	}

	e.await(30*time.Second, "the founding core's enrollment key to be published", func() error {
		return splitUPFRequest(e.ctx, a, http.MethodPost, "", map[string]string{"name": "worker-a"}, nil)
	})

	if err := splitUPFRequest(e.ctx, a, http.MethodDelete, "/worker-a", nil, nil); err != nil {
		t.Fatal(err)
	}

	core := e.container("core-a")

	network, address, err := e.dc.ContainerNetworkEndpoint(e.ctx, core, "link")
	if err != nil {
		t.Fatal(err)
	}

	if err := e.dc.NetworkDisconnectContainer(e.ctx, network, core); err != nil {
		t.Fatal(err)
	}

	e.enroll(a, "worker-a", "10.101.0.12:9443")
	e.workerState(b, "worker-a", "ready")
	e.admit(a, "worker-a", "drain")
	e.workerState(b, "worker-a", "draining")

	if err := e.dc.NetworkConnectContainerWithIPv4(e.ctx, network, core, address); err != nil {
		t.Fatal(err)
	}

	e.workerState(a, "worker-a", "draining")
	e.admit(b, "worker-a", "resume")
	e.workerState(a, "worker-a", "ready")
	e.workerState(b, "worker-a", "ready")

	if err := setNATOnAllDataNetworks(e.ctx, a, true); err != nil {
		t.Fatal(err)
	}

	imsiA, imsiB := e.subscriber(a, 1), e.subscriber(a, 2)
	awaitDatapath(e.ctx, t, a, b)
	ueA := e.hold(a, imsiA, "10.100.0.11", workerAN3, 1)
	ueB := e.hold(b, imsiB, "10.100.0.12", workerAN3, 2, "--expect-release")
	dst := scenarios.DefaultPingDestination
	e.ping(ueA, dst, true)
	e.ping(ueB, dst, true)
	e.flowReports(a, ueA, ueB.imsi)
	e.flowReports(b, ueB, ueA.imsi)

	partitioned := e.container("core-b")

	network, address, err = e.dc.ContainerNetworkEndpoint(e.ctx, partitioned, "link")
	if err != nil {
		t.Fatal(err)
	}

	disconnect := func() {
		if err := e.dc.NetworkDisconnectContainer(e.ctx, network, partitioned); err != nil {
			t.Fatal(err)
		}

		e.workerState(b, "worker-a", "disconnected")
	}
	reconnect := func() {
		if err := e.dc.NetworkConnectContainerWithIPv4(e.ctx, network, partitioned, address); err != nil {
			t.Fatal(err)
		}

		e.workerState(b, "worker-a", "ready")
	}

	disconnect()
	e.ping(ueA, dst, true)
	e.ping(ueB, dst, true)

	if session, err := e.session(b, imsiB); err != nil || session.IPv4Address != ueB.ip {
		t.Fatalf("session during grace = %+v, %v; want address %s", session, err, ueB.ip)
	}

	e.assertLeases(a, ueA, ueB)

	reconnect()
	e.ping(ueB, dst, true)
	e.subscriber(a, 3)
	awaitDatapath(e.ctx, t, a, b)

	disconnect()
	e.await(time.Minute, "the disconnected core's session to be released", func() error {
		session, err := e.session(b, imsiB)
		if err != nil || session.System != "" {
			return fmt.Errorf("session after grace: %+v, %v", session, err)
		}

		return nil
	})
	e.ping(ueA, dst, true)
	ueB.stop()
	e.assertLeases(a, ueA)

	reconnect()
	e.admit(a, "worker-a", "drain")
	e.workerState(b, "worker-a", "draining")
	e.enroll(b, "worker-b", "10.101.0.11:9443")
	e.workerState(b, "worker-b", "ready")
	newUE := e.hold(b, imsiB, "10.100.0.12", workerBN3, 4)
	e.ping(newUE, dst, true)
	e.ping(ueA, dst, true)
}

func (e *splitEnv) flowReports(cl *client.Client, ue splitUE, otherIMSI string) {
	e.t.Helper()

	e.await(time.Minute, "bidirectional flow reports for "+ue.imsi, func() error {
		flows, err := cl.ListFlowReports(e.ctx, &client.ListFlowReportsParams{SubscriberID: ue.imsi, Protocol: "1", PerPage: 100})
		if err != nil {
			return err
		}

		var uplink, downlink bool

		for _, f := range flows.Items {
			if f.SubscriberID != ue.imsi || f.Packets == 0 || f.Bytes == 0 {
				return fmt.Errorf("invalid flow report: %+v", f)
			}

			uplink = uplink || f.Direction == "uplink" && f.SourceIP == ue.ip && f.DestinationIP == scenarios.DefaultPingDestination
			downlink = downlink || f.Direction == "downlink" && f.DestinationIP == ue.ip && f.SourceIP == scenarios.DefaultPingDestination
		}

		if !uplink || !downlink {
			return fmt.Errorf("uplink=%t downlink=%t; flows=%+v", uplink, downlink, flows.Items)
		}

		return nil
	})

	flows, err := cl.ListFlowReports(e.ctx, &client.ListFlowReportsParams{SubscriberID: otherIMSI, PerPage: 100})
	if err != nil || len(flows.Items) != 0 {
		e.t.Fatalf("reports for another core's subscriber %s: %+v, %v", otherIMSI, flows, err)
	}
}

func (e *splitEnv) assertLeases(cl *client.Client, expected ...splitUE) {
	e.t.Helper()

	e.await(10*time.Second, "the expected UE address leases", func() error {
		leases, err := cl.ListIPv4Allocations(e.ctx, &client.ListIPAllocationsOptions{DataNetworkName: scenarios.DefaultDNN}, &client.ListParams{Page: 1, PerPage: 100})
		if err != nil {
			return err
		}

		if len(leases.Items) != len(expected) {
			return fmt.Errorf("leases = %+v; expected %d", leases.Items, len(expected))
		}

		for _, ue := range expected {
			if !slices.ContainsFunc(leases.Items, func(l client.IPAllocation) bool { return l.IMSI == ue.imsi && l.Address == ue.ip }) {
				return fmt.Errorf("lease for %s (%s) missing: %+v", ue.imsi, ue.ip, leases.Items)
			}
		}

		return nil
	})
}

func TestIntegrationSplitUPFMixedPlacement(t *testing.T) {
	suites.Require(t, suites.SplitUPF)

	const core = "10.100.0.11"

	e := newSplitEnv(t)
	e.core("local-core", core, false, true)
	e.start("local-core", "tester", "router")
	cl := e.client(5501)
	e.bootstrap(cl, true)

	if err := setNATOnAllDataNetworks(e.ctx, cl, true); err != nil {
		t.Fatal(err)
	}

	startUE := func(n int, upf string) splitUE {
		imsi := e.subscriber(cl, n)
		return e.hold(cl, imsi, core, upf, n)
	}

	local := startUE(1, "10.3.0.11")

	e.enroll(cl, "worker-a", "10.101.0.11:9443")
	e.workerState(cl, "worker-a", "ready")

	firstRemote := startUE(2, workerAN3)

	e.enroll(cl, "worker-b", "10.101.0.11:9443")
	e.workerState(cl, "worker-b", "ready")

	large := startUE(3, workerBN3)
	lessLoaded := startUE(4, workerBN3)

	e.admit(cl, "worker-b", "drain")
	e.admit(cl, "local", "drain")

	duringDrain := startUE(5, workerAN3)

	e.admit(cl, "worker-b", "resume")

	afterResume := startUE(6, workerBN3)

	for _, ue := range []splitUE{local, firstRemote, large, lessLoaded, duringDrain, afterResume} {
		e.ping(ue, scenarios.DefaultPingDestination, true)
		ue.stop()
	}

	e.admit(cl, "local", "resume")

	if err := cl.UpdateSliceDataNetwork(e.ctx, scenarios.DefaultSliceName, scenarios.DefaultDNN, &client.UpdateSliceDataNetworkOptions{
		NetworkInstance: ptr("factory"), NAT: ptr(false),
	}); err != nil {
		t.Fatal(err)
	}

	factory := startUE(7, workerBN3)
	e.exec(e.container("router"), "ip", "route", "replace", factory.ip+"/32", "via", "10.61.0.42", "dev", "factory")
	e.ping(factory, "10.61.0.3", true)
}
