// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/integration/suites"
)

func otherNode(node int) int {
	return 1 + node%3
}

func restartNodeDrained(t *testing.T, ctx context.Context, dc *DockerClient, clients []*client.Client, node int, change func()) {
	t.Helper()

	via := clients[otherNode(node)-1]

	drainNode(t, ctx, via, node)
	change()
	restartNode(t, ctx, dc, encryptionComposeDir, node)

	if err := waitForNodeReady(ctx, clients[node-1]); err != nil {
		t.Fatalf("node %d did not come back: %v", node, err)
	}

	waitForMemberHealthy(t, ctx, via, node)
	resumeNode(t, ctx, via, node)
}

func assertRotationRefused(t *testing.T, ctx context.Context, clients []*client.Client, fragment string) {
	t.Helper()

	idx, _, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	err = loginClient(t, ctx, APIAddressForCluster(idx+1)).RotateEncryptionKeys(ctx)
	if err == nil || !strings.Contains(err.Error(), "409") || !strings.Contains(err.Error(), fragment) {
		t.Fatalf("rotation during a key change returned %v, want 409 with %q", err, fragment)
	}
}

func TestIntegrationHAEncryptionKeyChange(t *testing.T) {
	suites.Require(t, suites.HAEncryption)

	beginHATest(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	dc, clients := bringUpEncryptionCluster(t, ctx)
	nodes := []int{1, 2, 3}

	containers := make([]string, len(clients))
	for i := range clients {
		containers[i] = nodeContainer(t, ctx, dc, encryptionComposeDir, i+1)
	}

	secrets := newEncryptionSecrets(t, "001019756330001")
	seedEncryptionSecrets(t, ctx, clients, secrets)

	oldKey := mustReadNodeFile(t, ctx, containers[0], encryptionKeyPath)
	oldFingerprint := fileKeyFingerprint(t, oldKey)
	newKey := newFileKey(t)
	newFingerprint := fileKeyFingerprint(t, newKey)

	HALogf(t, "=== change the cluster key from %s to %s, one node at a time ===", oldFingerprint, newFingerprint)

	for _, c := range containers {
		writeNodeFile(t, ctx, dc, c, "/data/encryption-new.key", newKey)
	}

	for step, n := range nodes {
		HALogf(t, "switching node %d", n)

		restartNodeDrained(t, ctx, dc, clients, n, func() {
			mustNodeShell(t, ctx, containers[n-1], "mv /data/encryption.key /data/encryption-previous.key && "+
				"install -m 0600 /data/encryption-new.key /data/encryption.key")
			setNodeEncryptionConfig(t, n, previousKeyFileBlock("/data/encryption-previous.key"))
		})

		waitForEncryptionCheck(t, ctx, n, true, 2*time.Minute)

		if step == 0 {
			waitForAudit(t, ctx, clients, "add_cluster_key", 1, 2*time.Minute)

			assertRotationRefused(t, ctx, clients, "key change")
		}

		if step < len(nodes)-1 {
			time.Sleep(10 * time.Second)

			if got := auditCount(ctx, clients, "retire_cluster_key"); got != 0 {
				t.Fatalf("the old key was retired after %d of %d nodes switched", step+1, len(nodes))
			}
		}

		for i, c := range clients {
			assertCredentials(t, ctx, c, secrets.imsi, secrets.key, secrets.opc, fmt.Sprintf("on node %d after node %d switched", i+1, n))
		}
	}

	for _, c := range containers {
		mustNodeShell(t, ctx, c, "rm /data/encryption-new.key")
	}

	HALog(t, "=== verify: the leader retires the old key ===")

	waitForAudit(t, ctx, clients, "retire_cluster_key", 1, 3*time.Minute)

	for _, action := range []string{"add_cluster_key", "retire_cluster_key"} {
		assertAuditCount(t, ctx, clients, action, 1)
	}

	_, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	waitForMembersLocalTerm(t, ctx, leader, nodes, 2)

	HALog(t, "=== remove the previous key ===")

	for _, n := range nodes {
		restartNodeDrained(t, ctx, dc, clients, n, func() {
			setNodeEncryptionConfig(t, n, "")
		})

		waitForEncryptionCheck(t, ctx, n, true, 2*time.Minute)

		kept := mustReadNodeFile(t, ctx, containers[n-1], "/data/encryption-previous.key")
		if !bytes.Equal(kept, oldKey) {
			t.Fatalf("node %d: encryption-previous.key is not the old key", n)
		}

		mustNodeShell(t, ctx, containers[n-1], "rm /data/encryption-previous.key")
	}

	for i, c := range clients {
		assertCredentials(t, ctx, c, secrets.imsi, secrets.key, secrets.opc, fmt.Sprintf("on node %d after the key change", i+1))
		assertBGPPeerPasswordSet(t, ctx, c, bgpPeerAddress(i+1), "after the key change")

		if !bytes.Equal(mustReadNodeFile(t, ctx, containers[i], encryptionKeyPath), newKey) {
			t.Fatalf("node %d does not hold the new key", i+1)
		}
	}

	rotateEncryptionKeys(t, ctx, clients, nodes)
	waitForMembersLocalTerm(t, ctx, leader, nodes, 3)

	HALog(t, "=== the old key alone no longer unlocks a node ===")

	stopNode(t, ctx, dc, encryptionComposeDir, 3)
	writeNodeFile(t, ctx, dc, containers[2], encryptionKeyPath, oldKey)
	startNode(t, ctx, dc, encryptionComposeDir, 3)
	waitForLockReason(t, ctx, 3, "matches none of the cluster's keys", 2*time.Minute)

	writeNodeFile(t, ctx, dc, containers[2], encryptionKeyPath, newKey)
	waitForEncryptionCheck(t, ctx, 3, true, 2*time.Minute)
}
