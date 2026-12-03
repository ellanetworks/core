// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/integration/suites"
)

const rotationBulkSubscribers = 450

func createBulkSubscribers(t *testing.T, ctx context.Context, c *client.Client, base string, n int) []string {
	t.Helper()

	imsis := make([]string, 0, n)

	for i := range n {
		imsi, err := offsetIMSI15(base, i)
		if err != nil {
			t.Fatalf("compute IMSI: %v", err)
		}

		createSecretSubscriber(t, ctx, c, imsi, "0eefb0893e6f1c2855a3a244c6db1277", "98da19bbc55e2a5b53857d10557b1d26")
		imsis = append(imsis, imsi)
	}

	return imsis
}

func assertCredentialsUnreadable(t *testing.T, ctx context.Context, c *client.Client, imsi, when string) {
	t.Helper()

	if _, err := c.GetSubscriberCredentials(ctx, &client.GetSubscriberCredentialsOptions{ID: imsi}); err == nil {
		t.Fatalf("the credentials of %s are readable %s, want them undecryptable", imsi, when)
	}

	if _, err := c.GetSubscriber(ctx, &client.GetSubscriberOptions{ID: imsi}); err != nil {
		t.Fatalf("subscriber %s with undecryptable credentials cannot be read %s: %v", imsi, when, err)
	}
}

func assertSubscriberListing(t *testing.T, ctx context.Context, c *client.Client, atLeast int, when string) {
	t.Helper()

	list, err := c.ListSubscribers(ctx, &client.ListSubscribersParams{Page: 1, PerPage: 100})
	if err != nil {
		t.Fatalf("list subscribers %s: %v", when, err)
	}

	if list.TotalCount < atLeast {
		t.Fatalf("listed %d subscribers %s, want at least %d", list.TotalCount, when, atLeast)
	}
}

func assertRemovedTerms(t *testing.T, ctx context.Context, clients []*client.Client, terms string) {
	t.Helper()

	for _, e := range auditEntries(ctx, clients, "remove_data_keys") {
		if strings.Contains(e.Details, "terms "+terms+" removed") {
			return
		}
	}

	t.Fatalf("no remove_data_keys audit entry removed the terms %s: %+v", terms, auditEntries(ctx, clients, "remove_data_keys"))
}

func TestIntegrationHAEncryptionRotation(t *testing.T) {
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

	secrets := newEncryptionSecrets(t, "001019756320001")
	seedEncryptionSecrets(t, ctx, clients, secrets)

	_, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	const (
		victim = "001019756320002"
		donor  = "001019756320003"
	)

	createSecretSubscriber(t, ctx, leader, victim, randomHex(16), randomHex(16))
	createSecretSubscriber(t, ctx, leader, donor, randomHex(16), randomHex(16))

	bulk := createBulkSubscribers(t, ctx, leader, "001019756321000", rotationBulkSubscribers)
	total := len(bulk) + 3

	const corruptPeer = "192.0.2.50"

	createBGPPeerWithPassword(t, ctx, clients[1], corruptPeer, 65002, "ella-bgp-"+randomHex(12))

	idx, err := leaderAppliedIndex(ctx, leader)
	if err != nil {
		t.Fatalf("leader applied index: %v", err)
	}

	if err := waitForFollowerConvergence(ctx, clients, idx); err != nil {
		t.Fatalf("followers did not converge: %v", err)
	}

	HALog(t, "=== make a subscriber's Ki and a BGP password of node 2 undecryptable ===")

	for _, n := range nodes {
		stopNode(t, ctx, dc, encryptionComposeDir, n)
	}

	for i, c := range containers {
		editNodeDatabase(t, ctx, c, func(conn *sql.DB) error {
			if _, err := conn.ExecContext(ctx, "UPDATE subscribers SET permanentKey = (SELECT permanentKey FROM subscribers WHERE imsi = ?) WHERE imsi = ?",
				donor, victim); err != nil {
				return err
			}

			if i != 1 {
				return nil
			}

			_, err := conn.ExecContext(ctx, "UPDATE bgp_peers SET password = (SELECT password FROM bgp_peers WHERE address = ?) WHERE address = ?",
				bgpPeerAddress(2), corruptPeer)

			return err
		})
	}

	for _, n := range nodes {
		startNode(t, ctx, dc, encryptionComposeDir, n)
	}

	if err := waitForClusterReady(ctx, clients); err != nil {
		t.Fatalf("cluster not ready: %v", err)
	}

	if err := waitForAllNodesReady(ctx, clients); err != nil {
		t.Fatalf("nodes not ready: %v", err)
	}

	for i, c := range clients {
		when := fmt.Sprintf("on node %d", i+1)
		assertSubscriberListing(t, ctx, c, total, when)
		assertCredentialsUnreadable(t, ctx, c, victim, when)
		assertCredentials(t, ctx, c, secrets.imsi, secrets.key, secrets.opc, when)
		assertBGPPeerPasswordSet(t, ctx, c, bgpPeerAddress(i+1), when)
	}

	assertBGPPeerPasswordSet(t, ctx, clients[1], corruptPeer, "on node 2")

	for _, n := range nodes {
		waitForNodeMetric(t, ctx, n, "app_encryption_undecryptable_reads_total", func(v float64) bool { return v > 0 }, "above 0", time.Minute)
	}

	HALog(t, "=== a rotation reaches every member and re-encrypts every value ===")

	rotateEncryptionKeys(t, ctx, clients, nodes)
	waitForAudit(t, ctx, clients, "rotate_encryption_keys", 1, time.Minute)

	leaderIdx, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	waitForMembersLocalTerm(t, ctx, leader, nodes, 2)
	waitForAudit(t, ctx, clients, "remove_data_keys", 1, 2*time.Minute)
	assertRemovedTerms(t, ctx, clients, "[1]")

	for i, c := range clients {
		when := fmt.Sprintf("on node %d after the rotation", i+1)
		assertCredentials(t, ctx, c, secrets.imsi, secrets.key, secrets.opc, when)
		assertCredentials(t, ctx, c, bulk[len(bulk)-1], "0eefb0893e6f1c2855a3a244c6db1277", "98da19bbc55e2a5b53857d10557b1d26", when)
		assertCredentialsUnreadable(t, ctx, c, victim, when)
		assertSubscriberListing(t, ctx, c, total, when)
		assertBGPPeerPasswordSet(t, ctx, c, bgpPeerAddress(i+1), when)
	}

	HALogf(t, "every member is at term 2, %d values re-encrypted, term 1 pruned", total*2)

	down := 1 + (leaderIdx+1)%3
	up := []int{}

	for _, n := range nodes {
		if n != down {
			up = append(up, n)
		}
	}

	HALogf(t, "=== node %d is down across a rotation and keeps its BGP passwords ===", down)

	stopNode(t, ctx, dc, encryptionComposeDir, down)

	upClients := []*client.Client{clients[up[0]-1], clients[up[1]-1]}

	rotateEncryptionKeys(t, ctx, clients, up)
	waitForAudit(t, ctx, upClients, "rotate_encryption_keys", 2, time.Minute)

	_, leader, err = findLeader(ctx, upClients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	waitForMembersLocalTerm(t, ctx, leader, up, 3)

	time.Sleep(20 * time.Second)

	if got := auditCount(ctx, upClients, "remove_data_keys"); got != 1 {
		t.Fatalf("remove_data_keys recorded %d times while node %d was down, want 1: term 2 was pruned before node %d reported", got, down, down)
	}

	waitForMember(t, ctx, leader, down, "still at term 2", func(m client.ClusterMember) bool { return m.LocalTerm == 2 }, time.Minute)

	startNode(t, ctx, dc, encryptionComposeDir, down)

	if err := waitForAllNodesReady(ctx, clients); err != nil {
		t.Fatalf("nodes not ready after node %d returned: %v", down, err)
	}

	waitForMembersLocalTerm(t, ctx, leader, nodes, 3)
	assertBGPPeerPasswordSet(t, ctx, clients[down-1], bgpPeerAddress(down), "after the node returned")

	if v, _, err := nodeMetric(down, "app_encryption_undecryptable_reads_total"); err != nil || v != 0 {
		t.Fatalf("node %d read %v undecryptable values after it returned (%v), want 0", down, v, err)
	}

	HALog(t, "=== a new leader prunes term 2 once every member reports past it ===")

	leaderNode := waitForLeaderAmong(t, ctx, clients, nodes, time.Minute)
	via := clients[otherNode(leaderNode)-1]

	drainNode(t, ctx, via, leaderNode)
	resumeNode(t, ctx, via, leaderNode)

	waitForAudit(t, ctx, clients, "remove_data_keys", 2, 3*time.Minute)
	assertRemovedTerms(t, ctx, clients, "[2]")

	for i, c := range clients {
		assertCredentials(t, ctx, c, secrets.imsi, secrets.key, secrets.opc, fmt.Sprintf("on node %d at term 3", i+1))
	}
}
