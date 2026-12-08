// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/integration/suites"
)

const (
	haRollingComposeDir = "compose/ha-rolling/"

	rollingBaselineImage = "ella-core:rolling-baseline"
	rollingTargetImage   = "ella-core:latest"
	preEncryptionImage   = "ella-core:pre-encryption"

	commandCutoverSchema = 31
)

func TestIntegrationHARollingUpgrade(t *testing.T) {
	suites.Require(t, suites.RollingUpgrade)

	beginHATest(t)

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()

	if err := ensureRollingImages(ctx, t); err != nil {
		t.Fatalf("rolling-upgrade images unavailable: %v", err)
	}

	dc, err := NewDockerClient()
	if err != nil {
		t.Fatalf("docker client: %v", err)
	}

	t.Cleanup(func() { _ = dc.Close() })

	t.Setenv("ELLA_CORE_1_IMAGE", rollingBaselineImage)
	t.Setenv("ELLA_CORE_2_IMAGE", rollingBaselineImage)
	t.Setenv("ELLA_CORE_3_IMAGE", rollingBaselineImage)

	t.Cleanup(func() {
		dc.ComposeDownWithFile(context.Background(), haRollingComposeDir, ComposeFile())
	})

	clients, err := bringUpHAClusterMode(t, ctx, dc, haRollingComposeDir, haNodeServices, nil, true)
	if err != nil {
		t.Fatalf("bring up cluster on baseline image: %v", err)
	}

	t.Cleanup(func() {
		dumpClusterDiagnostics(t, context.Background(), dc, haRollingComposeDir, haNodeServices, clients)
	})

	if err := waitForAllNodesReady(ctx, clients); err != nil {
		t.Fatalf("not all baseline nodes became ready: %v", err)
	}

	baselineStatus := mustReadStatus(ctx, t, clients[0])
	baselineSchema := baselineStatus.SchemaVersion
	baselineRevision := baselineStatus.Revision

	if baselineRevision == "" {
		t.Fatal("baseline image reports an empty revision; the roll cannot be distinguished from a no-op")
	}

	var (
		targetSchema   int
		targetRevision string
	)

	HALogf(t, "baseline version = %s, revision = %s, schema = %d",
		baselineStatus.Version, baselineRevision, baselineSchema)

	for i, c := range clients {
		assertSchemaState(t, ctx, c, fmt.Sprintf("node %d (initial)", i+1), schemaState{
			schemaVersion:    baselineSchema,
			applied:          baselineSchema,
			revision:         baselineRevision,
			pendingMigration: nil,
		})
	}

	seed := seedUpgradeData(t, ctx, clients[0])

	setUpUpgradeTraffic(t, ctx, dc, haRollingComposeDir, clients)
	runUpgradeTraffic(t, ctx, dc, len(clients), "on the baseline")

	writer := startSubscriberWriter(t, ctx, clients, "001019756150000")
	t.Cleanup(writer.stop)

	leaderIdx, _, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader: %v", err)
	}

	// Upgrade order: followers first, leader last. Within followers,
	// any order works.
	upgradeOrder := make([]int, 0, len(clients))

	for i := range clients {
		if i != leaderIdx {
			upgradeOrder = append(upgradeOrder, i)
		}
	}

	upgradeOrder = append(upgradeOrder, leaderIdx)

	for step, nodeIdx := range upgradeOrder {
		nodeNum := nodeIdx + 1
		isLast := step == len(upgradeOrder)-1

		HALogf(t, "=== rolling step %d/%d: upgrade node %d (was %s) ===",
			step+1, len(upgradeOrder), nodeNum,
			roleAt(ctx, clients[nodeIdx]))

		swapNodeImage(t, ctx, dc, nodeNum, rollingTargetImage)

		if err := waitForNodeReady(ctx, clients[nodeIdx]); err != nil {
			t.Fatalf("node %d did not become ready after swap: %v", nodeNum, err)
		}

		if step == 0 {
			targetStatus := mustReadStatus(ctx, t, clients[nodeIdx])
			targetSchema = targetStatus.SchemaVersion
			targetRevision = targetStatus.Revision

			if targetRevision == "" {
				t.Fatal("target image reports an empty revision; rebuild ella-core:latest so version.GitCommit is set")
			}

			if targetRevision == baselineRevision {
				t.Fatalf("target revision %s equals baseline revision %s — ella-core:latest is the same build as %s; rebuild ella-core:latest from the current tree",
					targetRevision, baselineRevision, rollingBaselineImage)
			}

			if targetSchema < baselineSchema {
				t.Fatalf("target schema %d < baseline schema %d — current build cannot downgrade",
					targetSchema, baselineSchema)
			}

			HALogf(t, "target version = %s, revision = %s, schema = %d (delta from baseline = %d)",
				targetStatus.Version, targetRevision, targetSchema, targetSchema-baselineSchema)
		}

		// SchemaVersion advances only after the API server is fully up.
		if err := waitForSchemaCondition(ctx, clients[nodeIdx], func(s *client.Status) error {
			if s.Revision != targetRevision {
				return fmt.Errorf("revision=%q, want %q", s.Revision, targetRevision)
			}

			if s.SchemaVersion != targetSchema {
				return fmt.Errorf("schemaVersion=%d, want %d", s.SchemaVersion, targetSchema)
			}

			return nil
		}, 30*time.Second); err != nil {
			t.Fatalf("node %d did not come up on the target build: %v", nodeNum, err)
		}

		runUpgradeTraffic(t, ctx, dc, len(clients), fmt.Sprintf("after upgrading node %d", nodeNum))

		if !isLast && targetSchema > baselineSchema {
			expectedLaggards := remainingBaselineNodes(upgradeOrder, step+1)

			expectedLaggardIDs := make([]client.NodeID, 0, len(expectedLaggards))

			for _, laggardNum := range expectedLaggards {
				id, err := nodeIDOf(ctx, clients[laggardNum-1])
				if err != nil {
					t.Fatalf("resolve identity of node %d: %v", laggardNum, err)
				}

				expectedLaggardIDs = append(expectedLaggardIDs, id)
			}

			HALogf(t, "intermediate: expecting applied=%d, laggard ∈ %v (%v)",
				baselineSchema, expectedLaggards, expectedLaggardIDs)

			waitForPending := func(c *client.Client, label string) {
				if err := waitForSchemaCondition(ctx, c, func(s *client.Status) error {
					if !s.Cluster.Enabled {
						return errors.New("cluster status missing")
					}

					applied := s.Cluster.AppliedSchemaVersion
					pending := s.Cluster.PendingMigration

					if applied == baselineSchema {
						if pending == nil {
							return errors.New("pendingMigration nil while applied is baseline")
						}

						if pending.CurrentSchema != baselineSchema {
							return fmt.Errorf("pending.currentSchema=%d, want %d", pending.CurrentSchema, baselineSchema)
						}

						if pending.TargetSchema > targetSchema {
							return fmt.Errorf("pending.targetSchema=%d, want <= %d", pending.TargetSchema, targetSchema)
						}

						if !contains(expectedLaggardIDs, pending.LaggardNodeId) {
							return fmt.Errorf("pending.laggardNodeId=%s not in %v",
								pending.LaggardNodeId, expectedLaggardIDs)
						}

						return nil
					}

					if applied == targetSchema {
						return nil
					}

					return fmt.Errorf("appliedSchemaVersion=%d, want %d or %d", applied, baselineSchema, targetSchema)
				}, 15*time.Second); err != nil {
					t.Errorf("%s pendingMigration assertion failed: %v", label, err)
				}
			}

			waitForPending(clients[nodeIdx], fmt.Sprintf("node %d (just upgraded)", nodeNum))

			for _, otherIdx := range expectedLaggards {
				oc := clients[otherIdx-1]
				assertSchemaState(t, ctx, oc,
					fmt.Sprintf("node %d (still baseline, mid-roll)", otherIdx),
					schemaState{
						schemaVersion:    baselineSchema,
						applied:          baselineSchema,
						revision:         baselineRevision,
						pendingMigration: nil,
					})
			}
		}
	}

	HALog(t, "=== final: all nodes on target; waiting for migrations to apply ===")

	for i, c := range clients {
		if err := waitForSchemaCondition(ctx, c, func(s *client.Status) error {
			if !s.Cluster.Enabled {
				return errors.New("cluster status missing")
			}

			if s.Cluster.AppliedSchemaVersion != targetSchema {
				return fmt.Errorf("appliedSchemaVersion=%d, want %d",
					s.Cluster.AppliedSchemaVersion, targetSchema)
			}

			if s.Cluster.PendingMigration != nil {
				return fmt.Errorf("pendingMigration still non-nil: %+v", s.Cluster.PendingMigration)
			}

			if s.SchemaVersion != targetSchema {
				return fmt.Errorf("schemaVersion=%d, want %d", s.SchemaVersion, targetSchema)
			}

			if s.Revision != targetRevision {
				return fmt.Errorf("revision=%q, want %q", s.Revision, targetRevision)
			}

			return nil
		}, 60*time.Second); err != nil {
			t.Fatalf("node %d did not converge to target schema: %v", i+1, err)
		}
	}

	if err := waitForMembersUnlocked(ctx, clients[0], len(clients), 2*time.Minute); err != nil {
		t.Fatalf("encryption keys not unlocked on every node after the roll: %v", err)
	}

	if targetSchema < commandCutoverSchema {
		t.Fatalf("target schema %d is below the command cut-over schema %d", targetSchema, commandCutoverSchema)
	}

	if baselineSchema < commandCutoverSchema {
		HALogf(t, "the roll crossed the command cut-over: schema %d -> %d", baselineSchema, targetSchema)
	} else {
		HALogf(t, "baseline schema %d is already at or past the command cut-over schema %d", baselineSchema, commandCutoverSchema)
	}

	// Stop the writer and validate. Some transient failures during
	// the leader-swap window are expected; permanent failures aren't.
	writeReport, err := writer.stopAndReport()
	if err != nil {
		t.Fatalf("background writer reported a permanent failure: %v", err)
	}

	HALogf(t, "background writer: %d successes, %d transient failures, %d total attempts",
		writeReport.success, writeReport.transient, writeReport.attempts)

	if writeReport.success == 0 {
		t.Fatal("background writer made zero successful writes; cluster was permanently unwriteable")
	}

	_, postRollLeader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader after roll: %v", err)
	}

	postRollIdx, err := leaderAppliedIndex(ctx, postRollLeader)
	if err != nil {
		t.Fatalf("leader applied index after roll: %v", err)
	}

	if err := waitForFollowerConvergence(ctx, clients, postRollIdx); err != nil {
		t.Fatalf("nodes did not converge after roll: %v", err)
	}

	assertAckedWritesDurable(t, ctx, clients, writeReport)

	assertMembershipConsistent(t, ctx, clients)

	assertUpgradeSeedOnAllNodes(t, ctx, clients, seed, "after the roll")

	assertWritesThroughEveryNode(t, ctx, clients, "001019756182000", "after the roll")

	verifiedIndex := assertReplicatedStateVerified(t, ctx, dc, 0, len(clients), "after the roll")

	assertClusterHealthy(t, ctx, clients, "after the roll")

	runUpgradeTraffic(t, ctx, dc, len(clients), "after the roll")

	assertUpgradedClusterSurvivesRestartAndFailover(t, ctx, dc, haRollingComposeDir, clients, seed)

	runUpgradeTraffic(t, ctx, dc, len(clients), "after a full restart and a leader failover")

	assertWritesThroughEveryNode(t, ctx, clients, "001019756183000", "after a full restart and a leader failover")

	assertReplicatedStateVerified(t, ctx, dc, verifiedIndex, len(clients)/2+1, "after a full restart and a leader failover")

	assertClusterHealthy(t, ctx, clients, "after a full restart and a leader failover")
}

func assertWritesThroughEveryNode(t *testing.T, ctx context.Context, clients []*client.Client, imsiBase string, when string) {
	t.Helper()

	imsis := make([]string, 0, len(clients))

	for i, c := range clients {
		imsi, err := offsetIMSI15(imsiBase, i+1)
		if err != nil {
			t.Fatalf("compute IMSI: %v", err)
		}

		createSubscriberWithRetry(t, ctx, c, imsi, time.Minute)

		imsis = append(imsis, imsi)
	}

	for i, c := range clients {
		waitForSubscribersPresent(t, ctx, c, imsis, fmt.Sprintf("on node %d %s", i+1, when))
	}

	HALogf(t, "writes through every node succeeded %s: %v", when, imsis)
}

const subscriberReplicationTimeout = 30 * time.Second

func waitForSubscribersPresent(t *testing.T, ctx context.Context, c *client.Client, imsis []string, when string) {
	t.Helper()

	deadline := time.Now().Add(subscriberReplicationTimeout)

	for _, imsi := range imsis {
		for {
			sub, err := c.GetSubscriber(ctx, &client.GetSubscriberOptions{ID: imsi})
			if err == nil {
				if sub.Imsi != imsi {
					t.Fatalf("subscriber %s read back as %q %s", imsi, sub.Imsi, when)
				}

				break
			}

			if time.Now().After(deadline) {
				t.Fatalf("subscriber %s missing %s after %s: %v", imsi, when, subscriberReplicationTimeout, err)
			}

			select {
			case <-ctx.Done():
				t.Fatalf("subscriber %s missing %s: %v (%v)", imsi, when, ctx.Err(), err)
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
}

const stateVerificationTimeout = 3 * time.Minute

var stateDivergenceMessages = []string{
	"Replicated state diverged from the cluster",
	"Replicated state differs between voters",
	"Leadership transferred away from a node whose state diverged",
}

type stateHashLogLine struct {
	Msg   string `json:"msg"`
	Index uint64 `json:"index"`
	Hash  string `json:"hash"`
}

func assertReplicatedStateVerified(t *testing.T, ctx context.Context, dc *DockerClient, after uint64, minNodes int, when string) uint64 {
	t.Helper()

	deadline := time.Now().Add(stateVerificationTimeout)

	var lastErr error

	for {
		index, err := matchingStateHashIndex(ctx, dc, after, minNodes)
		if err == nil {
			HALogf(t, "replicated state verified %s: %d or more nodes hashed index %d identically", when, minNodes, index)
			return index
		}

		lastErr = err

		if errors.Is(err, errStateDiverged) || time.Now().After(deadline) {
			t.Fatalf("replicated state not verified %s: %v", when, lastErr)
		}

		select {
		case <-ctx.Done():
			t.Fatalf("replicated state not verified %s: %v (%v)", when, ctx.Err(), lastErr)
		case <-time.After(2 * time.Second):
		}
	}
}

var errStateDiverged = errors.New("state divergence reported")

func matchingStateHashIndex(ctx context.Context, dc *DockerClient, after uint64, minNodes int) (uint64, error) {
	hashes := make(map[uint64]map[string]string)

	for _, svc := range haNodeServices {
		logs, err := dc.ComposeLogs(ctx, haRollingComposeDir, svc)
		if err != nil {
			return 0, fmt.Errorf("logs of %s: %w", svc, err)
		}

		for line := range strings.SplitSeq(logs, "\n") {
			for _, m := range stateDivergenceMessages {
				if strings.Contains(line, m) {
					return 0, fmt.Errorf("%w by %s: %s", errStateDiverged, svc, line)
				}
			}

			if !strings.Contains(line, `"msg":"State hash computed"`) {
				continue
			}

			start := strings.Index(line, "{")
			if start < 0 {
				continue
			}

			var entry stateHashLogLine
			if err := json.Unmarshal([]byte(line[start:]), &entry); err != nil || entry.Index <= after || entry.Hash == "" {
				continue
			}

			if hashes[entry.Index] == nil {
				hashes[entry.Index] = make(map[string]string)
			}

			hashes[entry.Index][svc] = entry.Hash
		}
	}

	var best uint64

	for index, byNode := range hashes {
		distinct := make(map[string]bool)

		for _, h := range byNode {
			distinct[h] = true
		}

		if len(distinct) > 1 {
			return 0, fmt.Errorf("%w: nodes hashed index %d differently: %v", errStateDiverged, index, byNode)
		}

		if len(byNode) >= minNodes && index > best {
			best = index
		}
	}

	if best == 0 {
		return 0, fmt.Errorf("no state hash after index %d reported by %d nodes yet (hashes: %v)", after, minNodes, hashes)
	}

	return best, nil
}

func assertClusterHealthy(t *testing.T, ctx context.Context, clients []*client.Client, when string) {
	t.Helper()

	want := len(clients)

	for i, c := range clients {
		if err := waitForClusterHealth(ctx, c, want, 2*time.Minute); err != nil {
			t.Fatalf("cluster health on node %d %s: %v", i+1, when, err)
		}
	}

	_, leader, err := findLeader(ctx, clients)
	if err != nil {
		t.Fatalf("find leader %s: %v", when, err)
	}

	state, err := waitForAutopilotHealthy(ctx, leader, (want-1)/2, want)
	if err != nil {
		t.Fatalf("autopilot %s: %v", when, err)
	}

	for _, s := range state.Servers {
		if !s.Healthy {
			t.Fatalf("autopilot reports server %s unhealthy %s: %+v", s.NodeID, when, state)
		}
	}

	HALogf(t, "cluster healthy %s: %d voters, failure tolerance %d", when, len(state.Voters), state.FailureTolerance)
}

func waitForClusterHealth(ctx context.Context, c *client.Client, wantVoters int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)

	var lastErr error

	for time.Now().Before(deadline) {
		h, err := c.GetClusterHealth(ctx)

		switch {
		case err != nil:
			lastErr = err
		case h.State != client.ClusterHealthHealthy:
			lastErr = fmt.Errorf("state=%q, want %q: %+v", h.State, client.ClusterHealthHealthy, h)
		case h.TotalVoters != wantVoters:
			lastErr = fmt.Errorf("totalVoters=%d, want %d", h.TotalVoters, wantVoters)
		case h.HealthyVoters == nil || *h.HealthyVoters != wantVoters:
			lastErr = fmt.Errorf("healthyVoters=%v, want %d", h.HealthyVoters, wantVoters)
		default:
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}

	return fmt.Errorf("timeout after %s: %w", timeout, lastErr)
}

func waitForMembersUnlocked(ctx context.Context, c *client.Client, wantMembers int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)

	var lastErr error

	for time.Now().Before(deadline) {
		members, err := c.ListClusterMembers(ctx)

		switch {
		case err != nil:
			lastErr = err
		case len(members) != wantMembers:
			lastErr = fmt.Errorf("%d members, want %d", len(members), wantMembers)
		default:
			lastErr = nil

			for _, m := range members {
				if m.Locked || m.LocalTerm == 0 {
					lastErr = fmt.Errorf("node %s: locked=%t localTerm=%d", m.NodeID, m.Locked, m.LocalTerm)
					break
				}
			}

			if lastErr == nil {
				return nil
			}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}

	return fmt.Errorf("timeout after %s: %w", timeout, lastErr)
}

type schemaState struct {
	schemaVersion    int
	applied          int
	revision         string
	pendingMigration *client.PendingMigration // nil = expect absent
}

func assertSchemaState(t *testing.T, ctx context.Context, c *client.Client, label string, want schemaState) {
	t.Helper()

	s, err := c.GetStatus(ctx)
	if err != nil {
		t.Errorf("%s: GetStatus: %v", label, err)
		return
	}

	if s.SchemaVersion != want.schemaVersion {
		t.Errorf("%s: schemaVersion=%d, want %d", label, s.SchemaVersion, want.schemaVersion)
	}

	if want.revision != "" && s.Revision != want.revision {
		t.Errorf("%s: revision=%q, want %q", label, s.Revision, want.revision)
	}

	if !s.Cluster.Enabled {
		t.Errorf("%s: cluster status missing", label)
		return
	}

	if s.Cluster.AppliedSchemaVersion != want.applied {
		t.Errorf("%s: appliedSchemaVersion=%d, want %d",
			label, s.Cluster.AppliedSchemaVersion, want.applied)
	}

	switch {
	case want.pendingMigration == nil && s.Cluster.PendingMigration != nil:
		t.Errorf("%s: pendingMigration=%+v, want nil",
			label, s.Cluster.PendingMigration)
	case want.pendingMigration != nil && s.Cluster.PendingMigration == nil:
		t.Errorf("%s: pendingMigration=nil, want %+v",
			label, want.pendingMigration)
	}
}

func waitForSchemaCondition(ctx context.Context, c *client.Client, cond func(*client.Status) error, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)

	var lastErr error

	for time.Now().Before(deadline) {
		s, err := c.GetStatus(ctx)
		if err == nil {
			if condErr := cond(s); condErr == nil {
				return nil
			} else {
				lastErr = condErr
			}
		} else {
			lastErr = err
		}

		select {
		case <-time.After(500 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	return fmt.Errorf("timeout after %s: %w", timeout, lastErr)
}

func mustReadStatus(ctx context.Context, t *testing.T, c *client.Client) *client.Status {
	t.Helper()

	s, err := c.GetStatus(ctx)
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}

	return s
}

func roleAt(ctx context.Context, c *client.Client) string {
	s, err := c.GetStatus(ctx)
	if err != nil || !s.Cluster.Enabled {
		return "?"
	}

	return s.Cluster.Role
}

// remainingBaselineNodes returns 1-based node IDs not yet upgraded.
func remainingBaselineNodes(upgradeOrder []int, upgradedSoFar int) []int {
	out := make([]int, 0, len(upgradeOrder)-upgradedSoFar)

	for i := upgradedSoFar; i < len(upgradeOrder); i++ {
		out = append(out, upgradeOrder[i]+1)
	}

	return out
}

func contains[T comparable](xs []T, v T) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}

	return false
}

func swapNodeImage(t *testing.T, ctx context.Context, dc *DockerClient, nodeNum int, image string) {
	t.Helper()

	service := fmt.Sprintf("ella-core-%d", nodeNum)
	envKey := fmt.Sprintf("ELLA_CORE_%d_IMAGE", nodeNum)

	if err := dc.ComposeStopWithFile(ctx, haRollingComposeDir, ComposeFile(), service); err != nil {
		t.Fatalf("stop %s: %v", service, err)
	}

	// Capture the stopped container's logs before recreate destroys them.
	// Without this, a failure on the original container leaves no trace —
	// docker compose logs only shows the post-recreate container.
	capturePreSwapLogs(t, ctx, dc, service)

	if err := dc.ComposeRecreateService(ctx, haRollingComposeDir, ComposeFile(), service, map[string]string{
		envKey: image,
	}); err != nil {
		t.Fatalf("recreate %s with image %s: %v", service, image, err)
	}
}

func capturePreSwapLogs(t *testing.T, ctx context.Context, dc *DockerClient, service string) {
	t.Helper()

	dir := os.Getenv("INTEGRATION_LOG_DIR")
	if dir == "" {
		return
	}

	subdir := filepath.Join(dir, sanitizeTestName(t.Name()))
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		HALogf(t, "capturePreSwapLogs: mkdir %s: %v", subdir, err)
		return
	}

	logs, err := dc.ComposeLogs(ctx, haRollingComposeDir, service)
	if err != nil {
		HALogf(t, "capturePreSwapLogs: %s: %v", service, err)
		return
	}

	// Use a timestamped suffix so successive swaps of the same service
	// (or repeated test runs) don't clobber prior captures.
	path := filepath.Join(subdir, fmt.Sprintf("%s.pre-swap-%s.log", service, time.Now().UTC().Format("150405.000")))
	if err := os.WriteFile(path, []byte(logs), 0o644); err != nil {
		HALogf(t, "capturePreSwapLogs: write %s: %v", path, err)
	}
}

func ensureRollingImages(ctx context.Context, t *testing.T) error {
	t.Helper()

	return ensureImages(ctx, "integration/compose/ha-rolling/build-images.sh", rollingBaselineImage, rollingTargetImage)
}

func ensurePreEncryptionImages(ctx context.Context, t *testing.T) error {
	t.Helper()

	return ensureImages(ctx, "PRE_ENCRYPTION=1 integration/compose/ha-rolling/build-images.sh", preEncryptionImage, rollingTargetImage)
}

func ensureImages(ctx context.Context, setup string, images ...string) error {
	for _, img := range images {
		cmd := exec.CommandContext(ctx, "docker", "image", "inspect", img)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("image %q not found in local docker daemon. "+
				"Run %s after building ella-core:latest", img, setup)
		}
	}

	return nil
}

type subscriberWriter struct {
	cancel    context.CancelFunc
	done      chan struct{}
	success   atomic.Int64
	transient atomic.Int64
	attempts  atomic.Int64
	fatalErr  atomic.Pointer[error]

	lastSuccessNanos atomic.Int64
	maxGapNanos      atomic.Int64

	acked   []string
	unknown []string
}

type writerReport struct {
	success   int64
	transient int64
	attempts  int64

	maxGap time.Duration

	acked   []string
	unknown []string
}

const subscriberWriteTimeout = 30 * time.Second

// startSubscriberWriter creates subscribers round-robin at ~5/s.
// Transient errors (see isTransientWriteError) are counted; any other
// error fails stopAndReport. imsiBase must be a 15-digit IMSI not
// shared with other tests.
func startSubscriberWriter(t *testing.T, parent context.Context, clients []*client.Client, imsiBase string) *subscriberWriter {
	t.Helper()

	ctx, cancel := context.WithCancel(parent)

	w := &subscriberWriter{
		cancel: cancel,
		done:   make(chan struct{}),
	}

	go func() {
		defer close(w.done)

		ticker := time.NewTicker(200 * time.Millisecond) // ~5 writes/sec
		defer ticker.Stop()

		var counter int64

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}

			c := clients[counter%int64(len(clients))]
			counter++

			imsi, err := offsetIMSI15(imsiBase, int(counter))
			if err != nil {
				e := fmt.Errorf("compute IMSI: %w", err)
				w.fatalErr.Store(&e)

				return
			}

			w.attempts.Add(1)

			writeCtx, writeCancel := context.WithTimeout(context.Background(), subscriberWriteTimeout)
			err = c.CreateSubscriber(writeCtx, &client.CreateSubscriberOptions{
				Imsi:           imsi,
				Key:            "0eefb0893e6f1c2855a3a244c6db1277",
				OPc:            "98da19bbc55e2a5b53857d10557b1d26",
				SequenceNumber: "000000000022",
				ProfileName:    "default",
			})

			writeCancel()

			switch {
			case err == nil:
				w.success.Add(1)
				w.acked = append(w.acked, imsi)
				w.recordSuccess(time.Now())

			case isTransientWriteError(err) || isOutcomeUnknownWriteError(err):
				w.transient.Add(1)
				w.unknown = append(w.unknown, imsi)

			default:
				e := fmt.Errorf("subscriber %s: %w", imsi, err)
				w.fatalErr.Store(&e)

				return
			}

			if ctx.Err() != nil {
				return
			}
		}
	}()

	return w
}

func (w *subscriberWriter) stop() {
	w.cancel()
	<-w.done
}

// stopAndReport returns an error iff the writer terminated with a
// non-transient failure.
func (w *subscriberWriter) stopAndReport() (writerReport, error) {
	w.cancel()
	<-w.done

	report := writerReport{
		success:   w.success.Load(),
		transient: w.transient.Load(),
		attempts:  w.attempts.Load(),
		maxGap:    time.Duration(w.maxGapNanos.Load()),
		acked:     w.acked,
		unknown:   w.unknown,
	}

	if e := w.fatalErr.Load(); e != nil {
		return report, *e
	}

	return report, nil
}

func (w *subscriberWriter) recordSuccess(now time.Time) {
	prev := w.lastSuccessNanos.Swap(now.UnixNano())
	if prev == 0 {
		return
	}

	if gap := now.UnixNano() - prev; gap > w.maxGapNanos.Load() {
		w.maxGapNanos.Store(gap)
	}
}

func isOutcomeUnknownWriteError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "write outcome unknown")
}

// isTransientWriteError matches errors expected during leadership
// transitions; conservative — only known patterns are tolerated.
func isTransientWriteError(err error) bool {
	if err == nil {
		return false
	}

	msg := err.Error()
	for _, fragment := range []string{
		"503",
		"Service Unavailable",
		"leader unreachable",
		"no leader available",
		"leadership lost",
		"leadership changed",
		"context deadline exceeded",
		"connection refused",
		"connection reset",
		"EOF",
	} {
		if strings.Contains(msg, fragment) {
			return true
		}
	}

	return false
}
