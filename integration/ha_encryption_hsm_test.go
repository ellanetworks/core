// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/integration/suites"
)

func TestIntegrationHAEncryptionHSM(t *testing.T) {
	suites.Require(t, suites.HAEncryption)

	beginHATest(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	dc, clients := bringUpEncryptionCluster(t, ctx)
	nodes := []int{1, 2, 3}

	t.Cleanup(func() {
		if t.Failed() {
			captureClusterLogs(t, dc, encryptionComposeDir, []string{nodeService(joinerNode)}, false)
		}
	})

	containers := make([]string, len(clients))
	for i := range clients {
		containers[i] = nodeContainer(t, ctx, dc, encryptionComposeDir, i+1)
	}

	secrets := newEncryptionSecrets(t, "001019756340001")
	seedEncryptionSecrets(t, ctx, clients, secrets)

	HALog(t, "=== change the cluster key from the key file to the HSM, one node at a time ===")

	hsmBlock := "  key:\n" + hsmKeyYAML + previousKeyFileBlock(encryptionKeyPath)

	for step, n := range nodes {
		restartNodeDrained(t, ctx, dc, clients, n, func() {
			setNodeEncryptionConfig(t, n, hsmBlock)
		})

		waitForEncryptionCheck(t, ctx, n, true, 2*time.Minute)

		if step == 0 {
			waitForAudit(t, ctx, clients, "add_cluster_key", 1, 2*time.Minute)
		}

		for i, c := range clients {
			assertCredentials(t, ctx, c, secrets.imsi, secrets.key, secrets.opc, fmt.Sprintf("on node %d after node %d switched", i+1, n))
		}
	}

	waitForAudit(t, ctx, clients, "retire_cluster_key", 1, 3*time.Minute)

	HALog(t, "=== remove the previous key file ===")

	for _, n := range nodes {
		restartNodeDrained(t, ctx, dc, clients, n, func() {
			setNodeEncryptionConfig(t, n, "  key:\n"+hsmKeyYAML)
		})

		mustNodeShell(t, ctx, containers[n-1], "rm /data/encryption.key")

		waitForEncryptionCheck(t, ctx, n, true, 2*time.Minute)

		if nodeFileExists(ctx, containers[n-1], encryptionKeyPath) {
			t.Fatalf("node %d holds a key file again", n)
		}
	}

	_, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	for i, c := range clients {
		assertCredentials(t, ctx, c, secrets.imsi, secrets.key, secrets.opc, fmt.Sprintf("on node %d on the HSM", i+1))
		assertBGPPeerPasswordSet(t, ctx, c, bgpPeerAddress(i+1), "on the HSM")
	}

	rotateEncryptionKeys(t, ctx, clients, nodes)
	waitForMembersLocalTerm(t, ctx, leader, nodes, 3)

	HALog(t, "=== a joiner whose HSM holds another key is refused ===")

	sent := auditCount(ctx, clients, "send_encryption_key")

	t.Setenv("ELLA_CORE_4_SOFTHSM_CONF", hsmOtherConf)

	stageEncryptionJoiner(t, ctx, dc, nil, "  key:\n"+hsmKeyYAML)
	joinNode4(t, ctx, leader)
	joinErr := waitForJoinError(t, ctx, joinerNode, "is not the cluster's")
	HALogf(t, "node 4 refused: %s", joinErr)
	assertNotMember(t, ctx, leader, joinerNode)
	removeEncryptionJoiner(t, ctx, leader)

	HALog(t, "=== a joiner whose HSM holds the cluster key joins, and receives no key ===")

	t.Setenv("ELLA_CORE_4_SOFTHSM_CONF", hsmClusterConf)

	container := stageEncryptionJoiner(t, ctx, dc, nil, "  key:\n"+hsmKeyYAML)
	joinNode4(t, ctx, leader)
	node4 := waitForJoinedNode4(t, ctx, leader)
	assertCredentials(t, ctx, node4, secrets.imsi, secrets.key, secrets.opc, "on the HSM joiner")

	if nodeFileExists(ctx, container, encryptionKeyPath) {
		t.Fatal("the HSM joiner received a key file")
	}

	assertAuditCount(t, ctx, clients, "send_encryption_key", sent)

	waitForMember(t, ctx, leader, joinerNode, "unlocked", func(m client.ClusterMember) bool { return !m.Locked }, time.Minute)
	removeEncryptionJoiner(t, ctx, leader)
}
