// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package raft

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ellanetworks/core/internal/cluster/listener"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/osutil"
	"github.com/ellanetworks/core/internal/pki"
	"github.com/hashicorp/raft"
	autopilot "github.com/hashicorp/raft-autopilot"
	raftboltdb "github.com/hashicorp/raft-boltdb/v2"
	"go.etcd.io/bbolt"
	bbolterrors "go.etcd.io/bbolt/errors"
	"go.uber.org/zap"
)

var ErrBarrierTimeout = errors.New("raft barrier timed out")

var ErrNoTransferTarget = errors.New("no eligible leadership transfer target")

const boltOpenTimeout = 5 * time.Second

// AutopilotConfig overrides autopilot's timing. A zero field keeps the
// package default.
type AutopilotConfig struct {
	// LastContactThreshold bounds how long a server may go without leader
	// contact before autopilot reports it unhealthy.
	LastContactThreshold time.Duration

	// ServerStabilizationTime is how long a non-voter must stay healthy
	// before autopilot promotes it.
	ServerStabilizationTime time.Duration

	// ReconcileInterval and UpdateInterval pace autopilot's promotion and
	// health passes.
	ReconcileInterval time.Duration
	UpdateInterval    time.Duration
}

// ClusterConfig holds the cluster-related configuration parsed from YAML.
type ClusterConfig struct {
	Enabled          bool
	RaftID           string
	BindAddress      string
	AdvertiseAddress string
	APIAddress       string
	Peers            []string

	HasJoinToken bool

	Bootstrap bool

	JoinTimeout       time.Duration
	ProposeTimeout    time.Duration
	SnapshotInterval  time.Duration
	SnapshotThreshold uint64

	PerformanceMultiplier int

	HeartbeatTimeout   time.Duration
	ElectionTimeout    time.Duration
	LeaderLeaseTimeout time.Duration
	CommitTimeout      time.Duration

	Autopilot AutopilotConfig

	// TrailingLogs bounds the number of Raft log entries retained after a
	// snapshot. Lower values shrink BoltDB at the cost of forcing full
	// snapshots to followers that lag. Zero keeps the hashicorp/raft
	// default (10240).
	TrailingLogs uint64

	// SchemaVersion is the shared-DB migration version this binary expects.
	// Included in the join handshake so version-skewed nodes are rejected.
	SchemaVersion int

	// InitialSuffrage controls whether this node joins as "voter" or
	// "nonvoter". Set to "nonvoter" during rolling upgrade re-joins.
	InitialSuffrage string

	// BinaryVersion is sent in the join handshake and recorded on the
	// joiner's cluster_members row. Used for operator inventory only;
	// the migration gate reads SchemaVersion live via /cluster/status.
	BinaryVersion string
}

const (
	// defaultPerformanceMultiplier is the per-operator scaling factor
	// applied to the library's default timeouts when running in HA mode.
	defaultPerformanceMultiplier = 5

	standalonePerformanceMultiplier = 1

	// defaultProposeTimeout caps how long a write waits for Raft commit
	// before the API layer returns 503. 5 s is generous for single-server
	// (commit is microseconds) and a reasonable default for HA with healthy
	// replication; operators tune via ClusterConfig.ProposeTimeout.
	defaultProposeTimeout = 5 * time.Second

	leaderPollInterval = 25 * time.Millisecond

	leaderBarrierRetryInterval = 1 * time.Second

	leadershipTransferAttempts = 3
)

// closeTransport best-effort closes a raft.Transport. The interface itself
// has no Close method, but concrete transports (TCP, in-mem) implement
// io.Closer. Used on error paths in NewManager and Shutdown.
func closeTransport(t raft.Transport) {
	if c, ok := t.(io.Closer); ok {
		_ = c.Close()
	}
}

// Manager wraps a hashicorp/raft instance and its supporting infrastructure.
type Manager struct {
	raft            *raft.Raft
	fsm             *FSM
	transport       raft.Transport
	logStore        raft.LogStore
	snaps           raft.SnapshotStore
	config          ClusterConfig
	raftID          string
	dataDir         string
	autopilot       *autopilot.Autopilot
	followerTracker *followerTracker
	clusterListener *listener.Listener

	soleVoterTimeouts raft.ReloadableConfig
	clusterTimeouts   raft.ReloadableConfig

	leaderClient *leaderHTTPClient
	probeClient  *leaderHTTPClient

	removed     chan struct{}
	removedOnce sync.Once

	discoveryPending atomic.Bool

	existingState bool

	checkpointDone atomic.Bool

	admissionPending atomic.Bool

	leaderMu       sync.Mutex
	hooks          []LeaderHook
	term           *leaderTerm
	leaderLoopDone chan struct{}

	barrierMu     sync.Mutex
	barrieredTerm uint64
	leaderChanged chan struct{}

	shutdownCh   chan struct{}
	shutdownOnce sync.Once
}

// defaultStandaloneBindAddress is the bind address used when ClusterConfig
// leaves BindAddress empty. Port 0 asks the kernel for an ephemeral port, so
// standalone processes (and concurrent test processes) never compete for a
// fixed port. The actual bound address is surfaced via transport.LocalAddr()
// and used as the sole entry in the single-server bootstrap configuration.
const defaultStandaloneBindAddress = "127.0.0.1:0"

// NewManager creates and starts a Raft node over a real TCP transport. The
// applier is called by the FSM for every committed log entry.
//
// Tests that want an in-memory transport should use NewTestManager instead.
func NewManager(_ context.Context, cfg ClusterConfig, applier Applier, dataDir string, opts ...ManagerOption) (*Manager, error) {
	options := managerOptions{}
	for _, opt := range opts {
		opt(&options)
	}

	singleServer := !cfg.Enabled

	raftID, err := resolveRaftIDForMode(cfg, dataDir)
	if err != nil {
		return nil, err
	}

	raftDir := filepath.Join(dataDir, "raft")
	if err := os.MkdirAll(raftDir, 0o700); err != nil {
		return nil, fmt.Errorf("create raft directory: %w", err)
	}

	fsm := NewFSM(applier, dataDir)

	raftConfig := raft.DefaultConfig()
	raftConfig.LocalID = raft.ServerID(raftID)
	raftConfig.Logger = newZapRaftLogger()

	if cfg.SnapshotInterval > 0 {
		raftConfig.SnapshotInterval = cfg.SnapshotInterval
	}

	if cfg.SnapshotThreshold > 0 {
		raftConfig.SnapshotThreshold = cfg.SnapshotThreshold
	}

	if cfg.TrailingLogs > 0 {
		raftConfig.TrailingLogs = cfg.TrailingLogs
	}

	boltPath := filepath.Join(raftDir, "raft.db")

	var (
		boltStore     *raftboltdb.BoltStore
		snapshotStore raft.SnapshotStore
	)

	err = osutil.WithTightUmask(func() error {
		var bsErr error

		boltStore, bsErr = raftboltdb.New(raftboltdb.Options{
			Path:        boltPath,
			NoSync:      false,
			BoltOptions: &bbolt.Options{Timeout: boltOpenTimeout},
		})
		if bsErr != nil {
			if errors.Is(bsErr, bbolterrors.ErrTimeout) {
				return fmt.Errorf("create bolt store at %s: timed out after %s waiting for the file lock: %w", boltPath, boltOpenTimeout, bsErr)
			}

			return fmt.Errorf("create bolt store at %s: %w", boltPath, bsErr)
		}

		var ssErr error

		snapshotStore, ssErr = newDatabaseSnapshotStore(fsm, raftDir)
		if ssErr != nil {
			_ = boltStore.Close()
			return fmt.Errorf("create snapshot store: %w", ssErr)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	cleanSnapshotStaging(dataDir, raftDir)

	logCache, err := raft.NewLogCache(raftLogCacheSize, boltStore)
	if err != nil {
		_ = boltStore.Close()
		return nil, fmt.Errorf("create log cache: %w", err)
	}

	var transport raft.Transport

	if !singleServer && options.clusterListener != nil {
		transport, err = clusterTransportFactory(options.clusterListener, cfg)
	} else {
		transport, err = tcpTransportFactory(cfg)
	}

	if err != nil {
		_ = boltStore.Close()
		return nil, err
	}

	migrated, err := migrateLegacySnapshots(raftDir, raftConfig, fsm, logCache)
	if err != nil {
		closeTransport(transport)

		_ = boltStore.Close()

		return nil, err
	}

	// HasExistingState must run before NewRaft, which may write an initial
	// term. Bootstrap detection (below) keys off this pre-state.
	hasState, err := raft.HasExistingState(logCache, boltStore, snapshotStore)
	if err != nil {
		closeTransport(transport)

		_ = boltStore.Close()

		return nil, fmt.Errorf("check existing raft state: %w", err)
	}

	if err := assertFSMNotBehindRaftLog(fsm, logCache, raftDir); err != nil {
		closeTransport(transport)

		_ = boltStore.Close()

		return nil, err
	}

	if !migrated {
		if err := assertFSMNotAheadOfRaftStore(fsm, boltStore, raftDir); err != nil {
			closeTransport(transport)

			_ = boltStore.Close()

			return nil, err
		}
	}

	raftConfig.NoSnapshotRestoreOnStart = true

	if err := fsm.syncAppliedIndex(); err != nil {
		closeTransport(transport)

		_ = boltStore.Close()

		return nil, err
	}

	recovered, err := maybeRecoverCluster(raftDir, raftConfig, fsm, logCache, boltStore, snapshotStore, transport)
	if err != nil {
		closeTransport(transport)

		_ = boltStore.Close()

		return nil, err
	}

	// Timeouts depend on (hasState || recovered) — only apply once both are
	// known, but before NewRaft spins up the internal loop that consumes them.
	// RecoverCluster above only uses LocalID from raftConfig, so the order is
	// safe.
	baseHeartbeat, baseElection := applyTimeouts(raftConfig, cfg, singleServer)

	r, err := raft.NewRaft(raftConfig, fsm, logCache, boltStore, snapshotStore, transport)
	if err != nil {
		closeTransport(transport)

		_ = boltStore.Close()

		return nil, fmt.Errorf("create raft instance: %w", err)
	}

	if singleServer && !hasState && !recovered {
		bootCfg := raft.Configuration{
			Servers: []raft.Server{{
				ID:      raftConfig.LocalID,
				Address: transport.LocalAddr(),
			}},
		}

		if err := r.BootstrapCluster(bootCfg).Error(); err != nil {
			_ = r.Shutdown().Error()

			closeTransport(transport)

			_ = boltStore.Close()

			return nil, fmt.Errorf("bootstrap standalone raft: %w", err)
		}
	}

	m := &Manager{
		raft:           r,
		fsm:            fsm,
		transport:      transport,
		logStore:       boltStore,
		snaps:          snapshotStore,
		config:         cfg,
		raftID:         raftID,
		dataDir:        dataDir,
		leaderLoopDone: make(chan struct{}),
		leaderChanged:  make(chan struct{}),
		shutdownCh:     make(chan struct{}),
		removed:        make(chan struct{}),
		clusterTimeouts: raft.ReloadableConfig{
			TrailingLogs:      raftConfig.TrailingLogs,
			SnapshotInterval:  raftConfig.SnapshotInterval,
			SnapshotThreshold: raftConfig.SnapshotThreshold,
			HeartbeatTimeout:  raftConfig.HeartbeatTimeout,
			ElectionTimeout:   raftConfig.ElectionTimeout,
		},
		soleVoterTimeouts: raft.ReloadableConfig{
			TrailingLogs:      raftConfig.TrailingLogs,
			SnapshotInterval:  raftConfig.SnapshotInterval,
			SnapshotThreshold: raftConfig.SnapshotThreshold,
			HeartbeatTimeout:  atLeast(baseHeartbeat, raftConfig.LeaderLeaseTimeout),
			ElectionTimeout:   atLeast(baseElection, raftConfig.LeaderLeaseTimeout),
		},
	}

	m.discoveryPending.Store(!singleServer && !hasState && !recovered)

	m.existingState = hasState && !recovered

	m.admissionPending.Store(m.existingState)

	m.relaxSoleVoterTimeouts()

	m.attachClusterListener(options.clusterListener)

	if !singleServer {
		m.followerTracker = newFollowerTracker(r)
		m.autopilot = newAutopilot(r, m)
	}

	if singleServer {
		warnOnMultiServerStandaloneState(r, raftID, raftDir)
	} else {
		go m.watchRemoval()
	}

	go m.monitorLeadership()

	return m, nil
}

func describeServers(r *raft.Raft) string {
	future := r.GetConfiguration()
	if err := future.Error(); err != nil {
		return fmt.Sprintf("unreadable: %v", err)
	}

	servers := future.Configuration().Servers
	if len(servers) == 0 {
		return "none"
	}

	ids := make([]string, 0, len(servers))
	for _, s := range servers {
		ids = append(ids, string(s.ID))
	}

	return strings.Join(ids, ", ")
}

func warnOnMultiServerStandaloneState(r *raft.Raft, raftID string, raftDir string) {
	future := r.GetConfiguration()
	if err := future.Error(); err != nil {
		return
	}

	if len(future.Configuration().Servers) <= 1 {
		return
	}

	logger.RaftLog.Error("Standalone node cannot elect itself: on-disk raft state lists multiple servers",
		zap.String("node_id", raftID),
		zap.String("raft_dir", raftDir),
		zap.String("servers", describeServers(r)),
		zap.String("remedy", "write a peers.json recovery file into the raft directory to reset the server configuration"),
	)
}

// resolveRaftIDForMode picks the Raft server ID: the configured RaftID when
// set, otherwise the one persisted in dataDir.
func resolveRaftIDForMode(cfg ClusterConfig, dataDir string) (string, error) {
	if cfg.RaftID != "" {
		return pki.NormalizeNodeID(cfg.RaftID)
	}

	id, err := ResolveRaftID(dataDir)
	if err != nil {
		return "", fmt.Errorf("resolve raft ID: %w", err)
	}

	return id, nil
}

// applyTimeouts configures heartbeat / election / leader-lease / commit
// timeouts.
func applyTimeouts(rc *raft.Config, cfg ClusterConfig, singleServer bool) (time.Duration, time.Duration) {
	baseHeartbeat, baseElection := rc.HeartbeatTimeout, rc.ElectionTimeout

	multiplier := cfg.PerformanceMultiplier
	if multiplier <= 0 {
		multiplier = defaultPerformanceMultiplier
		if singleServer {
			multiplier = standalonePerformanceMultiplier
		}
	}

	rc.HeartbeatTimeout *= time.Duration(multiplier)
	rc.ElectionTimeout *= time.Duration(multiplier)
	rc.LeaderLeaseTimeout *= time.Duration(multiplier)

	if cfg.HeartbeatTimeout > 0 {
		rc.HeartbeatTimeout = cfg.HeartbeatTimeout
	}

	if cfg.ElectionTimeout > 0 {
		rc.ElectionTimeout = cfg.ElectionTimeout
	}

	if cfg.LeaderLeaseTimeout > 0 {
		rc.LeaderLeaseTimeout = cfg.LeaderLeaseTimeout
	}

	if cfg.CommitTimeout > 0 {
		rc.CommitTimeout = cfg.CommitTimeout
	}

	if cfg.HeartbeatTimeout > 0 {
		baseHeartbeat = cfg.HeartbeatTimeout
	}

	if cfg.ElectionTimeout > 0 {
		baseElection = cfg.ElectionTimeout
	}

	return baseHeartbeat, baseElection
}

// Propose serializes a command and applies it through Raft consensus.
// Only the leader can propose; followers receive ErrNotLeader.
// ProposeResult holds the FSM response and the raft log index.
type ProposeResult struct {
	Value any
	Index uint64
}

// Propose marshals and applies a command through Raft. Callers must be
// the leader; followers receive raft.ErrNotLeader. Follower-side
// forwarding is handled by the typed-op dispatch layer (internal/db)
// through Manager.ForwardOperation.
func (m *Manager) Propose(cmd *Command, timeout time.Duration) (*ProposeResult, error) {
	data, err := cmd.MarshalBinary()
	if err != nil {
		return nil, fmt.Errorf("marshal command: %w", err)
	}

	return m.ApplyBytes(data, timeout)
}

// ApplyBytes applies pre-marshalled Command bytes through Raft. Unlike
// Propose it does not branch on leadership: the caller must already be
// the leader, and receives raft.ErrNotLeader / raft.ErrLeadershipLost on
// the failure paths. Used by the /cluster/internal/propose handler to
// commit a command forwarded from a follower, and by Propose itself as
// the local fast path on the leader.
func (m *Manager) ApplyBytes(data []byte, timeout time.Duration) (*ProposeResult, error) {
	future := m.raft.Apply(data, timeout)
	if err := future.Error(); err != nil {
		return nil, err
	}

	resp := future.Response()

	// If the FSM returned an error, propagate it.
	if err, ok := resp.(error); ok {
		return nil, err
	}

	return &ProposeResult{Value: resp, Index: future.Index()}, nil
}

func (m *Manager) StartApply(data []byte, timeout time.Duration) func() (*ProposeResult, error) {
	future := m.raft.Apply(data, timeout)

	return func() (*ProposeResult, error) {
		if err := future.Error(); err != nil {
			return nil, err
		}

		resp := future.Response()
		if err, ok := resp.(error); ok {
			return nil, err
		}

		return &ProposeResult{Value: resp, Index: future.Index()}, nil
	}
}

// IsLeader returns true if this node is the current Raft leader.
func (m *Manager) IsLeader() bool {
	return m.raft.State() == raft.Leader
}

// AutopilotState returns the current autopilot state snapshot.
//
// Autopilot only runs on the leader, so this returns nil on followers and
// in single-server mode. On the leader, it may still return nil during
// the cold-start window immediately after leadership acquisition, before
// the first autopilot tick has completed.
func (m *Manager) AutopilotState() *autopilot.State {
	if m.autopilot == nil {
		return nil
	}

	return m.autopilot.GetState()
}

// LeaderAddress returns the Raft transport address of the current leader.
// Returns empty string if there is no leader.
func (m *Manager) LeaderAddress() string {
	addr, _ := m.raft.LeaderWithID()
	return string(addr)
}

// LeaderAddressAndID returns the leader's Raft transport address together
// with its Raft ServerID. Callers dialing the leader over mTLS use the ID
// to enforce the expected-peer check.
func (m *Manager) LeaderAddressAndID() (string, string) {
	addr, id := m.raft.LeaderWithID()
	if addr == "" {
		return "", ""
	}

	return string(addr), string(id)
}

func (m *Manager) RaftID() string {
	return m.raftID
}

// RaftAddress returns the transport-local Raft address this node is reachable
// at (post-bind, so includes any ephemeral port assigned by the kernel).
func (m *Manager) RaftAddress() string {
	return string(m.transport.LocalAddr())
}

// AdvertiseAddress returns the cluster address peers use to reach this node.
func (m *Manager) AdvertiseAddress() string {
	return m.config.AdvertiseAddress
}

// APIAddress returns the operator-facing API URL for this node.
func (m *Manager) APIAddress() string {
	return m.config.APIAddress
}

func (m *Manager) attachClusterListener(ln *listener.Listener) {
	m.clusterListener = ln

	if ln == nil {
		return
	}

	dial := func(ctx context.Context, addr string, peerID string) (net.Conn, error) {
		return ln.Dial(ctx, addr, peerID, listener.ALPNHTTP, dialTimeout)
	}

	m.leaderClient = newLeaderHTTPClient(dial)
	m.probeClient = newLeaderHTTPClient(dial)
}

// ProposeTimeout returns the configured maximum wait for a Raft commit, or
// defaultProposeTimeout when ClusterConfig left it unset.
func (m *Manager) ProposeTimeout() time.Duration {
	if m.config.ProposeTimeout > 0 {
		return m.config.ProposeTimeout
	}

	return defaultProposeTimeout
}

// AppliedIndex returns the last applied Raft log index.
func (m *Manager) AppliedIndex() uint64 {
	return m.fsm.AppliedIndex()
}

func (m *Manager) WaitApplied(ctx context.Context, index uint64) error {
	return m.fsm.WaitApplied(ctx, index)
}

// Barrier blocks until all preceding log entries are applied to the FSM,
// ensuring subsequent reads reflect every committed write.
func (m *Manager) Barrier(timeout time.Duration) error {
	return m.raft.Barrier(timeout).Error()
}

// Snapshot triggers a user-requested Raft snapshot and blocks until it
// completes. No production caller; reached only from db.ForceSnapshot,
// which tests use to exercise the snapshot-restore path.
func (m *Manager) Snapshot() error {
	future := m.raft.Snapshot()
	if err := future.Error(); err != nil {
		return fmt.Errorf("raft snapshot: %w", err)
	}

	return nil
}

// UserRestore feeds an external snapshot (e.g. a user-uploaded backup) into
// the Raft cluster. The leader consumes the reader as a snapshot, bumps the
// index past commitIndex, and replicates to followers via InstallSnapshot.
// Each node's FSM.Restore is called exactly once. Must be called on the leader.
func (m *Manager) UserRestore(reader io.Reader, size int64, timeout time.Duration) error {
	meta := raft.SnapshotMeta{
		Version: raft.SnapshotVersionMax,
		Size:    size,
	}

	if err := m.raft.Restore(&meta, reader, timeout); err != nil {
		return fmt.Errorf("raft user restore: %w", err)
	}

	return nil
}

// State returns the current Raft state (Leader, Follower, Candidate, Shutdown).
func (m *Manager) State() raft.RaftState {
	return m.raft.State()
}

// Stats returns the Raft stats map (wraps raft.Stats()).
func (m *Manager) Stats() map[string]string {
	return m.raft.Stats()
}

// atLeast floors d at the leader-lease timeout. ReloadConfig cannot change
// LeaderLeaseTimeout, and raft rejects a heartbeat shorter than the lease, so
// the lease is the lowest a sole voter can go without rebuilding the node.
func atLeast(d, floor time.Duration) time.Duration {
	if d < floor {
		return floor
	}

	return d
}

func (m *Manager) relaxSoleVoterTimeouts() {
	if !m.config.Enabled {
		return
	}

	if m.countServers() != 1 {
		return
	}

	if err := m.raft.ReloadConfig(m.soleVoterTimeouts); err != nil {
		logger.RaftLog.Warn("Raft: could not relax timeouts for a sole voter", zap.Error(err))
		return
	}

	logger.RaftLog.Info("Raft: relaxed election timeouts while this node is the only server",
		zap.Duration("heartbeat_timeout", m.soleVoterTimeouts.HeartbeatTimeout),
		zap.Duration("election_timeout", m.soleVoterTimeouts.ElectionTimeout),
	)
}

func (m *Manager) restoreClusterTimeouts() {
	if !m.config.Enabled || m.countServers() < 2 {
		return
	}

	if err := m.raft.ReloadConfig(m.clusterTimeouts); err != nil {
		logger.RaftLog.Warn("Raft: could not restore cluster election timeouts", zap.Error(err))
		return
	}

	logger.RaftLog.Info("Raft: restored cluster election timeouts",
		zap.Duration("heartbeat_timeout", m.clusterTimeouts.HeartbeatTimeout),
		zap.Duration("election_timeout", m.clusterTimeouts.ElectionTimeout),
	)
}

func (m *Manager) countServers() int {
	future := m.raft.GetConfiguration()
	if err := future.Error(); err != nil {
		return 0
	}

	return len(future.Configuration().Servers)
}

// AddVoter adds a new node to the Raft cluster as a voting member. Only the
// leader can add nodes. The nodeID and address identify the new server; if the
// node already exists with a different address, it is updated.
func (m *Manager) AddVoter(nodeID string, address string) error {
	if err := m.awaitAdmitted(); err != nil {
		return err
	}

	serverID := raft.ServerID(nodeID)
	serverAddr := raft.ServerAddress(address)

	future := m.raft.AddVoter(serverID, serverAddr, 0, 0)
	if err := future.Error(); err != nil {
		return fmt.Errorf("add voter %s at %s: %w", nodeID, address, err)
	}

	m.restoreClusterTimeouts()

	return nil
}

// RemoveServer removes a node from the Raft cluster. Only the leader can
// remove nodes. After removal the target node will revert to follower state
// and stop receiving replication.
func (m *Manager) RemoveServer(nodeID string) error {
	serverID := raft.ServerID(nodeID)

	future := m.raft.RemoveServer(serverID, 0, 0)
	if err := future.Error(); err != nil {
		return fmt.Errorf("remove server %s: %w", nodeID, err)
	}

	return nil
}

// ClusterEnabled returns whether the manager was started in HA mode.
func (m *Manager) DiscoveryPending() bool {
	return m.discoveryPending.Load()
}

func (m *Manager) SetBootstrap() {
	m.config.Bootstrap = true
	m.config.HasJoinToken = false
}

func (m *Manager) SetJoinSeeds(seeds []string, suffrage string) {
	m.config.Peers = seeds
	m.config.HasJoinToken = true

	if suffrage != "" {
		m.config.InitialSuffrage = suffrage
	}
}

func (m *Manager) ClusterEnabled() bool {
	return m.config.Enabled
}

func (m *Manager) LeadershipTransfer() error {
	return m.transferLeadership(nil)
}

func (m *Manager) LeadershipTransferTo(candidates []Server) error {
	if len(candidates) == 0 {
		return ErrNoTransferTarget
	}

	return m.transferLeadership(candidates)
}

func (m *Manager) transferLeadership(candidates []Server) error {
	var lastErr error

	for attempt := 1; attempt <= leadershipTransferAttempts; attempt++ {
		var (
			future raft.Future
			fields []zap.Field
		)

		if len(candidates) > 0 {
			target := candidates[(attempt-1)%len(candidates)]
			future = m.raft.LeadershipTransferToServer(raft.ServerID(target.NodeID), raft.ServerAddress(target.Address))
			fields = []zap.Field{zap.String("target_node_id", target.NodeID), zap.String("target_address", target.Address)}
		} else {
			future = m.raft.LeadershipTransfer()
		}

		err := future.Error()
		if err == nil {
			logger.RaftLog.Info("Leadership transferred", fields...)

			return nil
		}

		if errors.Is(err, raft.ErrRaftShutdown) || errors.Is(err, raft.ErrUnsupportedProtocol) {
			return err
		}

		lastErr = err

		logger.RaftLog.Warn("Leadership transfer attempt failed", append(fields,
			zap.Int("attempt", attempt),
			zap.Int("attempts", leadershipTransferAttempts),
			zap.Error(err))...)
	}

	return fmt.Errorf("leadership transfer failed after %d attempts: %w", leadershipTransferAttempts, lastErr)
}

type Server struct {
	NodeID   string
	Address  string
	Suffrage string
}

func (m *Manager) Servers() []Server {
	future := m.raft.GetConfiguration()
	if err := future.Error(); err != nil {
		return nil
	}

	servers := future.Configuration().Servers
	out := make([]Server, 0, len(servers))

	for _, srv := range servers {
		suffrage := "nonvoter"
		if srv.Suffrage == raft.Voter {
			suffrage = "voter"
		}

		out = append(out, Server{
			NodeID:   string(srv.ID),
			Address:  string(srv.Address),
			Suffrage: suffrage,
		})
	}

	return out
}

// MemberIDs returns the current Raft configuration, nonvoters included: they
// apply committed entries too. Nil on error.
func (m *Manager) MemberIDs() []string {
	future := m.raft.GetConfiguration()
	if err := future.Error(); err != nil {
		return nil
	}

	var ids []string

	for _, srv := range future.Configuration().Servers {
		ids = append(ids, string(srv.ID))
	}

	return ids
}

// Shutdown gracefully shuts down the Raft node.
func (m *Manager) Shutdown() error {
	m.shutdownOnce.Do(func() { close(m.shutdownCh) })

	<-m.leaderLoopDone

	if tc, ok := m.transport.(io.Closer); ok {
		if err := tc.Close(); err != nil {
			return fmt.Errorf("close transport: %w", err)
		}
	}

	if err := m.raft.Shutdown().Error(); err != nil {
		return fmt.Errorf("raft shutdown: %w", err)
	}

	if closer, ok := m.logStore.(interface{ Close() error }); ok {
		if err := closer.Close(); err != nil {
			return fmt.Errorf("close log store: %w", err)
		}
	}

	if m.leaderClient != nil {
		m.leaderClient.close()
	}

	if m.probeClient != nil {
		m.probeClient.close()
	}

	return nil
}

func (m *Manager) HasLeader() bool {
	addr, _ := m.raft.LeaderWithID()
	return addr != ""
}

func (m *Manager) LastContact() time.Time {
	return m.raft.LastContact()
}

func (m *Manager) ElectionTimeout() time.Duration {
	return m.raft.ReloadableConfig().ElectionTimeout
}

// WaitForLeader blocks until the cluster has an elected leader or ctx is
// cancelled. It polls LeaderWithID rather than selecting on LeaderCh, which
// only reports this node's own transitions and delivers each value to exactly
// one receiver, so the leader loop must stay its sole consumer.
func (m *Manager) WaitForLeader(ctx context.Context) error {
	if addr, _ := m.raft.LeaderWithID(); addr != "" {
		return nil
	}

	ticker := time.NewTicker(leaderPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if addr, _ := m.raft.LeaderWithID(); addr != "" {
				return nil
			}
		}
	}
}

// AddNonvoter adds a new node to the Raft cluster as a non-voting member.
// Non-voters receive log replication but do not participate in elections
// or commit quorum. Used during rolling upgrades for catch-up before promotion.
func (m *Manager) AddNonvoter(nodeID string, address string) error {
	if err := m.awaitAdmitted(); err != nil {
		return err
	}

	serverID := raft.ServerID(nodeID)
	serverAddr := raft.ServerAddress(address)

	future := m.raft.AddNonvoter(serverID, serverAddr, 0, 0)
	if err := future.Error(); err != nil {
		return fmt.Errorf("add nonvoter %s at %s: %w", nodeID, address, err)
	}

	m.restoreClusterTimeouts()

	return nil
}

const incompleteSnapshotSuffix = ".tmp"

func cleanSnapshotStaging(dataDir, raftDir string) {
	snapshotDir := filepath.Join(raftDir, "snapshots")

	dirs := []string{
		snapshotStagingDir(dataDir),
		filepath.Join(snapshotDir, "tmp"),
	}

	incomplete, err := filepath.Glob(filepath.Join(snapshotDir, "*"+incompleteSnapshotSuffix))
	if err != nil {
		logger.RaftLog.Warn("Could not scan for incomplete raft snapshots",
			zap.String("path", snapshotDir), zap.Error(err))
	}

	dirs = append(dirs, incomplete...)

	for _, dir := range dirs {
		switch _, err := os.Stat(dir); {
		case os.IsNotExist(err):
			continue
		case err != nil:
			logger.RaftLog.Warn("Could not inspect snapshot staging directory",
				zap.String("path", dir), zap.Error(err))

			continue
		}

		if err := os.RemoveAll(dir); err != nil {
			logger.RaftLog.Warn("Could not remove leftover snapshot staging directory",
				zap.String("path", dir), zap.Error(err))

			continue
		}

		logger.RaftLog.Info("Removed leftover snapshot staging directory", zap.String("path", dir))
	}
}

func newestSnapshotIndex(snaps raft.SnapshotStore) (uint64, error) {
	snapList, err := snaps.List()
	if err != nil {
		return 0, fmt.Errorf("list raft snapshots: %w", err)
	}

	var snapLast uint64

	for _, snap := range snapList {
		if snap.Index > snapLast {
			snapLast = snap.Index
		}
	}

	return snapLast, nil
}

func assertFSMNotAheadOfRaftStore(fsm *FSM, stable raft.StableStore, raftDir string) error {
	state, err := readAppliedState(context.Background(), fsm.applier.PlainDB())
	if err != nil {
		return err
	}

	if state.Index == 0 {
		return nil
	}

	currentTerm, err := stable.GetUint64(raftCurrentTermKey)
	if err != nil && !errors.Is(err, raftboltdb.ErrKeyNotFound) {
		return fmt.Errorf("read raft current term: %w", err)
	}

	if currentTerm > 0 && currentTerm >= state.Term {
		return nil
	}

	return fmt.Errorf(
		"database is ahead of the raft store: fsm_state.lastApplied=%d at term %d but %s is at term %d",
		state.Index, state.Term, raftDir, currentTerm)
}

var raftCurrentTermKey = []byte("CurrentTerm")

func assertFSMNotBehindRaftLog(fsm *FSM, logs raft.LogStore, raftDir string) error {
	state, err := readAppliedState(context.Background(), fsm.applier.PlainDB())
	if err != nil {
		return err
	}

	first, err := logs.FirstIndex()
	if err != nil {
		return fmt.Errorf("read raft log first index: %w", err)
	}

	if first == 0 || first <= state.Index+1 {
		return nil
	}

	return fmt.Errorf(
		"database is behind the raft log: fsm_state.lastApplied=%d but %s starts at log index %d, so entries %d-%d can no longer be replayed",
		state.Index, raftDir, first, state.Index+1, first-1)
}
