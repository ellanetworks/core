// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/integration/suites"
)

type encryptionSecrets struct {
	imsi        string
	key         string
	opc         string
	bgpPassword string
}

func newEncryptionSecrets(t *testing.T, imsi string) encryptionSecrets {
	t.Helper()

	return encryptionSecrets{imsi: imsi, key: randomHex(16), opc: randomHex(16), bgpPassword: "ella-bgp-" + randomHex(12)}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)

	return hex.EncodeToString(b)
}

func (s encryptionSecrets) needles() []secretNeedle {
	return []secretNeedle{hexNeedle("Ki", s.key), hexNeedle("OPc", s.opc), textNeedle("BGP password", s.bgpPassword)}
}

func bgpPeerAddress(node int) string {
	return fmt.Sprintf("192.0.2.%d", 10+node)
}

func bringUpEncryptionCluster(t *testing.T, ctx context.Context) (*DockerClient, []*client.Client) {
	t.Helper()

	dc, err := NewDockerClient()
	if err != nil {
		t.Fatalf("docker client: %v", err)
	}

	t.Cleanup(func() { _ = dc.Close() })

	clients, err := bringUpHAClusterAt(t, ctx, dc, encryptionComposeDir, haNodeServices, []string{ClusterAddressWithPort(4, 7000)})
	if err != nil {
		t.Fatalf("bring up the cluster: %v", err)
	}

	t.Cleanup(func() {
		diagCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		dumpClusterDiagnostics(t, diagCtx, dc, encryptionComposeDir, haNodeServices, clients)
	})

	if err := waitForAllNodesReady(ctx, clients); err != nil {
		t.Fatalf("nodes not ready: %v", err)
	}

	return dc, clients
}

func seedEncryptionSecrets(t *testing.T, ctx context.Context, clients []*client.Client, s encryptionSecrets) {
	t.Helper()

	_, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	createSecretSubscriber(t, ctx, leader, s.imsi, s.key, s.opc)

	for i, c := range clients {
		createBGPPeerWithPassword(t, ctx, c, bgpPeerAddress(i+1), 65001, s.bgpPassword)
	}

	idx, err := leaderAppliedIndex(ctx, leader)
	if err != nil {
		t.Fatalf("leader applied index: %v", err)
	}

	if err := waitForFollowerConvergence(ctx, clients, idx); err != nil {
		t.Fatalf("followers did not converge: %v", err)
	}
}

func TestIntegrationHAEncryptionLockAndUnlock(t *testing.T) {
	suites.Require(t, suites.HAEncryption)

	beginHATest(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	dc, clients := bringUpEncryptionCluster(t, ctx)
	nodes := []int{1, 2, 3}

	containers := make([]string, len(clients))
	for i := range clients {
		containers[i] = nodeContainer(t, ctx, dc, encryptionComposeDir, i+1)
	}

	HALog(t, "=== a new cluster is encrypted from its first commit ===")

	clusterKey := mustReadNodeFile(t, ctx, containers[0], encryptionKeyPath)
	fingerprint := fileKeyFingerprint(t, clusterKey)

	for i, c := range containers {
		if got := mustReadNodeFile(t, ctx, c, encryptionKeyPath); !bytes.Equal(got, clusterKey) {
			t.Fatalf("node %d holds another key file than node 1", i+1)
		}

		waitForEncryptionCheck(t, ctx, i+1, true, time.Minute)
	}

	waitForAudit(t, ctx, clients, "send_encryption_key", 2, time.Minute)
	assertAuditCount(t, ctx, clients, "initialize_encryption", 1)
	assertAuditCount(t, ctx, clients, "send_encryption_key", 2)

	secrets := newEncryptionSecrets(t, "001019756300001")
	seedEncryptionSecrets(t, ctx, clients, secrets)

	for i, c := range clients {
		assertCredentials(t, ctx, c, secrets.imsi, secrets.key, secrets.opc, fmt.Sprintf("on node %d", i+1))
	}

	for i, c := range containers {
		if hits := nodeSecretHits(t, ctx, c, secrets.needles()); len(hits) > 0 {
			t.Fatalf("node %d stores secrets in plaintext: %+v", i+1, hits)
		}
	}

	HALogf(t, "every node holds the cluster key %s, and no secret is stored in plaintext", fingerprint)

	leaderIdx, _, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	leaderNode := leaderIdx + 1
	locked := 1 + (leaderIdx+1)%3
	other := 6 - leaderNode - locked
	lockedClient := clients[locked-1]

	HALogf(t, "=== a wrong key locks node %d ===", locked)

	stopNode(t, ctx, dc, encryptionComposeDir, locked)
	writeNodeFile(t, ctx, dc, containers[locked-1], encryptionKeyPath, newFileKey(t))
	startNode(t, ctx, dc, encryptionComposeDir, locked)

	if err := waitForNodeReady(ctx, lockedClient); err != nil {
		t.Fatalf("locked node %d did not finish starting: %v", locked, err)
	}

	r := waitForEncryptionCheck(t, ctx, locked, false, 2*time.Minute)
	if r.Ready {
		t.Fatalf("locked node %d reports ready: %+v", locked, r)
	}

	waitForLockReason(t, ctx, locked, "matches none of the cluster's keys", time.Minute)
	waitForMember(t, ctx, clients[leaderIdx], locked, "locked", func(m client.ClusterMember) bool { return m.Locked }, time.Minute)
	waitForNodeMetric(t, ctx, locked, "app_encryption_node_locked", func(v float64) bool { return v == 1 }, "1", time.Minute)

	login, err := rawRequest(ctx, http.MethodPost, APIAddressForCluster(locked)+"/api/v1/auth/login", "",
		[]byte(`{"email":"`+adminEmail+`","password":"`+adminPassword+`"}`))
	if err != nil {
		t.Fatalf("log in to the locked node: %v", err)
	}

	if login.status != http.StatusServiceUnavailable {
		t.Fatalf("login on the locked node returned %d, want 503: %s", login.status, login.body)
	}

	creds, err := rawRequest(ctx, http.MethodGet, APIAddressForCluster(locked)+"/api/v1/subscribers/"+secrets.imsi+"/credentials",
		lockedClient.GetToken(), nil)
	if err != nil {
		t.Fatalf("read credentials on the locked node: %v", err)
	}

	if creds.status != http.StatusServiceUnavailable || creds.retryAfter != "5" {
		t.Fatalf("credentials on the locked node returned %d with Retry-After %q, want 503 with 5: %s", creds.status, creds.retryAfter, creds.body)
	}

	created, err := rawRequest(ctx, http.MethodPost, APIAddressForCluster(locked)+"/api/v1/subscribers", lockedClient.GetToken(),
		[]byte(`{"imsi":"001019756300002","key":"`+randomHex(16)+`","opc":"`+randomHex(16)+`","sequenceNumber":"000000000022","profile_name":"default"}`))
	if err != nil {
		t.Fatalf("create a subscriber on the locked node: %v", err)
	}

	if created.status != http.StatusServiceUnavailable || created.retryAfter != "5" {
		t.Fatalf("a write of secrets on the locked node returned %d with Retry-After %q, want 503 with 5: %s", created.status, created.retryAfter, created.body)
	}

	createSecretSubscriber(t, ctx, clients[leaderIdx], "001019756300003", randomHex(16), randomHex(16))
	waitForSubscribersPresent(t, ctx, lockedClient, []string{"001019756300003"}, "on the locked node")

	HALogf(t, "=== locked node %d hands back the leadership ===", locked)

	drainNode(t, ctx, clients[leaderIdx], other)
	drainNode(t, ctx, clients[leaderIdx], leaderNode)

	waitForLeaderAmong(t, ctx, clients, []int{locked}, time.Minute)
	waitForEncryptionCheck(t, ctx, locked, false, time.Minute)

	resumeNode(t, ctx, clients[other-1], other)

	if got := waitForLeaderAmong(t, ctx, clients, []int{other}, time.Minute); got != other {
		t.Fatalf("leadership went to node %d, want %d", got, other)
	}

	resumeNode(t, ctx, clients[other-1], leaderNode)

	HALogf(t, "=== node %d unlocks on its own once its key is back ===", locked)

	writeNodeFile(t, ctx, dc, containers[locked-1], encryptionKeyPath, clusterKey)
	waitForEncryptionCheck(t, ctx, locked, true, 2*time.Minute)
	waitForMember(t, ctx, clients[other-1], locked, "unlocked", func(m client.ClusterMember) bool { return !m.Locked }, time.Minute)
	assertCredentials(t, ctx, lockedClient, secrets.imsi, secrets.key, secrets.opc, "after unlocking")

	HALogf(t, "=== rolled-back keys lock node %d ===", locked)

	stopNode(t, ctx, dc, encryptionComposeDir, locked)
	mustNodeShell(t, ctx, containers[locked-1], "rm -rf /data/rollback && mkdir /data/rollback && "+
		"cp -a /data/ella.db /data/rollback/ && for f in /data/ella.db-wal /data/ella.db-shm; do "+
		"if [ -e $f ]; then cp -a $f /data/rollback/; fi; done")
	startNode(t, ctx, dc, encryptionComposeDir, locked)
	waitForEncryptionCheck(t, ctx, locked, true, 2*time.Minute)

	rotateEncryptionKeys(t, ctx, clients, nodes)
	waitForMembersLocalTerm(t, ctx, clients[other-1], nodes, 2)

	for _, n := range nodes {
		stopNode(t, ctx, dc, encryptionComposeDir, n)
	}

	mustNodeShell(t, ctx, containers[locked-1], "rm -f /data/ella.db /data/ella.db-wal /data/ella.db-shm && "+
		"cp -a /data/rollback/. /data/ && rm -rf /data/rollback")

	startNode(t, ctx, dc, encryptionComposeDir, locked)
	waitForLockReason(t, ctx, locked, "the encryption keys were rolled back", 2*time.Minute)

	for _, n := range nodes {
		if n != locked {
			startNode(t, ctx, dc, encryptionComposeDir, n)
		}
	}

	if err := waitForClusterReady(ctx, clients); err != nil {
		t.Fatalf("cluster not ready after the rollback: %v", err)
	}

	waitForEncryptionCheck(t, ctx, locked, true, 3*time.Minute)

	if err := waitForAllNodesReady(ctx, clients); err != nil {
		t.Fatalf("nodes not ready after the rollback: %v", err)
	}

	for i, c := range clients {
		assertCredentials(t, ctx, c, secrets.imsi, secrets.key, secrets.opc, fmt.Sprintf("on node %d after the rollback", i+1))
	}
}
