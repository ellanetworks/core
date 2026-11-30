// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/integration/suites"
)

func TestIntegrationHAClusterFormation(t *testing.T) {
	suites.Require(t, suites.HA)

	beginHATest(t)

	ctx := context.Background()

	dockerClient, err := NewDockerClient()
	if err != nil {
		t.Fatalf("failed to create docker client: %v", err)
	}

	defer func() {
		if err := dockerClient.Close(); err != nil {
			HALogf(t, "failed to close docker client: %v", err)
		}
	}()

	HALog(t, "bringing up staged HA cluster")

	clients, err := bringUpHACluster(t, ctx, dockerClient)
	if err != nil {
		t.Fatalf("bring up HA cluster: %v", err)
	}

	t.Cleanup(func() {
		dumpClusterDiagnostics(t, ctx, dockerClient, haComposeDir, haNodeServices, clients)
	})

	HALog(t, "cluster is ready, verifying roles")

	leaderCount := 0
	followerCount := 0

	var leaderAddress string

	for i, c := range clients {
		status, err := c.GetStatus(ctx)
		if err != nil {
			t.Fatalf("failed to get status from node %d: %v", i+1, err)
		}

		if !status.Cluster.Enabled {
			t.Fatalf("node %d has no cluster status", i+1)
		}

		if status.Cluster.LeaderAPIAddress == "" {
			t.Fatalf("node %d reports empty leader address", i+1)
		}

		if leaderAddress == "" {
			leaderAddress = status.Cluster.LeaderAPIAddress
		} else if status.Cluster.LeaderAPIAddress != leaderAddress {
			t.Fatalf("node %d reports leader address %q, expected %q",
				i+1, status.Cluster.LeaderAPIAddress, leaderAddress)
		}

		switch status.Cluster.Role {
		case "Leader":
			leaderCount++
		case "Follower":
			followerCount++
		default:
			t.Fatalf("node %d has unexpected role %q", i+1, status.Cluster.Role)
		}
	}

	if leaderCount != 1 {
		t.Fatalf("expected 1 leader, got %d", leaderCount)
	}

	if followerCount != 2 {
		t.Fatalf("expected 2 followers, got %d", followerCount)
	}

	HALog(t, "roles verified: 1 leader, 2 followers")

	_, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("failed to find leader: %v", err)
	}

	HALog(t, "cluster initialized, waiting for all nodes to become ready")

	err = waitForAllNodesReady(ctx, clients)
	if err != nil {
		t.Fatalf("not all nodes became ready: %v", err)
	}

	HALog(t, "all nodes ready, verifying autopilot reports cluster healthy")

	apState, err := waitForAutopilotHealthy(ctx, leader, 1, 3)
	if err != nil {
		t.Fatalf("autopilot did not report healthy: %v", err)
	}

	if apState.LeaderNodeID == "" {
		t.Fatalf("autopilot reports unknown leader: %+v", apState)
	}

	HALogf(t, "autopilot healthy: leaderNodeId=%s failureTolerance=%d voters=%v",
		apState.LeaderNodeID, apState.FailureTolerance, apState.Voters)

	HALog(t, "creating subscriber on leader")

	err = leader.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
		Imsi:           "001019756139935",
		Key:            "0eefb0893e6f1c2855a3a244c6db1277",
		OPc:            "98da19bbc55e2a5b53857d10557b1d26",
		SequenceNumber: "000000000022",
		ProfileName:    "default",
	})
	if err != nil {
		t.Fatalf("failed to create subscriber on leader: %v", err)
	}

	HALog(t, "subscriber created, waiting for follower convergence")

	idx, err := leaderAppliedIndex(ctx, leader)
	if err != nil {
		t.Fatalf("failed to get leader applied index: %v", err)
	}

	err = waitForFollowerConvergence(ctx, clients, idx)
	if err != nil {
		t.Fatalf("followers did not converge: %v", err)
	}

	HALog(t, "followers converged, reading subscriber from each follower")

	for i, c := range clients {
		status, err := c.GetStatus(ctx)
		if err != nil {
			t.Fatalf("failed to get status from node %d: %v", i+1, err)
		}

		if !status.Cluster.Enabled || status.Cluster.Role != "Follower" {
			continue
		}

		sub, err := c.GetSubscriber(ctx, &client.GetSubscriberOptions{
			ID: "001019756139935",
		})
		if err != nil {
			t.Fatalf("failed to read subscriber from follower node %d: %v", i+1, err)
		}

		if sub.Imsi != "001019756139935" {
			t.Fatalf("follower node %d returned subscriber with IMSI %q, expected %q",
				i+1, sub.Imsi, "001019756139935")
		}

		HALogf(t, "follower node %d returned subscriber correctly", i+1)
	}

	assertMembershipConsistent(t, ctx, clients)
}

func TestIntegrationHAFollowerProxy(t *testing.T) {
	suites.Require(t, suites.HA)

	beginHATest(t)

	ctx := context.Background()

	dockerClient, err := NewDockerClient()
	if err != nil {
		t.Fatalf("failed to create docker client: %v", err)
	}

	defer func() {
		if err := dockerClient.Close(); err != nil {
			HALogf(t, "failed to close docker client: %v", err)
		}
	}()

	HALog(t, "bringing up staged HA cluster")

	clients, err := bringUpHACluster(t, ctx, dockerClient)
	if err != nil {
		t.Fatalf("bring up HA cluster: %v", err)
	}

	t.Cleanup(func() {
		dumpClusterDiagnostics(t, ctx, dockerClient, haComposeDir, haNodeServices, clients)
	})

	_, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("failed to find leader: %v", err)
	}

	err = waitForAllNodesReady(ctx, clients)
	if err != nil {
		t.Fatalf("not all nodes became ready: %v", err)
	}

	// Find a follower to send the write to.
	var (
		follower    *client.Client
		followerIdx int
	)

	for i, c := range clients {
		status, err := c.GetStatus(ctx)
		if err != nil {
			t.Fatalf("failed to get status from node %d: %v", i+1, err)
		}

		if !status.Cluster.Enabled || status.Cluster.Role != "Follower" {
			continue
		}

		follower = c
		followerIdx = i + 1

		break
	}

	if follower == nil {
		t.Fatal("no follower found")
	}

	HALogf(t, "sending create-subscriber to follower node %d (will be proxied to leader)", followerIdx)

	// Write via the follower — the proxy middleware forwards to the leader
	// and waits for the local applied index to catch up before responding.
	err = follower.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
		Imsi:           "001019756139936",
		Key:            "0eefb0893e6f1c2855a3a244c6db1277",
		OPc:            "98da19bbc55e2a5b53857d10557b1d26",
		SequenceNumber: "000000000022",
		ProfileName:    "default",
	})
	if err != nil {
		t.Fatalf("failed to create subscriber via follower proxy: %v", err)
	}

	HALog(t, "subscriber created via follower proxy, reading back from the same follower")

	// Read-your-writes: the proxy waited for the local index to catch up,
	// so we should be able to read the subscriber back immediately.
	sub, err := follower.GetSubscriber(ctx, &client.GetSubscriberOptions{
		ID: "001019756139936",
	})
	if err != nil {
		t.Fatalf("failed to read subscriber from follower after proxied write: %v", err)
	}

	if sub.Imsi != "001019756139936" {
		t.Fatalf("follower returned subscriber with IMSI %q, expected %q", sub.Imsi, "001019756139936")
	}

	HALog(t, "read-your-writes on follower confirmed, verifying on leader")

	// Confirm the write landed on the leader as well.
	sub, err = leader.GetSubscriber(ctx, &client.GetSubscriberOptions{
		ID: "001019756139936",
	})
	if err != nil {
		t.Fatalf("failed to read subscriber from leader: %v", err)
	}

	if sub.Imsi != "001019756139936" {
		t.Fatalf("leader returned subscriber with IMSI %q, expected %q", sub.Imsi, "001019756139936")
	}

	assertMembershipConsistent(t, ctx, clients)

	HALog(t, "leader confirmed subscriber, follower proxy write test passed")
}

func TestIntegrationHALeaderFailure(t *testing.T) {
	suites.Require(t, suites.HA)

	beginHATest(t)

	ctx := context.Background()
	composeFile := ComposeFile()

	dockerClient, err := NewDockerClient()
	if err != nil {
		t.Fatalf("failed to create docker client: %v", err)
	}

	defer func() {
		if err := dockerClient.Close(); err != nil {
			HALogf(t, "failed to close docker client: %v", err)
		}
	}()

	HALog(t, "bringing up staged HA cluster")

	clients, err := bringUpHACluster(t, ctx, dockerClient)
	if err != nil {
		t.Fatalf("bring up HA cluster: %v", err)
	}

	t.Cleanup(func() {
		dumpClusterDiagnostics(t, ctx, dockerClient, haComposeDir, haNodeServices, clients)
	})

	leaderIdx, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("failed to find leader: %v", err)
	}

	err = waitForAllNodesReady(ctx, clients)
	if err != nil {
		t.Fatalf("not all nodes became ready: %v", err)
	}

	// Record the leader's node ID before stopping it, so we can match it in
	// the autopilot report afterward.
	leaderStatus, err := leader.GetStatus(ctx)
	if err != nil || !leaderStatus.Cluster.Enabled {
		t.Fatalf("failed to read leader status pre-stop: %v", err)
	}

	stoppedNodeID := leaderStatus.Cluster.NodeID

	// Build the survivor list (all nodes except the current leader).
	survivors := make([]*client.Client, 0, 2)

	for i, c := range clients {
		if i != leaderIdx {
			survivors = append(survivors, c)
		}
	}

	writer := startSubscriberWriter(t, ctx, survivors, "001019756150000")

	writerStopped := false

	t.Cleanup(func() {
		if !writerStopped {
			writer.stop()
		}
	})

	time.Sleep(2 * time.Second)

	leaderService := haNodeServices[leaderIdx]
	HALogf(t, "stopping leader %s (node %s)", leaderService, stoppedNodeID)

	err = dockerClient.ComposeStopWithFile(ctx, haComposeDir, composeFile, leaderService)
	if err != nil {
		t.Fatalf("failed to stop leader: %v", err)
	}

	HALog(t, "leader stopped, waiting for re-election among survivors")

	newLeader, err := waitForNewLeader(ctx, survivors)
	if err != nil {
		t.Fatalf("re-election failed: %v", err)
	}

	time.Sleep(2 * time.Second)

	writeReport, werr := writer.stopAndReport()
	writerStopped = true

	if werr != nil {
		t.Fatalf("background writer reported a permanent failure: %v", werr)
	}

	HALogf(t, "writer: %d ok, %d transient, %d attempts, longest gap %s",
		writeReport.success, writeReport.transient, writeReport.attempts, writeReport.maxGap)

	if writeReport.success < 2 {
		t.Fatalf("writer landed %d successful writes; too few to measure an outage window",
			writeReport.success)
	}

	const failoverWriteGapCeiling = 30 * time.Second

	if writeReport.maxGap > failoverWriteGapCeiling {
		t.Errorf("writes were unavailable for %s across the leader failure, ceiling is %s",
			writeReport.maxGap, failoverWriteGapCeiling)
	}

	HALog(t, "new leader elected, verifying autopilot reports stopped node unhealthy")

	apAfterKill, err := waitForAutopilotReportsUnhealthy(ctx, newLeader, stoppedNodeID)
	if err != nil {
		t.Fatalf("autopilot did not flag stopped node unhealthy: %v", err)
	}

	if apAfterKill.FailureTolerance != 0 {
		t.Fatalf("expected failureTolerance=0 after losing one voter, got %d (state=%+v)",
			apAfterKill.FailureTolerance, apAfterKill)
	}

	HALog(t, "autopilot reflects the outage; writing subscriber via new leader")

	err = newLeader.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
		Imsi:           "001019756139937",
		Key:            "0eefb0893e6f1c2855a3a244c6db1277",
		OPc:            "98da19bbc55e2a5b53857d10557b1d26",
		SequenceNumber: "000000000022",
		ProfileName:    "default",
	})
	if err != nil {
		t.Fatalf("failed to create subscriber on new leader: %v", err)
	}

	HALog(t, "subscriber created, reading from both surviving nodes")

	idx, err := leaderAppliedIndex(ctx, newLeader)
	if err != nil {
		t.Fatalf("failed to get leader applied index: %v", err)
	}

	err = waitForFollowerConvergence(ctx, survivors, idx)
	if err != nil {
		t.Fatalf("surviving follower did not converge: %v", err)
	}

	for i, c := range survivors {
		sub, err := c.GetSubscriber(ctx, &client.GetSubscriberOptions{
			ID: "001019756139937",
		})
		if err != nil {
			t.Fatalf("failed to read subscriber from survivor %d: %v", i+1, err)
		}

		if sub.Imsi != "001019756139937" {
			t.Fatalf("survivor %d returned IMSI %q, expected %q", i+1, sub.Imsi, "001019756139937")
		}

		HALogf(t, "survivor %d returned subscriber correctly", i+1)
	}

	HALogf(t, "restarting stopped node %s", leaderService)

	err = dockerClient.ComposeStartWithFile(ctx, haComposeDir, composeFile, leaderService)
	if err != nil {
		t.Fatalf("failed to restart node: %v", err)
	}

	restartedClient := clients[leaderIdx]

	HALog(t, "waiting for restarted node to become ready")

	err = waitForNodeReady(ctx, restartedClient)
	if err != nil {
		t.Fatalf("restarted node did not become ready: %v", err)
	}

	HALog(t, "restarted node ready, waiting for it to converge")

	err = waitForFollowerConvergence(ctx, []*client.Client{restartedClient}, idx)
	if err != nil {
		t.Fatalf("restarted node did not converge: %v", err)
	}

	sub, err := restartedClient.GetSubscriber(ctx, &client.GetSubscriberOptions{
		ID: "001019756139937",
	})
	if err != nil {
		t.Fatalf("failed to read subscriber from restarted node: %v", err)
	}

	if sub.Imsi != "001019756139937" {
		t.Fatalf("restarted node returned IMSI %q, expected %q", sub.Imsi, "001019756139937")
	}

	HALog(t, "restarted node returned subscriber correctly; verifying autopilot recovered")

	apRecovered, err := waitForAutopilotHealthy(ctx, newLeader, 1, 3)
	if err != nil {
		t.Fatalf("autopilot did not recover after node restart: %v", err)
	}

	HALogf(t, "autopilot recovered: failureTolerance=%d voters=%v",
		apRecovered.FailureTolerance, apRecovered.Voters)

	assertAckedWritesDurable(t, ctx, clients, writeReport)

	assertMembershipConsistent(t, ctx, clients)
}

func TestIntegrationHADrainLeadership(t *testing.T) {
	suites.Require(t, suites.HA)

	beginHATest(t)

	ctx := context.Background()

	dockerClient, err := NewDockerClient()
	if err != nil {
		t.Fatalf("failed to create docker client: %v", err)
	}

	defer func() {
		if err := dockerClient.Close(); err != nil {
			HALogf(t, "failed to close docker client: %v", err)
		}
	}()

	HALog(t, "bringing up staged HA cluster")

	clients, err := bringUpHACluster(t, ctx, dockerClient)
	if err != nil {
		t.Fatalf("bring up HA cluster: %v", err)
	}

	t.Cleanup(func() {
		dumpClusterDiagnostics(t, ctx, dockerClient, haComposeDir, haNodeServices, clients)
	})

	leaderIdx, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("failed to find leader: %v", err)
	}

	survivors := make([]*client.Client, 0, len(clients)-1)

	for i, c := range clients {
		if i != leaderIdx {
			survivors = append(survivors, c)
		}
	}

	err = waitForAllNodesReady(ctx, clients)
	if err != nil {
		t.Fatalf("not all nodes became ready: %v", err)
	}

	HALog(t, "draining the current leader")

	leaderStatus, err := leader.GetStatus(ctx)
	if err != nil || !leaderStatus.Cluster.Enabled {
		t.Fatalf("failed to read leader status pre-drain: %v", err)
	}

	drainResp, err := leader.DrainClusterMember(ctx, leaderStatus.Cluster.NodeID)
	if err != nil {
		t.Fatalf("DrainClusterMember failed: %v", err)
	}

	if drainResp.DrainState != "draining" && drainResp.DrainState != "drained" {
		t.Fatalf("expected drainState draining or drained, got %q", drainResp.DrainState)
	}

	HALog(t, "drain accepted, waiting for new leader")

	// The other two nodes should elect a new leader.
	newLeader, err := waitForNewLeader(ctx, survivors)
	if err != nil {
		t.Fatalf("no new leader after drain: %v", err)
	}

	// The drained node must no longer be the leader.
	if newLeader == leader {
		t.Fatal("new leader is the same client as the drained node")
	}

	HALog(t, "new leader confirmed, writing subscriber via new leader")

	err = newLeader.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
		Imsi:           "001019756139938",
		Key:            "0eefb0893e6f1c2855a3a244c6db1277",
		OPc:            "98da19bbc55e2a5b53857d10557b1d26",
		SequenceNumber: "000000000022",
		ProfileName:    "default",
	})
	if err != nil {
		t.Fatalf("failed to create subscriber on new leader: %v", err)
	}

	idx, err := leaderAppliedIndex(ctx, newLeader)
	if err != nil {
		t.Fatalf("failed to get leader applied index: %v", err)
	}

	err = waitForFollowerConvergence(ctx, clients, idx)
	if err != nil {
		t.Fatalf("followers did not converge: %v", err)
	}

	sub, err := newLeader.GetSubscriber(ctx, &client.GetSubscriberOptions{
		ID: "001019756139938",
	})
	if err != nil {
		t.Fatalf("failed to read subscriber from new leader: %v", err)
	}

	if sub.Imsi != "001019756139938" {
		t.Fatalf("new leader returned IMSI %q, expected %q", sub.Imsi, "001019756139938")
	}

	assertMembershipConsistent(t, ctx, clients)

	HALog(t, "writes continue on new leader, drain leadership test passed")
}

func TestIntegrationHAScaleUpDown(t *testing.T) {
	suites.Require(t, suites.HA)

	beginHATest(t)

	const scaleUpComposeDir = "compose/ha-scaleup/"

	ipFamily := DetectIPFamily()
	HALogf(t, "Running HA scale-up test in %s mode", ipFamily)

	ctx := context.Background()

	dockerClient, err := NewDockerClient()
	if err != nil {
		t.Fatalf("failed to create docker client: %v", err)
	}

	defer func() {
		if err := dockerClient.Close(); err != nil {
			HALogf(t, "failed to close docker client: %v", err)
		}
	}()

	composeFile := ComposeFile()

	dockerClient.ComposeCleanup(ctx)
	t.Cleanup(func() {
		dockerClient.ComposeDownWithFile(ctx, scaleUpComposeDir, composeFile)
	})

	HALog(t, "bringing up 3-node cluster via scaleup compose")

	// Reuse bringUpHACluster's staged startup logic against the
	// scaleup compose directory. We pass the scaleup-specific service
	// names and container names by first overriding the globals the
	// helper uses — cleaner would be a parameterised helper, but the
	// integration tests run serially so the override is safe.
	// scaleup compose has a 4th peer address reachable later; include it
	// in the baseline peers list so all configs match.
	clients, err := bringUpHAClusterAt(t, ctx, dockerClient, scaleUpComposeDir, haNodeServices, []string{ClusterAddressWithPort(4, 7000)})
	if err != nil {
		t.Fatalf("bring up 3-node cluster: %v", err)
	}

	t.Cleanup(func() {
		dumpClusterDiagnostics(t, ctx, dockerClient, scaleUpComposeDir, haNodeServices, clients)
	})

	leaderIdx, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("failed to find leader: %v", err)
	}

	if err := waitForAllNodesReady(ctx, clients); err != nil {
		t.Fatalf("not all nodes became ready: %v", err)
	}

	followerNode := 1
	if leaderIdx == 0 {
		followerNode = 2
	}

	followerSeed := []string{ClusterAddressWithPort(followerNode, 7000)}

	HALogf(t, "3-node cluster ready (leader is node %d), staging + starting 4th node as nonvoter seeded with follower node %d",
		leaderIdx+1, followerNode)

	if err := stageAndStartJoiner(ctx, dockerClient, leader, scaleUpComposeDir,
		"ella-core-4", 4, followerSeed, "nonvoter"); err != nil {
		t.Fatalf("stage + start node 4: %v", err)
	}

	node4URL := APIAddressForCluster(4)

	node4Client, err := newInsecureClient(node4URL)
	if err != nil {
		t.Fatalf("failed to create client for node 4: %v", err)
	}

	node4Client.SetToken(clients[0].GetToken())

	HALog(t, "waiting for node 4 to appear as nonvoter")

	err = waitForMemberSuffrage(ctx, leader, ClusterAddressWithPort(4, 7000), "nonvoter")
	if err != nil {
		t.Fatalf("node 4 did not join as nonvoter: %v", err)
	}

	HALog(t, "node 4 joined as nonvoter, promoting to voter")

	node4ID, err := memberIDAt(ctx, leader, ClusterAddressWithPort(4, 7000))
	if err != nil {
		t.Fatalf("resolve node 4 identity: %v", err)
	}

	err = leader.PromoteClusterMember(ctx, node4ID)
	if err != nil {
		t.Fatalf("failed to promote node 4: %v", err)
	}

	err = waitForMemberSuffrage(ctx, leader, ClusterAddressWithPort(4, 7000), "voter")
	if err != nil {
		t.Fatalf("node 4 did not become voter: %v", err)
	}

	// A node added after formation must get its own AMF Pointer: the
	// leader allocates it into the member row, and a duplicate would
	// make two nodes issue GUTIs under the same GUAMI.
	scaledMembers, err := leader.ListClusterMembers(ctx)
	if err != nil {
		t.Fatalf("list cluster members after scale-up: %v", err)
	}

	pointers := make(map[int]client.NodeID, len(scaledMembers))

	for _, m := range scaledMembers {
		if m.AMFPointer < 1 || m.AMFPointer > 63 {
			t.Fatalf("node %s holds AMF Pointer %d, want a value in [1, 63]", m.NodeID, m.AMFPointer)
		}

		if prev, dup := pointers[m.AMFPointer]; dup {
			t.Fatalf("nodes %s and %s share AMF Pointer %d after scale-up", prev, m.NodeID, m.AMFPointer)
		}

		pointers[m.AMFPointer] = m.NodeID
	}

	HALogf(t, "four members hold distinct AMF Pointers: %v", pointers)

	HALog(t, "node 4 promoted to voter, writing subscriber on leader")

	err = leader.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
		Imsi:           "001019756139939",
		Key:            "0eefb0893e6f1c2855a3a244c6db1277",
		OPc:            "98da19bbc55e2a5b53857d10557b1d26",
		SequenceNumber: "000000000022",
		ProfileName:    "default",
	})
	if err != nil {
		t.Fatalf("failed to create subscriber on leader: %v", err)
	}

	HALog(t, "subscriber created, waiting for node 4 to converge")

	idx, err := leaderAppliedIndex(ctx, leader)
	if err != nil {
		t.Fatalf("failed to get leader applied index: %v", err)
	}

	err = waitForFollowerConvergence(ctx, []*client.Client{node4Client}, idx)
	if err != nil {
		t.Fatalf("node 4 did not converge: %v", err)
	}

	sub, err := node4Client.GetSubscriber(ctx, &client.GetSubscriberOptions{
		ID: "001019756139939",
	})
	if err != nil {
		t.Fatalf("failed to read subscriber from node 4: %v", err)
	}

	if sub.Imsi != "001019756139939" {
		t.Fatalf("node 4 returned IMSI %q, expected %q", sub.Imsi, "001019756139939")
	}

	HALog(t, "node 4 returned subscriber correctly, scaling back down to 3 nodes")

	// --- Scale down: drain and remove node 4 from the cluster (4 → 3) ---

	if _, err := leader.DrainClusterMember(ctx, node4ID); err != nil {
		t.Fatalf("failed to drain node 4: %v", err)
	}

	if err := waitForDrained(ctx, leader, node4ID); err != nil {
		t.Fatalf("node 4 never completed its drain: %v", err)
	}

	err = leader.RemoveClusterMember(ctx, node4ID, false)
	if err != nil {
		t.Fatalf("failed to remove node 4 from cluster: %v", err)
	}

	HALog(t, "node 4 removed from Raft, verifying cluster members")

	members, err := leader.ListClusterMembers(ctx)
	if err != nil {
		t.Fatalf("failed to list cluster members: %v", err)
	}

	for _, m := range members {
		if m.NodeID == node4ID {
			t.Fatal("removed node 4 still present in cluster members")
		}
	}

	if len(members) != 3 {
		t.Fatalf("expected 3 cluster members after removal, got %d", len(members))
	}

	HALog(t, "cluster members verified (3 members), exercising removed-node fence")

	// removedNodeFence (cluster_http_mux.go) returns 410 → 502 to the
	// caller. Cert revocation is a secondary defence; either failure
	// mode is acceptable as long as the request doesn't succeed.

	if _, err := node4Client.GetStatus(ctx); err != nil {
		t.Fatalf("removed node 4's API is unreachable, cannot exercise fence: %v", err)
	}

	const fencedIMSI = "001019756139940"

	err = node4Client.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
		Imsi:           fencedIMSI,
		Key:            "0eefb0893e6f1c2855a3a244c6db1277",
		OPc:            "98da19bbc55e2a5b53857d10557b1d26",
		SequenceNumber: "000000000022",
		ProfileName:    "default",
	})
	if err == nil {
		t.Fatal("CreateSubscriber via removed node 4 succeeded; fence regression")
	}

	HALogf(t, "write via removed node correctly rejected: %v", err)

	if _, err := node4Client.MintClusterJoinToken(ctx, &client.MintJoinTokenOptions{
		TTLSeconds: 60,
	}); err == nil {
		t.Fatal("MintClusterJoinToken via removed node 4 succeeded; fence regression")
	}

	if _, err := leader.GetSubscriber(ctx, &client.GetSubscriberOptions{
		ID: fencedIMSI,
	}); err == nil {
		t.Fatal("subscriber written via removed node was applied on the leader; fence is broken")
	}

	HALog(t, "removed-node fence rejected both write paths and nothing leaked to the leader")

	HALog(t, "stopping removed node container")

	err = dockerClient.ComposeStopWithFile(ctx, scaleUpComposeDir, composeFile, "ella-core-4")
	if err != nil {
		t.Fatalf("failed to stop ella-core-4: %v", err)
	}

	HALog(t, "writing subscriber on 3-node cluster after scale-down")

	err = leader.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
		Imsi:           "001019756139942",
		Key:            "0eefb0893e6f1c2855a3a244c6db1277",
		OPc:            "98da19bbc55e2a5b53857d10557b1d26",
		SequenceNumber: "000000000022",
		ProfileName:    "default",
	})
	if err != nil {
		t.Fatalf("failed to create subscriber after scale-down: %v", err)
	}

	idx, err = leaderAppliedIndex(ctx, leader)
	if err != nil {
		t.Fatalf("failed to get leader applied index: %v", err)
	}

	err = waitForFollowerConvergence(ctx, clients, idx)
	if err != nil {
		t.Fatalf("followers did not converge after scale-down: %v", err)
	}

	sub, err = leader.GetSubscriber(ctx, &client.GetSubscriberOptions{
		ID: "001019756139942",
	})
	if err != nil {
		t.Fatalf("failed to read subscriber after scale-down: %v", err)
	}

	if sub.Imsi != "001019756139942" {
		t.Fatalf("leader returned IMSI %q, expected %q", sub.Imsi, "001019756139942")
	}

	assertMembershipConsistent(t, ctx, clients)

	HALog(t, "3-node cluster operational after scale-down, scale up/down test passed")
}

func TestIntegrationHAQuorumRecovery(t *testing.T) {
	suites.Require(t, suites.HA)

	beginHATest(t)

	ctx := context.Background()
	composeFile := ComposeFile()

	dockerClient, err := NewDockerClient()
	if err != nil {
		t.Fatalf("failed to create docker client: %v", err)
	}

	defer func() {
		if err := dockerClient.Close(); err != nil {
			HALogf(t, "failed to close docker client: %v", err)
		}
	}()

	HALog(t, "bringing up staged HA cluster")

	clients, err := bringUpHACluster(t, ctx, dockerClient)
	if err != nil {
		t.Fatalf("bring up HA cluster: %v", err)
	}

	t.Cleanup(func() {
		dumpClusterDiagnostics(t, ctx, dockerClient, haComposeDir, haNodeServices, clients)
	})

	_, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("failed to find leader: %v", err)
	}

	err = waitForAllNodesReady(ctx, clients)
	if err != nil {
		t.Fatalf("not all nodes became ready: %v", err)
	}

	HALog(t, "cluster ready, writing subscriber before total shutdown")

	err = leader.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
		Imsi:           "001019756139940",
		Key:            "0eefb0893e6f1c2855a3a244c6db1277",
		OPc:            "98da19bbc55e2a5b53857d10557b1d26",
		SequenceNumber: "000000000022",
		ProfileName:    "default",
	})
	if err != nil {
		t.Fatalf("failed to create subscriber: %v", err)
	}

	idx, err := leaderAppliedIndex(ctx, leader)
	if err != nil {
		t.Fatalf("failed to get leader applied index: %v", err)
	}

	err = waitForFollowerConvergence(ctx, clients, idx)
	if err != nil {
		t.Fatalf("followers did not converge: %v", err)
	}

	container1, err := dockerClient.ResolveComposeContainer(ctx, "ha", "ella-core-1")
	if err != nil {
		t.Fatalf("failed to resolve container for ella-core-1: %v", err)
	}

	container2, err := dockerClient.ResolveComposeContainer(ctx, "ha", "ella-core-2")
	if err != nil {
		t.Fatalf("failed to resolve container for ella-core-2: %v", err)
	}

	// The raft directory is derived from db.path in the node config.
	// db.path is "/data/ella.db", so dataDir = "/data" and raftDir = "/data/raft/".
	const containerRaftDir = "/data/raft"

	node1ID, err := nodeIDOf(ctx, clients[0])
	if err != nil {
		t.Fatalf("failed to resolve identity of ella-core-1: %v", err)
	}

	node2ID, err := nodeIDOf(ctx, clients[1])
	if err != nil {
		t.Fatalf("failed to resolve identity of ella-core-2: %v", err)
	}

	HALog(t, "stopping all 3 nodes (total quorum loss)")

	for _, svc := range haNodeServices {
		if err := dockerClient.ComposeStopWithFile(ctx, haComposeDir, composeFile, svc); err != nil {
			t.Fatalf("failed to stop %s: %v", svc, err)
		}
	}

	// Build peers.json listing only nodes 1 and 2.
	// Format expected by hashicorp/raft ReadConfigJSON:
	//   [{"id": "<serverID>", "address": "<raft bind addr>"}]
	type recoveryPeer struct {
		ID      string `json:"id"`
		Address string `json:"address"`
	}

	peers := []recoveryPeer{
		{ID: string(node1ID), Address: ClusterAddressWithPort(1, 7000)},
		{ID: string(node2ID), Address: ClusterAddressWithPort(2, 7000)},
	}

	peersJSON, err := json.MarshalIndent(peers, "", "  ")
	if err != nil {
		t.Fatalf("failed to marshal peers.json: %v", err)
	}

	tmpDir := t.TempDir()
	peersPath := filepath.Join(tmpDir, "peers.json")

	err = os.WriteFile(peersPath, peersJSON, 0o644)
	if err != nil {
		t.Fatalf("failed to write peers.json: %v", err)
	}

	destPath := filepath.Join(containerRaftDir, "peers.json")
	HALogf(t, "copying peers.json to %s in containers for nodes 1 and 2", destPath)

	err = dockerClient.CopyFileToContainer(ctx, container1, peersPath, destPath)
	if err != nil {
		t.Fatalf("failed to copy peers.json to node 1: %v", err)
	}

	err = dockerClient.CopyFileToContainer(ctx, container2, peersPath, destPath)
	if err != nil {
		t.Fatalf("failed to copy peers.json to node 2: %v", err)
	}

	HALog(t, "starting nodes 1 and 2 (node 3 stays down)")

	err = dockerClient.ComposeStartWithFile(ctx, haComposeDir, composeFile, "ella-core-1")
	if err != nil {
		t.Fatalf("failed to start ella-core-1: %v", err)
	}

	err = dockerClient.ComposeStartWithFile(ctx, haComposeDir, composeFile, "ella-core-2")
	if err != nil {
		t.Fatalf("failed to start ella-core-2: %v", err)
	}

	// Wait for the 2-node cluster to elect a leader.
	recoveredClients := []*client.Client{clients[0], clients[1]}

	err = waitForClusterReady(ctx, recoveredClients)
	if err != nil {
		t.Fatalf("recovered cluster not ready: %v", err)
	}

	_, recoveredLeader, err := findLeader(ctx, recoveredClients)
	if err != nil {
		t.Fatalf("no leader in recovered cluster: %v", err)
	}

	HALog(t, "recovered cluster has a leader, verifying data survived")

	sub, err := recoveredLeader.GetSubscriber(ctx, &client.GetSubscriberOptions{
		ID: "001019756139940",
	})
	if err != nil {
		t.Fatalf("failed to read subscriber from recovered leader: %v", err)
	}

	if sub.Imsi != "001019756139940" {
		t.Fatalf("recovered leader returned IMSI %q, expected %q", sub.Imsi, "001019756139940")
	}

	assertMembershipConsistent(t, ctx, recoveredClients)

	HALog(t, "data survived quorum-loss recovery, test passed")
}

// TestIntegrationHADisasterRecovery simulates the worst-case DR
// scenario: take a backup on a healthy 3-node cluster, destroy every
// voter (stop containers + drop volumes), then reconstruct the cluster
// from the archive on a fresh host.
//
// This end-to-end exercises:
//   - backup archive shape (ella.db carrying the cluster_node_certs
//     pin registry and the join-token HMAC key)
//   - maybeRestoreFromBundle + ExtractForRestore on first boot
//   - the DR self-cert path: no cert on disk + clusterID populated ⇒
//     the restored leader generates its own self-signed cert and
//     re-registers its own pin during setupLeaderPKI
//   - pin map seeded from the on-disk DB at startup so the listener
//     accepts handshakes immediately on boot
//   - fresh joiners authenticating against the restored cluster
func TestIntegrationHADisasterRecovery(t *testing.T) {
	suites.Require(t, suites.HA)

	beginHATest(t)

	ctx := context.Background()

	dockerClient, err := NewDockerClient()
	if err != nil {
		t.Fatalf("failed to create docker client: %v", err)
	}

	defer func() {
		if err := dockerClient.Close(); err != nil {
			HALogf(t, "failed to close docker client: %v", err)
		}
	}()

	dockerClient.ComposeCleanup(ctx)

	t.Cleanup(func() {
		dockerClient.ComposeDownWithFile(ctx, haComposeDir, ComposeFile())
	})

	HALog(t, "bringing up staged HA cluster")

	clients, err := bringUpHACluster(t, ctx, dockerClient)
	if err != nil {
		t.Fatalf("bring up HA cluster: %v", err)
	}

	t.Cleanup(func() {
		dumpClusterDiagnostics(t, ctx, dockerClient, haComposeDir, haNodeServices, clients)
	})

	_, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("failed to find leader: %v", err)
	}

	if err := waitForAllNodesReady(ctx, clients); err != nil {
		t.Fatalf("not all nodes became ready: %v", err)
	}

	// Capture the admin token before teardown — it's valid after DR
	// because api_tokens rows come back with the rest of the
	// replicated state.
	adminToken := leader.GetToken()
	if adminToken == "" {
		t.Fatal("leader client has no token; initialize flow did not wire it")
	}

	const (
		imsiPreDR  = "001019756139970"
		imsiPostDR = "001019756139971"
	)

	createSub := func(c *client.Client, imsi string) error {
		return c.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
			Imsi:           imsi,
			Key:            "0eefb0893e6f1c2855a3a244c6db1277",
			OPc:            "98da19bbc55e2a5b53857d10557b1d26",
			SequenceNumber: "000000000022",
			ProfileName:    "default",
		})
	}

	HALog(t, "creating pre-DR subscriber")

	if err := createSub(leader, imsiPreDR); err != nil {
		t.Fatalf("create pre-DR subscriber: %v", err)
	}

	idx, err := leaderAppliedIndex(ctx, leader)
	if err != nil {
		t.Fatalf("leader applied index: %v", err)
	}

	if err := waitForFollowerConvergence(ctx, clients, idx); err != nil {
		t.Fatalf("followers did not converge before backup: %v", err)
	}

	backupPath := filepath.Join(t.TempDir(), "backup.tar.gz")

	HALogf(t, "creating backup on leader at %s", backupPath)

	if err := leader.CreateBackup(ctx, &client.CreateBackupParams{Path: backupPath}); err != nil {
		t.Fatalf("create backup: %v", err)
	}

	if info, err := os.Stat(backupPath); err != nil {
		t.Fatalf("stat backup: %v", err)
	} else if info.Size() == 0 {
		t.Fatal("backup file is empty")
	}

	HALog(t, "saving the encryption key before the teardown")

	encryptionKey, err := readNodeFile(ctx, nodeContainer(t, ctx, dockerClient, haComposeDir, 1), encryptionKeyPath)
	if err != nil {
		t.Fatalf("save the encryption key: %v", err)
	}

	HALog(t, "tearing down entire cluster (all volumes dropped)")

	dockerClient.ComposeDownWithFile(ctx, haComposeDir, ComposeFile())

	// Fresh cluster config: node 1 as founder, no join-token, same
	// peers list so joiners can later use the same address set.
	peers := []string{
		ClusterAddressWithPort(1, 7000),
		ClusterAddressWithPort(2, 7000),
		ClusterAddressWithPort(3, 7000),
	}

	if err := writeNodeConfig(haComposeDir, 1, nil, "", ""); err != nil {
		t.Fatalf("write node 1 config: %v", err)
	}

	HALog(t, "creating node 1 container (not started) so we can stage restore.bundle")

	if err := dockerClient.ComposeCreateWithFile(ctx, haComposeDir, ComposeFile(), haNodeServices[0]); err != nil {
		t.Fatalf("compose create node 1: %v", err)
	}

	container1, err := dockerClient.ResolveComposeContainer(ctx, "ha", haNodeServices[0])
	if err != nil {
		t.Fatalf("resolve node 1 container: %v", err)
	}

	if err := dockerClient.CopyBytesToContainer(ctx, container1, encryptionKey, encryptionKeyPath, 0o600); err != nil {
		t.Fatalf("install the encryption key on node 1: %v", err)
	}

	HALogf(t, "copying backup into %s:/data/restore.bundle", container1)

	if err := dockerClient.CopyFileToContainer(ctx, container1, backupPath, "/data/restore.bundle"); err != nil {
		t.Fatalf("copy restore.bundle to node 1: %v", err)
	}

	HALog(t, "starting node 1 — runtime should extract restore.bundle and self-sign a fresh cluster cert")

	if err := dockerClient.ComposeStartWithFile(ctx, haComposeDir, ComposeFile(), haNodeServices[0]); err != nil {
		t.Fatalf("start node 1: %v", err)
	}

	restoredNode1, err := newInsecureClient(APIAddressForCluster(1))
	if err != nil {
		t.Fatalf("node 1 client: %v", err)
	}

	if err := waitForNodeReady(ctx, restoredNode1); err != nil {
		t.Fatalf("restored node 1 never became ready: %v", err)
	}

	// The admin token from the backup is still valid — api_tokens rows
	// come back with the rest of the replicated state.
	restoredNode1.SetToken(adminToken)

	HALog(t, "verifying pre-DR subscriber survived on the restored node")

	sub, err := restoredNode1.GetSubscriber(ctx, &client.GetSubscriberOptions{ID: imsiPreDR})
	if err != nil {
		t.Fatalf("read pre-DR subscriber from restored node 1: %v", err)
	}

	if sub.Imsi != imsiPreDR {
		t.Fatalf("restored node returned IMSI %q, want %q", sub.Imsi, imsiPreDR)
	}

	assertCredentials(t, ctx, restoredNode1, imsiPreDR, "0eefb0893e6f1c2855a3a244c6db1277", "98da19bbc55e2a5b53857d10557b1d26", "on the restored node")

	HALog(t, "verifying restored node is a functional leader (can mint join tokens)")

	status, err := restoredNode1.GetStatus(ctx)
	if err != nil {
		t.Fatalf("status on restored node: %v", err)
	}

	if !status.Cluster.Enabled || status.Cluster.Role != "Leader" {
		t.Fatalf("restored node role = %v, want Leader", status.Cluster)
	}

	HALog(t, "staging fresh joiners for nodes 2 and 3")

	for _, i := range []int{2, 3} {
		if err := stageAndStartJoiner(ctx, dockerClient, restoredNode1, haComposeDir, haNodeServices[i-1], i, peers, ""); err != nil {
			t.Fatalf("stage joiner node %d: %v", i, err)
		}
	}

	clientsAfterDR, err := newHANodeClients()
	if err != nil {
		t.Fatalf("ha node clients after DR: %v", err)
	}

	for _, c := range clientsAfterDR {
		c.SetToken(adminToken)
	}

	if err := waitForClusterReady(ctx, clientsAfterDR); err != nil {
		t.Fatalf("cluster not ready after DR: %v", err)
	}

	if err := waitForAllNodesReady(ctx, clientsAfterDR); err != nil {
		t.Fatalf("not all nodes ready after DR: %v", err)
	}

	idx, err = leaderAppliedIndex(ctx, restoredNode1)
	if err != nil {
		t.Fatalf("leader applied index after DR: %v", err)
	}

	if err := waitForFollowerConvergence(ctx, clientsAfterDR, idx); err != nil {
		t.Fatalf("followers did not converge after DR: %v", err)
	}

	HALog(t, "verifying pre-DR subscriber is visible on every node")

	for i, c := range clientsAfterDR {
		got, err := c.GetSubscriber(ctx, &client.GetSubscriberOptions{ID: imsiPreDR})
		if err != nil {
			t.Fatalf("read pre-DR subscriber from node %d: %v", i+1, err)
		}

		if got.Imsi != imsiPreDR {
			t.Fatalf("node %d returned IMSI %q, want %q", i+1, got.Imsi, imsiPreDR)
		}
	}

	HALog(t, "verifying writes resume after DR")

	if err := createSub(restoredNode1, imsiPostDR); err != nil {
		t.Fatalf("post-DR write: %v", err)
	}

	idx, err = leaderAppliedIndex(ctx, restoredNode1)
	if err != nil {
		t.Fatalf("leader applied index after post-DR write: %v", err)
	}

	if err := waitForFollowerConvergence(ctx, clientsAfterDR, idx); err != nil {
		t.Fatalf("followers did not converge after post-DR write: %v", err)
	}

	for i, c := range clientsAfterDR {
		got, err := c.GetSubscriber(ctx, &client.GetSubscriberOptions{ID: imsiPostDR})
		if err != nil {
			t.Fatalf("read post-DR subscriber from node %d: %v", i+1, err)
		}

		if got.Imsi != imsiPostDR {
			t.Fatalf("node %d returned IMSI %q, want %q", i+1, got.Imsi, imsiPostDR)
		}
	}

	assertMembershipConsistent(t, ctx, clientsAfterDR)

	HALog(t, "disaster-recovery test passed")
}

// TestIntegrationHANetworkPartition partitions the current leader from
// the other voters by dropping cluster-port (7000) traffic via
// iptables-nft / ip6tables-nft inside its container, asserts a new
// leader elects, writes on the isolated leader fail, and the
// formerly-isolated node converges after heal.
//
// The rock ships iptables-nft but no /usr/sbin/iptables symlink
// (bare-base rocks skip update-alternatives), so we use the absolute
// path of the family-specific binary.
func TestIntegrationHANetworkPartition(t *testing.T) {
	suites.Require(t, suites.HA)

	beginHATest(t)

	ctx := context.Background()

	dockerClient, err := NewDockerClient()
	if err != nil {
		t.Fatalf("failed to create docker client: %v", err)
	}

	defer func() {
		if err := dockerClient.Close(); err != nil {
			HALogf(t, "failed to close docker client: %v", err)
		}
	}()

	HALog(t, "bringing up staged HA cluster")

	clients, err := bringUpHACluster(t, ctx, dockerClient)
	if err != nil {
		t.Fatalf("bring up HA cluster: %v", err)
	}

	t.Cleanup(func() {
		dumpClusterDiagnostics(t, ctx, dockerClient, haComposeDir, haNodeServices, clients)
	})

	leaderIdx, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("failed to find leader: %v", err)
	}

	if err := waitForAllNodesReady(ctx, clients); err != nil {
		t.Fatalf("not all nodes ready: %v", err)
	}

	leaderStatus, err := leader.GetStatus(ctx)
	if err != nil || !leaderStatus.Cluster.Enabled {
		t.Fatalf("read leader status: %v", err)
	}

	isolatedNodeID := leaderStatus.Cluster.NodeID
	leaderService := haNodeServices[leaderIdx]

	leaderContainer, err := dockerClient.ResolveComposeContainer(ctx, "ha", leaderService)
	if err != nil {
		t.Fatalf("resolve leader container: %v", err)
	}

	survivors := make([]*client.Client, 0, 2)

	for i, c := range clients {
		if i != leaderIdx {
			survivors = append(survivors, c)
		}
	}

	HALogf(t, "partitioning %s (node %s) on cluster port 7000", leaderService, isolatedNodeID)

	if err := partitionClusterPort(ctx, dockerClient, leaderContainer); err != nil {
		t.Fatalf("apply partition: %v", err)
	}

	healed := false

	t.Cleanup(func() {
		if healed {
			return
		}

		if err := healClusterPort(ctx, dockerClient, leaderContainer); err != nil {
			HALogf(t, "cleanup heal failed: %v", err)
		}
	})

	HALog(t, "partition applied, waiting for survivors to elect a new leader")

	newLeader, err := waitForNewLeader(ctx, survivors)
	if err != nil {
		t.Fatalf("survivors did not elect a new leader: %v", err)
	}

	newLeaderStatus, err := newLeader.GetStatus(ctx)
	if err != nil || !newLeaderStatus.Cluster.Enabled {
		t.Fatalf("read new leader status: %v", err)
	}

	if newLeaderStatus.Cluster.NodeID == isolatedNodeID {
		t.Fatalf("new leader node-id %s matches isolated node; partition not effective",
			isolatedNodeID)
	}

	HALogf(t, "new leader is node %s", newLeaderStatus.Cluster.NodeID)

	const survivorIMSI = "001019756140001"

	if err := newLeader.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
		Imsi:           survivorIMSI,
		Key:            "0eefb0893e6f1c2855a3a244c6db1277",
		OPc:            "98da19bbc55e2a5b53857d10557b1d26",
		SequenceNumber: "000000000022",
		ProfileName:    "default",
	}); err != nil {
		t.Fatalf("write on new leader: %v", err)
	}

	idx, err := leaderAppliedIndex(ctx, newLeader)
	if err != nil {
		t.Fatalf("new leader applied index: %v", err)
	}

	if err := waitForFollowerConvergence(ctx, survivors, idx); err != nil {
		t.Fatalf("survivor follower did not converge: %v", err)
	}

	HALog(t, "write to majority side succeeded, attempting write on isolated former leader")

	// 503 (propose times out before lease expiry) or 502 (proxy
	// can't reach a leader after step-down) are both acceptable;
	// success would mean split-brain.
	isolatedClient := clients[leaderIdx]

	if err := waitForRoleLeft(ctx, isolatedClient, "Leader", 60*time.Second); err != nil {
		t.Fatalf("isolated former leader did not step down: %v", err)
	}

	if _, err := isolatedClient.GetProfile(ctx, &client.GetProfileOptions{Name: "default"}); err != nil {
		t.Fatalf("isolated node stopped serving reads of pre-partition data: %v", err)
	}

	writeCtx, writeCancel := context.WithTimeout(ctx, 30*time.Second)

	err = isolatedClient.CreateSubscriber(writeCtx, &client.CreateSubscriberOptions{
		Imsi:           "001019756140002",
		Key:            "0eefb0893e6f1c2855a3a244c6db1277",
		OPc:            "98da19bbc55e2a5b53857d10557b1d26",
		SequenceNumber: "000000000022",
		ProfileName:    "default",
	})

	writeCancel()

	if err == nil {
		t.Fatal("isolated former leader accepted a write while partitioned; split-brain regression")
	}

	if _, aliveErr := isolatedClient.GetProfile(ctx, &client.GetProfileOptions{Name: "default"}); aliveErr != nil {
		t.Fatalf("isolated node stopped answering after the rejected write, so the rejection proves nothing: %v", aliveErr)
	}

	HALogf(t, "write on isolated former leader correctly rejected: %v", err)

	HALog(t, "healing partition")

	if err := healClusterPort(ctx, dockerClient, leaderContainer); err != nil {
		t.Fatalf("heal partition: %v", err)
	}

	healed = true

	HALog(t, "waiting for formerly isolated node to converge with new leader's state")

	postHealIdx, err := leaderAppliedIndex(ctx, newLeader)
	if err != nil {
		t.Fatalf("leader applied index after heal: %v", err)
	}

	if err := waitForFollowerConvergence(ctx, []*client.Client{isolatedClient}, postHealIdx); err != nil {
		t.Fatalf("formerly isolated node did not converge: %v", err)
	}

	sub, err := isolatedClient.GetSubscriber(ctx, &client.GetSubscriberOptions{ID: survivorIMSI})
	if err != nil {
		t.Fatalf("read survivor IMSI from formerly isolated node: %v", err)
	}

	if sub.Imsi != survivorIMSI {
		t.Fatalf("formerly isolated node IMSI mismatch: got %q want %q", sub.Imsi, survivorIMSI)
	}

	assertMembershipConsistent(t, ctx, clients)

	HALog(t, "formerly isolated node converged after heal; partition test passed")
}

// Both --dport and --sport on INPUT and OUTPUT: peer connections are
// bidirectional and either side may use port 7000 as src or dst.
var clusterPortPartitionRules = [][]string{
	{"INPUT", "--dport", "7000"},
	{"INPUT", "--sport", "7000"},
	{"OUTPUT", "--dport", "7000"},
	{"OUTPUT", "--sport", "7000"},
}

// firewallBinariesForFamily picks the iptables variant matching
// IP_VERSION. iptables-nft handles IPv4 only; v4 rules in IPv6 mode
// are silently no-ops.
func firewallBinariesForFamily() []string {
	switch DetectIPFamily() {
	case IPv6Only:
		return []string{"/usr/sbin/ip6tables-nft"}
	case DualStack:
		return []string{"/usr/sbin/iptables-nft", "/usr/sbin/ip6tables-nft"}
	default:
		return []string{"/usr/sbin/iptables-nft"}
	}
}

func partitionClusterPort(ctx context.Context, dc *DockerClient, container string) error {
	for _, bin := range firewallBinariesForFamily() {
		for _, rule := range clusterPortPartitionRules {
			argv := append([]string{bin, "-A", rule[0], "-p", "tcp"}, rule[1:]...)
			argv = append(argv, "-j", "DROP")

			if _, err := dc.Exec(ctx, container, argv, false, 10*time.Second, nil); err != nil {
				return fmt.Errorf("apply %v: %w", argv, err)
			}
		}
	}

	return nil
}

func healClusterPort(ctx context.Context, dc *DockerClient, container string) error {
	var firstErr error

	for _, bin := range firewallBinariesForFamily() {
		for _, rule := range clusterPortPartitionRules {
			argv := append([]string{bin, "-D", rule[0], "-p", "tcp"}, rule[1:]...)
			argv = append(argv, "-j", "DROP")

			// Best-effort: keep removing the rest so we never leave
			// a half-partitioned node.
			if _, err := dc.Exec(ctx, container, argv, false, 10*time.Second, nil); err != nil && firstErr == nil {
				firstErr = fmt.Errorf("delete %v: %w", argv, err)
			}
		}
	}

	return firstErr
}

func waitForRoleLeft(ctx context.Context, c *client.Client, role string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)

	var (
		lastRole string
		lastErr  error
	)

	for time.Now().Before(deadline) {
		status, err := c.GetStatus(ctx)

		switch {
		case err != nil:
			lastErr = err
		case !status.Cluster.Enabled:
			lastErr = fmt.Errorf("status response carries no cluster section")
		default:
			lastErr = nil
			lastRole = status.Cluster.Role

			if lastRole != role {
				return nil
			}
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for role %q to change: %w", role, ctx.Err())
		case <-time.After(time.Second):
		}
	}

	if lastErr != nil {
		return fmt.Errorf("node unreachable while waiting for role %q to change after %v: %w", role, timeout, lastErr)
	}

	return fmt.Errorf("node still reports role %q after %v", lastRole, timeout)
}
