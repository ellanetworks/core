// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/integration/suites"
	"github.com/ellanetworks/core/internal/tester/scenarios"
)

const (
	migrationBulkSubscribers = 5000
	migrationAuthTester      = "ella-core-tester-1"
	disruptionGrace          = 30 * time.Second
	s1enbScenarioIMSI        = "001017271246600"
)

var migrationAuthScenarios = []string{
	"gnb/authentication/synch_failure",
	"gnb/registration_success",
	"s1enb/registration_success",
}

type authRun struct {
	scenario string
	node     int
	start    time.Time
	end      time.Time
	err      error
}

type disruption struct {
	start time.Time
	end   time.Time
}

type authLoop struct {
	dc        *DockerClient
	clients   []*client.Client
	container string

	mu          sync.Mutex
	live        []int
	disruptions []disruption
	runs        []authRun

	cancel context.CancelFunc
	done   chan struct{}
}

func startAuthLoop(t *testing.T, ctx context.Context, dc *DockerClient, clients []*client.Client, live []int) *authLoop {
	t.Helper()

	container, err := dc.ResolveComposeContainer(ctx, composeProject(haRollingComposeDir), migrationAuthTester)
	if err != nil {
		t.Fatalf("resolve %s: %v", migrationAuthTester, err)
	}

	loopCtx, cancel := context.WithCancel(ctx)

	a := &authLoop{dc: dc, clients: clients, container: container, live: append([]int(nil), live...), cancel: cancel, done: make(chan struct{})}

	go a.run(loopCtx)

	t.Cleanup(a.stop)

	return a
}

func (a *authLoop) run(ctx context.Context) {
	defer close(a.done)

	for i := 0; ctx.Err() == nil; i++ {
		node, ok := a.pick(i)
		if !ok {
			time.Sleep(time.Second)
			continue
		}

		for _, scenario := range migrationAuthScenarios {
			if ctx.Err() != nil {
				return
			}

			start := time.Now()

			var err error
			if scenario == "gnb/authentication/synch_failure" {
				err = a.resetDefaultSubscriber(ctx, node)
			}

			if err == nil {
				err = a.runScenario(ctx, scenario, node)
			}

			if ctx.Err() != nil {
				return
			}

			a.mu.Lock()
			a.runs = append(a.runs, authRun{scenario: scenario, node: node, start: start, end: time.Now(), err: err})
			a.mu.Unlock()
		}
	}
}

func (a *authLoop) pick(i int) (int, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if len(a.live) == 0 {
		return 0, false
	}

	return a.live[i%len(a.live)], true
}

func (a *authLoop) resetDefaultSubscriber(ctx context.Context, node int) error {
	c := a.clients[node-1]

	if err := c.DeleteSubscriber(ctx, &client.DeleteSubscriberOptions{ID: scenarios.DefaultIMSI}); err != nil && !strings.Contains(err.Error(), "404") {
		return fmt.Errorf("delete the default subscriber: %w", err)
	}

	return c.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
		Imsi: scenarios.DefaultIMSI, Key: scenarios.DefaultKey, OPc: scenarios.DefaultOPC,
		SequenceNumber: scenarios.DefaultSequenceNumber, ProfileName: scenarios.DefaultProfileName,
	})
}

func (a *authLoop) runScenario(ctx context.Context, scenario string, node int) error {
	argv := []string{
		"core-tester", "run", scenario,
		"--ella-core-n2-address", fmt.Sprintf("%s:38412", ClusterAddress(node)),
		"--gnb", "gnb1,n2=10.100.0.21,n3=10.3.0.21",
	}

	out, err := a.dc.Exec(ctx, a.container, argv, false, 2*time.Minute, nil)
	if err != nil {
		return fmt.Errorf("%w: %s", err, tailLines(out, 15))
	}

	return nil
}

func (a *authLoop) disrupt(node int, d time.Duration) func() {
	a.mu.Lock()
	defer a.mu.Unlock()

	live := a.live[:0]

	for _, n := range a.live {
		if n != node {
			live = append(live, n)
		}
	}

	a.live = live
	idx := len(a.disruptions)
	a.disruptions = append(a.disruptions, disruption{start: time.Now(), end: time.Now().Add(d)})

	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()

		a.disruptions[idx].end = time.Now().Add(disruptionGrace)
		a.live = append(a.live, node)
	}
}

func (a *authLoop) stop() {
	a.cancel()
	<-a.done
}

func (a *authLoop) report(t *testing.T) {
	t.Helper()

	a.stop()

	a.mu.Lock()
	defer a.mu.Unlock()

	ok := map[string]int{}
	tolerated := 0

	for _, r := range a.runs {
		if r.err == nil {
			ok[r.scenario]++
			continue
		}

		disrupted := false

		for _, d := range a.disruptions {
			if r.start.Before(d.end) && r.end.After(d.start) {
				disrupted = true
				break
			}
		}

		if !disrupted {
			t.Errorf("%s through node %d failed at %s, outside any node restart: %v", r.scenario, r.node, r.start.Format(time.RFC3339), r.err)
			continue
		}

		tolerated++
	}

	for _, s := range migrationAuthScenarios {
		if ok[s] == 0 {
			t.Errorf("%s never succeeded during the upgrade", s)
		}
	}

	HALogf(t, "authentications during the upgrade: %v succeeded, %d failed while a node restarted", ok, tolerated)
}

func (a *authLoop) lastFailures() map[string]string {
	a.mu.Lock()
	defer a.mu.Unlock()

	out := map[string]string{}

	for _, r := range a.runs {
		if r.err != nil {
			out[r.scenario] = r.err.Error()
		}
	}

	return out
}

func (a *authLoop) succeededSince(since time.Time) map[string]int {
	a.mu.Lock()
	defer a.mu.Unlock()

	ok := map[string]int{}

	for _, r := range a.runs {
		if r.err == nil && r.start.After(since) {
			ok[r.scenario]++
		}
	}

	return ok
}

func bringUpBaselineCluster(t *testing.T, ctx context.Context) (*DockerClient, []*client.Client) {
	t.Helper()

	if err := ensurePreEncryptionImages(ctx, t); err != nil {
		t.Fatalf("pre-encryption images unavailable: %v", err)
	}

	dc, err := NewDockerClient()
	if err != nil {
		t.Fatalf("docker client: %v", err)
	}

	t.Cleanup(func() { _ = dc.Close() })

	for n := 1; n <= 3; n++ {
		t.Setenv(fmt.Sprintf("ELLA_CORE_%d_IMAGE", n), preEncryptionImage)
	}

	t.Cleanup(func() {
		dc.ComposeDownWithFile(context.Background(), haRollingComposeDir, ComposeFile())
	})

	clients, err := bringUpHAClusterMode(t, ctx, dc, haRollingComposeDir, haNodeServices, nil, true)
	if err != nil {
		t.Fatalf("bring up the cluster on the baseline image: %v", err)
	}

	t.Cleanup(func() {
		diagCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		dumpClusterDiagnostics(t, diagCtx, dc, haRollingComposeDir, haNodeServices, clients)
	})

	if err := waitForAllNodesReady(ctx, clients); err != nil {
		t.Fatalf("baseline nodes not ready: %v", err)
	}

	s := mustReadStatus(ctx, t, clients[0])
	HALogf(t, "baseline %s, schema %d", s.Version, s.SchemaVersion)

	return dc, clients
}

func seedMigrationSecrets(t *testing.T, ctx context.Context, clients []*client.Client, s encryptionSecrets, bulk int) {
	t.Helper()

	seedEncryptionSecrets(t, ctx, clients, s)

	if bulk == 0 {
		return
	}

	_, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	const workers = 8

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)

	for w := range workers {
		wg.Go(func() {
			for i := w; i < bulk; i += workers {
				imsi, err := offsetIMSI15("001019756400000", i)
				if err == nil {
					err = leader.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
						Imsi: imsi, Key: randomHex(16), OPc: randomHex(16), SequenceNumber: "000000000022", ProfileName: "default",
					})
				}

				if err != nil {
					mu.Lock()

					errs = append(errs, err)

					mu.Unlock()

					return
				}
			}
		})
	}

	wg.Wait()

	if len(errs) > 0 {
		t.Fatalf("create bulk subscribers: %v", errs[0])
	}
}

func assertPlaintextPresent(t *testing.T, ctx context.Context, containers []string, s encryptionSecrets, dbNeedles []string, when string) {
	t.Helper()

	for i, c := range containers {
		hits := nodeSecretHits(t, ctx, c, s.needles())

		db, raftLog := map[string]bool{}, map[string]bool{}

		for _, h := range hits {
			if strings.HasPrefix(h.file, "raft/") {
				raftLog[h.needle] = true
			} else {
				db[h.needle] = true
			}
		}

		for _, n := range dbNeedles {
			if !db[n] {
				t.Fatalf("node %d: the %s is not in plaintext in ella.db %s, so its absence later proves nothing: %+v", i+1, n, when, hits)
			}
		}

		for _, n := range []string{"Ki", "OPc"} {
			if !raftLog[n] {
				t.Fatalf("node %d: the %s is not in plaintext in raft/ %s, so its absence later proves nothing: %+v", i+1, n, when, hits)
			}
		}

		HALogf(t, "node %d stores the secrets in plaintext %s: %+v", i+1, when, hits)
	}
}

func confirmEncryptionMigration(t *testing.T, ctx context.Context, clients []*client.Client, containers []string, secrets encryptionSecrets) {
	t.Helper()

	nodes := []int{1, 2, 3}

	leaderNode := waitForLeaderAmong(t, ctx, clients, nodes, time.Minute)

	for _, n := range nodes {
		waitForMember(t, ctx, clients[leaderNode-1], n, "unlocked with its own secrets encrypted", func(m client.ClusterMember) bool {
			return !m.Locked && m.LocalTerm >= 1
		}, 3*time.Minute)
		waitForEncryptionCheck(t, ctx, n, true, time.Minute)
	}

	waitForAudit(t, ctx, clients, "initialize_encryption", 1, time.Minute)
	assertAuditCount(t, ctx, clients, "initialize_encryption", 1)

	waitForPlaintextGone(t, ctx, containers, secrets.needles(), "after the migration", 5*time.Minute)
}

func rollingContainers(t *testing.T, ctx context.Context, dc *DockerClient) []string {
	t.Helper()

	out := make([]string, 3)
	for n := 1; n <= 3; n++ {
		out[n-1] = nodeContainer(t, ctx, dc, haRollingComposeDir, n)
	}

	return out
}

func rollingOrder(t *testing.T, ctx context.Context, clients []*client.Client) []int {
	t.Helper()

	leaderIdx, _, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	order := []int{}

	for n := 1; n <= 3; n++ {
		if n != leaderIdx+1 {
			order = append(order, n)
		}
	}

	return append(order, leaderIdx+1)
}

func migrationLeader(ctx context.Context, clients []*client.Client) int {
	for n, c := range clients {
		resp, err := c.ListAuditLogs(ctx, &client.ListAuditLogsParams{Page: 1, PerPage: 10, Action: "initialize_encryption"})
		if err != nil || len(resp.Items) == 0 {
			continue
		}

		s, err := c.GetStatus(ctx)
		if err == nil && s.Cluster.Role == "Leader" {
			return n + 1
		}
	}

	return 0
}

func dockerKill(ctx context.Context, container string) error {
	out, err := exec.CommandContext(ctx, "docker", "kill", container).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker kill %s: %w: %s", container, err, out)
	}

	return nil
}

func TestIntegrationHAEncryptionUpgradeFailover(t *testing.T) {
	suites.Require(t, suites.EncryptUpgrade)

	beginHATest(t)

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()

	dc, clients := bringUpBaselineCluster(t, ctx)
	containers := rollingContainers(t, ctx, dc)

	secrets := newEncryptionSecrets(t, "001019756390001")
	seedMigrationSecrets(t, ctx, clients, secrets, migrationBulkSubscribers)

	setUpUpgradeTraffic(t, ctx, dc, haRollingComposeDir, clients)

	if err := clients[0].CreateSubscriber(ctx, &client.CreateSubscriberOptions{
		Imsi: s1enbScenarioIMSI, Key: scenarios.DefaultKey, OPc: scenarios.DefaultOPC,
		SequenceNumber: scenarios.DefaultSequenceNumber, ProfileName: scenarios.DefaultProfileName,
	}); err != nil {
		t.Fatalf("create the 4G subscriber: %v", err)
	}

	assertPlaintextPresent(t, ctx, containers, secrets, []string{"Ki", "OPc", "BGP password"}, "on the baseline")

	auth := startAuthLoop(t, ctx, dc, clients, []int{1, 2, 3})

	order := rollingOrder(t, ctx, clients)

	for _, n := range order[:2] {
		HALogf(t, "=== upgrade node %d ===", n)

		resume := auth.disrupt(n, time.Hour)
		swapNodeImage(t, ctx, dc, n, rollingTargetImage)

		if err := waitForNodeReady(ctx, clients[n-1]); err != nil {
			t.Fatalf("node %d not ready on the target image: %v", n, err)
		}

		resume()
	}

	last := order[2]

	HALogf(t, "=== upgrade node %d: the migration starts ===", last)

	resumeLast := auth.disrupt(last, time.Hour)
	swapNodeImage(t, ctx, dc, last, rollingTargetImage)

	killed := 0
	deadline := time.Now().Add(5 * time.Minute)

	for killed == 0 {
		killed = migrationLeader(ctx, clients)

		if killed == 0 && time.Now().After(deadline) {
			t.Fatal("the migration never started")
		}

		time.Sleep(20 * time.Millisecond)
	}

	resumeKilled := resumeLast
	if killed != last {
		resumeKilled = auth.disrupt(killed, time.Hour)
	}

	if err := dockerKill(ctx, containers[killed-1]); err != nil {
		t.Fatal(err)
	}

	HALogf(t, "=== killed node %d, which led the migration ===", killed)

	if left := plaintextSubscriberKeys(t, ctx, containers[killed-1]); left == 0 {
		t.Fatalf("node %d had encrypted every subscriber before it was killed: raise migrationBulkSubscribers", killed)
	} else {
		HALogf(t, "node %d was killed with %d subscriber keys still in plaintext", killed, left)
	}

	if killed != last {
		if err := waitForNodeReady(ctx, clients[last-1]); err != nil {
			t.Fatalf("node %d not ready on the target image: %v", last, err)
		}

		resumeLast()
	}

	survivors := []int{}

	for _, n := range []int{1, 2, 3} {
		if n != killed {
			survivors = append(survivors, n)
		}
	}

	newLeader := waitForLeaderAmong(t, ctx, clients, survivors, 2*time.Minute)
	HALogf(t, "node %d took over the migration", newLeader)

	startNode(t, ctx, dc, haRollingComposeDir, killed)

	if err := waitForNodeReady(ctx, clients[killed-1]); err != nil {
		t.Fatalf("node %d not ready after the kill: %v", killed, err)
	}

	resumeKilled()

	confirmEncryptionMigration(t, ctx, clients, containers, secrets)

	since := time.Now()

	for {
		ok := auth.succeededSince(since)
		if len(ok) == len(migrationAuthScenarios) {
			break
		}

		if time.Since(since) > 5*time.Minute {
			t.Fatalf("authentications after the migration: %v; last failures: %v", ok, auth.lastFailures())
		}

		time.Sleep(2 * time.Second)
	}

	auth.report(t)

	if err := waitForAllNodesReady(ctx, clients); err != nil {
		t.Fatalf("nodes not ready: %v", err)
	}

	for i, c := range clients {
		when := fmt.Sprintf("on node %d after the migration", i+1)
		assertCredentials(t, ctx, c, secrets.imsi, secrets.key, secrets.opc, when)
		assertBGPPeerPasswordSet(t, ctx, c, bgpPeerAddress(i+1), when)

		if v, _, err := nodeMetric(i+1, "app_encryption_undecryptable_reads_total"); err != nil || v != 0 {
			t.Fatalf("node %d read %v undecryptable values (%v)", i+1, v, err)
		}
	}

	HALog(t, "=== forensic: no plaintext secret is left on any node, nor in a new backup ===")

	_, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	backup := backUp(t, ctx, leader, "after-migration.tar.gz")
	if hits := backupSecretHits(t, backup, secrets.needles()); len(hits) > 0 {
		t.Errorf("the backup taken after the migration holds plaintext secrets: %+v", hits)
	}

	runUpgradeTraffic(t, ctx, dc, len(clients), "after the encryption migration")
}

func TestIntegrationHAEncryptionUpgradeMemberDown(t *testing.T) {
	suites.Require(t, suites.EncryptUpgrade)

	beginHATest(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	dc, clients := bringUpBaselineCluster(t, ctx)
	containers := rollingContainers(t, ctx, dc)

	secrets := newEncryptionSecrets(t, "001019756380001")
	seedMigrationSecrets(t, ctx, clients, secrets, 0)

	order := rollingOrder(t, ctx, clients)
	down := order[0]

	up := order[1:]

	HALogf(t, "=== upgrade node %d, give it another key file, and drain it ===", down)

	swapNodeImage(t, ctx, dc, down, rollingTargetImage)

	if err := waitForNodeReady(ctx, clients[down-1]); err != nil {
		t.Fatalf("node %d not ready on the target image: %v", down, err)
	}

	writeNodeFile(t, ctx, dc, containers[down-1], encryptionKeyPath, newFileKey(t))
	drainNode(t, ctx, clients[up[0]-1], down)

	for _, n := range up {
		HALogf(t, "=== upgrade node %d ===", n)

		swapNodeImage(t, ctx, dc, n, rollingTargetImage)

		if err := waitForNodeReady(ctx, clients[n-1]); err != nil {
			t.Fatalf("node %d not ready on the target image: %v", n, err)
		}
	}

	waitForAudit(t, ctx, clients, "initialize_encryption", 1, 3*time.Minute)

	leaderNode := waitForLeaderAmong(t, ctx, clients, up, time.Minute)

	HALogf(t, "=== node %d is locked by its own key file, then goes down ===", down)

	waitForLockReason(t, ctx, down, "matches none of the cluster's keys", 2*time.Minute)

	upContainers := []string{containers[up[0]-1], containers[up[1]-1]}

	deadline := time.Now().Add(3 * time.Minute)

	for plaintextSubscriberKeys(t, ctx, upContainers[0]) > 0 || plaintextSubscriberKeys(t, ctx, upContainers[1]) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("the stored secrets were never encrypted")
		}

		time.Sleep(2 * time.Second)
	}

	for _, n := range up {
		waitForMember(t, ctx, clients[leaderNode-1], n, "at a local term", func(m client.ClusterMember) bool { return m.LocalTerm >= 1 }, 2*time.Minute)
	}

	waitForMember(t, ctx, clients[leaderNode-1], down, "locked without a local term", func(m client.ClusterMember) bool {
		return m.Locked && m.LocalTerm == 0
	}, time.Minute)

	stopNode(t, ctx, dc, haRollingComposeDir, down)

	time.Sleep(15 * time.Second)

	assertPlaintextPresent(t, ctx, upContainers, secrets, []string{"Ki", "OPc"}, "while the migration waits for the down node")

	for _, n := range up {
		assertCredentials(t, ctx, clients[n-1], secrets.imsi, secrets.key, secrets.opc, fmt.Sprintf("on node %d during the migration", n))
	}

	HALogf(t, "=== node %d returns, still locked by its own key file ===", down)

	startNode(t, ctx, dc, haRollingComposeDir, down)

	if err := waitForNodeReady(ctx, clients[down-1]); err != nil {
		t.Fatalf("node %d not ready after its restart: %v", down, err)
	}

	waitForLockReason(t, ctx, down, "matches none of the cluster's keys", 2*time.Minute)

	HALog(t, "=== following the upgrade guide, delete its key file: it fetches the cluster's ===")

	mustNodeShell(t, ctx, containers[down-1], "rm /data/encryption.key")

	waitForEncryptionCheck(t, ctx, down, true, 2*time.Minute)
	resumeNode(t, ctx, clients[leaderNode-1], down)

	clusterKey := mustReadNodeFile(t, ctx, containers[leaderNode-1], encryptionKeyPath)
	if got := mustReadNodeFile(t, ctx, containers[down-1], encryptionKeyPath); string(got) != string(clusterKey) {
		t.Fatalf("node %d holds another key than the leader", down)
	}

	confirmEncryptionMigration(t, ctx, clients, containers, secrets)

	for i, c := range clients {
		when := fmt.Sprintf("on node %d after the migration", i+1)
		assertCredentials(t, ctx, c, secrets.imsi, secrets.key, secrets.opc, when)
		assertBGPPeerPasswordSet(t, ctx, c, bgpPeerAddress(i+1), when)
	}

	_, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	backup := backUp(t, ctx, leader, "after-migration.tar.gz")
	if hits := backupSecretHits(t, backup, secrets.needles()); len(hits) > 0 {
		t.Errorf("the backup taken after the migration holds plaintext secrets: %+v", hits)
	}
}
