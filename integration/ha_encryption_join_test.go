// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/integration/suites"
)

const joinerNode = 4

func encryptionSeeds() []string {
	return []string{ClusterAddressWithPort(1, 7000), ClusterAddressWithPort(2, 7000), ClusterAddressWithPort(3, 7000)}
}

func stageEncryptionJoiner(t *testing.T, ctx context.Context, dc *DockerClient, key []byte, encryptionBlock string) string {
	t.Helper()

	if err := writeNodeConfig(encryptionComposeDir, joinerNode, nil, "", ""); err != nil {
		t.Fatalf("write node 4 config: %v", err)
	}

	setNodeEncryptionConfig(t, joinerNode, encryptionBlock)

	if err := dc.ComposeCreateWithFile(ctx, encryptionComposeDir, ComposeFile(), nodeService(joinerNode)); err != nil {
		t.Fatalf("create node 4: %v", err)
	}

	container := nodeContainer(t, ctx, dc, encryptionComposeDir, joinerNode)

	if key != nil {
		writeNodeFile(t, ctx, dc, container, encryptionKeyPath, key)
	}

	startNode(t, ctx, dc, encryptionComposeDir, joinerNode)

	c, err := newInsecureClient(APIAddressForCluster(joinerNode))
	if err != nil {
		t.Fatalf("client for node 4: %v", err)
	}

	if err := waitForAPIReachable(ctx, c); err != nil {
		t.Fatalf("node 4 API: %v", err)
	}

	return container
}

func removeEncryptionJoiner(t *testing.T, ctx context.Context, leader *client.Client) {
	t.Helper()

	if members, err := leader.ListClusterMembers(ctx); err == nil {
		if m, ok := memberByAddress(members, joinerNode); ok {
			if err := leader.RemoveClusterMember(ctx, m.NodeID, true); err != nil {
				t.Fatalf("remove node 4 from the cluster: %v", err)
			}
		}
	}

	rm := exec.CommandContext(ctx, "docker", "compose", "-f", ComposeFile(), "rm", "-sf", nodeService(joinerNode))
	rm.Dir = encryptionComposeDir

	if out, err := rm.CombinedOutput(); err != nil {
		t.Fatalf("remove node 4: %v: %s", err, out)
	}

	vol := exec.CommandContext(ctx, "docker", "volume", "rm", "-f", composeProject(encryptionComposeDir)+"_data4")
	if out, err := vol.CombinedOutput(); err != nil {
		t.Fatalf("remove the volume of node 4: %v: %s", err, out)
	}
}

func joinNode4(t *testing.T, ctx context.Context, leader *client.Client) {
	t.Helper()

	tok, err := leader.MintClusterJoinToken(ctx, &client.MintJoinTokenOptions{TTLSeconds: 600})
	if err != nil {
		t.Fatalf("mint a join token: %v", err)
	}

	if err := joinViaAPI(ctx, APIAddressForCluster(joinerNode), tok.Token, encryptionSeeds(), ""); err != nil {
		t.Fatalf("submit the join to node 4: %v", err)
	}
}

func waitForJoinError(t *testing.T, ctx context.Context, node int, fragment string) string {
	t.Helper()

	deadline := time.Now().Add(2 * time.Minute)

	var state, joinErr string

	for time.Now().Before(deadline) {
		s, e, err := getJoinState(ctx, APIAddressForCluster(node))
		if err == nil {
			state, joinErr = s, e
			if s == "joined" {
				t.Fatalf("node %d joined, want the join refused", node)
			}

			if strings.Contains(e, fragment) {
				return e
			}
		}

		time.Sleep(time.Second)
	}

	t.Fatalf("node %d join never failed with %q: state %q, error %q", node, fragment, state, joinErr)

	return ""
}

func assertNotMember(t *testing.T, ctx context.Context, leader *client.Client, node int) {
	t.Helper()

	members, err := leader.ListClusterMembers(ctx)
	if err != nil {
		t.Fatalf("list members: %v", err)
	}

	if m, ok := memberByAddress(members, node); ok {
		t.Fatalf("node %d is a member, want it refused: %+v", node, m)
	}
}

func waitForJoinedNode4(t *testing.T, ctx context.Context, leader *client.Client) *client.Client {
	t.Helper()

	if err := waitForJoinState(ctx, APIAddressForCluster(joinerNode), "joined"); err != nil {
		t.Fatalf("node 4 did not join: %v", err)
	}

	waitForMember(t, ctx, leader, joinerNode, "a member", func(client.ClusterMember) bool { return true }, 2*time.Minute)

	c, err := newInsecureClient(APIAddressForCluster(joinerNode))
	if err != nil {
		t.Fatalf("client for node 4: %v", err)
	}

	c.SetToken(leader.GetToken())

	if err := waitForNodeReady(ctx, c); err != nil {
		t.Fatalf("node 4 not ready: %v", err)
	}

	waitForEncryptionCheck(t, ctx, joinerNode, true, 2*time.Minute)

	return c
}

func replacedKeyFiles(t *testing.T, ctx context.Context, container string) []string {
	t.Helper()

	out := mustNodeShell(t, ctx, container, "ls -1 /data")

	var files []string

	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(line, "encryption.key.replaced-") {
			files = append(files, strings.TrimSpace(line))
		}
	}

	return files
}

func TestIntegrationHAEncryptionJoin(t *testing.T) {
	suites.Require(t, suites.HAEncryption)

	beginHATest(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	dc, clients := bringUpEncryptionCluster(t, ctx)

	t.Cleanup(func() {
		if t.Failed() {
			captureClusterLogs(t, dc, encryptionComposeDir, []string{nodeService(joinerNode)}, false)
		}
	})

	_, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	secrets := newEncryptionSecrets(t, "001019756310001")
	createSecretSubscriber(t, ctx, leader, secrets.imsi, secrets.key, secrets.opc)

	clusterKey := mustReadNodeFile(t, ctx, nodeContainer(t, ctx, dc, encryptionComposeDir, 1), encryptionKeyPath)

	HALog(t, "=== the joiners received the cluster key ===")

	for _, n := range []int{2, 3} {
		c := nodeContainer(t, ctx, dc, encryptionComposeDir, n)
		if !bytes.Equal(mustReadNodeFile(t, ctx, c, encryptionKeyPath), clusterKey) {
			t.Fatalf("node %d did not receive the cluster key", n)
		}
	}

	waitForAudit(t, ctx, clients, "send_encryption_key", 2, time.Minute)
	assertAuditCount(t, ctx, clients, "send_encryption_key", 2)

	HALog(t, "=== a joiner with another key is refused ===")

	foreign := newFileKey(t)
	container := stageEncryptionJoiner(t, ctx, dc, foreign, "")
	joinNode4(t, ctx, leader)
	joinErr := waitForJoinError(t, ctx, joinerNode, "is not the cluster's")
	HALogf(t, "node 4 refused: %s", joinErr)
	assertNotMember(t, ctx, leader, joinerNode)

	if !bytes.Equal(mustReadNodeFile(t, ctx, container, encryptionKeyPath), foreign) {
		t.Fatal("the refused joiner's key file changed")
	}

	if files := replacedKeyFiles(t, ctx, container); len(files) > 0 {
		t.Fatalf("the refused joiner moved its key aside: %v", files)
	}

	removeEncryptionJoiner(t, ctx, leader)

	HALog(t, "=== a joiner that holds the cluster key keeps it ===")

	container = stageEncryptionJoiner(t, ctx, dc, clusterKey, "")
	joinNode4(t, ctx, leader)
	node4 := waitForJoinedNode4(t, ctx, leader)
	assertCredentials(t, ctx, node4, secrets.imsi, secrets.key, secrets.opc, "on the joiner that kept its key")

	if !bytes.Equal(mustReadNodeFile(t, ctx, container, encryptionKeyPath), clusterKey) {
		t.Fatal("the joiner's key file changed")
	}

	if files := replacedKeyFiles(t, ctx, container); len(files) > 0 {
		t.Fatalf("the joiner moved its matching key aside: %v", files)
	}

	assertAuditCount(t, ctx, clients, "send_encryption_key", 2)

	removeEncryptionJoiner(t, ctx, leader)

	if err := waitForAllNodesReady(ctx, clients); err != nil {
		t.Fatalf("nodes not ready after the joins: %v", err)
	}

	for i, c := range clients {
		assertCredentials(t, ctx, c, secrets.imsi, secrets.key, secrets.opc, fmt.Sprintf("on node %d", i+1))
	}
}
