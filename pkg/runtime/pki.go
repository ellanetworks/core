// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ellanetworks/core/internal/api/server"
	"github.com/ellanetworks/core/internal/cluster/joinreq"
	"github.com/ellanetworks/core/internal/cluster/listener"
	"github.com/ellanetworks/core/internal/cluster/pkiagent"
	"github.com/ellanetworks/core/internal/cluster/pkiissuer"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/pki"
	"go.uber.org/zap"
)

// pkiState collects the runtime-wide PKI plumbing: the local
// per-node self-signed certificate (via Agent), the leader-side
// register/mint service (via Service, populated on leader
// promotion), and an in-memory pin map mirroring
// cluster_node_certs that the listener consults at handshake time.
type pkiState struct {
	agent  *pkiagent.Agent
	issuer *pkiissuer.Service

	issuerMu sync.Mutex

	bootstrapPins atomic.Pointer[map[string]string]
	pins          atomic.Pointer[map[string]string]
	removed       atomic.Pointer[map[string]string]
}

func (p *pkiState) activePins() map[string]string {
	var replicated, bootstrap map[string]string

	if m := p.pins.Load(); m != nil {
		replicated = *m
	}

	if m := p.bootstrapPins.Load(); m != nil {
		bootstrap = *m
	}

	if _, caughtUp := replicated[p.leafFingerprint()]; caughtUp || len(bootstrap) == 0 {
		return replicated
	}

	if len(replicated) == 0 {
		return bootstrap
	}

	merged := make(map[string]string, len(bootstrap)+len(replicated))
	for fp, nid := range bootstrap {
		merged[fp] = nid
	}

	for fp, nid := range replicated {
		merged[fp] = nid
	}

	return merged
}

func (p *pkiState) ensureIssuer(dbInstance *db.Database) {
	p.issuerMu.Lock()
	defer p.issuerMu.Unlock()

	if p.issuer == nil {
		p.issuer = pkiissuer.New(dbInstance, p.leafFingerprint)
		server.SetPKIIssuer(p.issuer)
	}
}

// leafFingerprint is the pkiissuer.LocalLeafFunc accessor: the pin of
// the cert this node presents on the cluster listener, "" until one
// exists.
func (p *pkiState) leafFingerprint() string {
	leaf := p.agent.Leaf()
	if leaf == nil {
		return ""
	}

	return pki.Fingerprint(leaf.Leaf)
}

func (p *pkiState) Issuer() *pkiissuer.Service {
	p.issuerMu.Lock()
	defer p.issuerMu.Unlock()

	return p.issuer
}

func newPKIState(nodeID string, clusterID, dataDir, bindAddress string) *pkiState {
	return &pkiState{
		agent: pkiagent.NewAgent(nodeID, clusterID, dataDir, bindAddress),
	}
}

func (p *pkiState) loadLeaf() error {
	if !p.agent.HaveLeafOnDisk() {
		return nil
	}

	if err := p.agent.Load(); err != nil {
		return fmt.Errorf("load leaf: %w", err)
	}

	// Seed the in-memory pin map with at least our own
	// fingerprint, so the listener can answer handshakes
	// before raft replication of cluster_node_certs lands.
	p.SeedPinsFromAgentDisk()

	return nil
}

func (p *pkiState) LeafFunc() listener.LeafFunc {
	return func() *tls.Certificate { return p.agent.Leaf() }
}

// PinFunc returns the listener accessor that resolves a peer's
// fingerprint against the cached pin map.
func (p *pkiState) PinFunc() listener.PinFunc {
	return func(fingerprint string) listener.PinResult {
		m := p.activePins()

		nid, ok := m[fingerprint]

		var removed bool

		if !ok {
			if r := p.removed.Load(); r != nil {
				nid, removed = (*r)[fingerprint]
			}
		}

		known := make([]string, 0, len(m))
		for _, n := range m {
			known = append(known, n)
		}

		return listener.PinResult{
			Found:        ok,
			Removed:      removed,
			NodeID:       nid,
			CacheSize:    len(m),
			KnownNodeIDs: known,
		}
	}
}

func (p *pkiState) selfRemoved() bool {
	fp := p.leafFingerprint()
	if fp == "" {
		return false
	}

	r := p.removed.Load()
	if r == nil {
		return false
	}

	nid, ok := (*r)[fp]

	return ok && nid == p.agent.NodeID
}

// SeedPinsFromAgentDisk installs the disk-resident pin map (the
// local node's own pin plus the peer-pins.json snapshot saved by
// the most recent JoinFlow / register call) so the listener can
// verify peers for as long as the replicated table has not landed.
func (p *pkiState) SeedPinsFromAgentDisk() {
	m, err := p.agent.LoadPeerPins()
	if err != nil {
		logger.EllaLog.Warn("seed pins: load peer-pins.json", zap.Error(err))

		m = map[string]string{}
	}

	if leaf := p.agent.Leaf(); leaf != nil && leaf.Leaf != nil {
		m[pki.Fingerprint(leaf.Leaf)] = p.agent.NodeID
	}

	if len(m) == 0 {
		return
	}

	p.bootstrapPins.Store(&m)
}

// RefreshPins reads cluster_node_certs and replaces the replicated pin set.
func (p *pkiState) RefreshPins(ctx context.Context, dbInstance *db.Database) error {
	rows, err := dbInstance.ListClusterNodeCerts(ctx)
	if err != nil {
		return err
	}

	m := make(map[string]string, len(rows))
	for _, r := range rows {
		m[r.Fingerprint] = r.NodeID
	}

	tombstones, err := dbInstance.ListRemovedClusterNodes(ctx)
	if err != nil {
		return err
	}

	tombstoned := make(map[string]string, len(tombstones))
	for _, r := range tombstones {
		tombstoned[r.Fingerprint] = r.NodeID
	}

	p.removed.Store(&tombstoned)

	prev := p.pins.Load()

	p.pins.Store(&m)

	if prev == nil || len(*prev) == 0 {
		logger.EllaLog.Info("cluster pin cache populated from DB",
			zap.Int("pins", len(m)))

		return nil
	}

	added, removed := pinDelta(*prev, m)

	logger.EllaLog.Debug("cluster pin cache refreshed",
		zap.Int("size", len(m)),
		zap.Strings("added", added),
		zap.Strings("removed", removed))

	return nil
}

// pinDelta returns the nodeIDs that were added in next vs prev and
// the nodeIDs that were removed.
func pinDelta(prev, next map[string]string) (added, removed []string) {
	for fp, nid := range next {
		if _, ok := prev[fp]; !ok {
			added = append(added, nid)
		}
	}

	for fp, nid := range prev {
		if _, ok := next[fp]; !ok {
			removed = append(removed, nid)
		}
	}

	return added, removed
}

// pinRefreshInterval is a slow drift backstop. The hot path is the
// changefeed subscription in runPinSubscriber, which reacts the
// instant a cluster_node_certs apply lands; this tick only covers
// the unlikely case where the in-memory cache and the replicated
// table diverge for some other reason.
const pinRefreshInterval = 5 * time.Minute

func runPinRefresher(ctx context.Context, pki *pkiState, dbInstance *db.Database) {
	t := time.NewTicker(pinRefreshInterval)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := pki.RefreshPins(ctx, dbInstance); err != nil {
				logger.EllaLog.Warn("periodic pin refresh failed", zap.Error(err))
			}

			fenceIfSelfRemoved(pki, dbInstance)
		}
	}
}

// runPinSubscriber rebuilds the in-memory pin map every time the FSM
// applies a cluster_node_certs upsert or delete on this node. Because
// every node — leader and followers — applies replicated entries,
// every node's pin cache stays in lockstep with the replicated table
// without depending on HTTP-handler nudges or the slow tick.
func runPinSubscriber(ctx context.Context, pki *pkiState, dbInstance *db.Database) {
	wakeup, stop := dbInstance.Changefeed().Wakeup(db.TopicClusterNodeCerts)
	defer stop()

	if err := pki.RefreshPins(ctx, dbInstance); err != nil {
		logger.EllaLog.Warn("initial pin refresh failed", zap.Error(err))
	}

	fenceIfSelfRemoved(pki, dbInstance)

	for {
		select {
		case <-ctx.Done():
			return
		case <-wakeup:
			if err := pki.RefreshPins(ctx, dbInstance); err != nil {
				logger.EllaLog.Warn("pin refresh on changefeed wakeup failed", zap.Error(err))
			}

			fenceIfSelfRemoved(pki, dbInstance)
		}
	}
}

func fenceIfSelfRemoved(pki *pkiState, dbInstance *db.Database) {
	if pki.selfRemoved() {
		dbInstance.MarkRemoved("the cluster recorded this node as removed")
	}
}

// maybeRestoreFromBundle extracts restore.bundle from the database
// directory when present and the database file does not yet exist.
func maybeRestoreFromBundle(dbPath string) (bool, error) {
	bundlePath := filepath.Join(filepath.Dir(dbPath), "restore.bundle")

	if _, err := os.Stat(bundlePath); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}

		return false, fmt.Errorf("stat restore.bundle: %w", err)
	}

	if _, err := os.Stat(dbPath); err == nil {
		logger.EllaLog.Warn("database file already exists; ignoring restore.bundle",
			zap.String("bundle", bundlePath),
			zap.String("path", dbPath))

		return false, nil
	}

	if err := db.ExtractForRestore(bundlePath, dbPath); err != nil {
		return false, fmt.Errorf("extract restore bundle: %w", err)
	}

	if err := os.Remove(bundlePath); err != nil {
		logger.EllaLog.Warn("failed to remove restore bundle after extract",
			zap.String("bundle", bundlePath), zap.Error(err))
	}

	logger.EllaLog.Info("restored cluster state from bundle",
		zap.String("bundle", bundlePath))

	return true, nil
}

// joinRetryInterval paces the retry loop in runJoinFlow. 2s is tight
// enough for fresh-cluster bootstrap to converge in seconds, loose
// enough that a peer rebooting doesn't see a stampede.
const joinRetryInterval = 2 * time.Second

const joinRequestTimeout = 60 * time.Second

func awaitAPIJoin(ctx context.Context, pki *pkiState, dbInstance *db.Database) error {
	coord := joinreq.Default()

	coord.Open()

	defer coord.Close()

	logger.EllaLog.Info("Waiting to be told what cluster to be: POST /api/v1/init to found one, or POST /api/v1/cluster/join with a token and a seed address to join an existing one")

	for {
		req, err := coord.Await(ctx)
		if err != nil {
			return err
		}

		applyErr := applyJoinRequest(ctx, pki, dbInstance, req)
		if applyErr == nil {
			applyErr = dbInstance.StartDiscovery(ctx)
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		coord.Report(applyErr)

		if applyErr == nil {
			logger.EllaLog.Info("Cluster instruction accepted",
				zap.String("mode", string(req.Mode)),
				zap.Strings("seed_addresses", req.SeedAddresses))

			return nil
		}

		logger.EllaLog.Warn("Cluster instruction failed; still waiting for a usable one",
			zap.Error(applyErr))
	}
}

func applyJoinRequest(ctx context.Context, pkiState *pkiState, dbInstance *db.Database, req joinreq.Request) error {
	if req.Mode == joinreq.ModeBootstrap {
		dbInstance.SetBootstrap()

		return nil
	}

	if pkiState.agent.HaveLeafOnDisk() {
		return errors.New("this node already holds a cluster certificate; delete its data directory before adding it to a cluster")
	}

	joinCtx, cancel := context.WithTimeout(ctx, joinRequestTimeout)
	defer cancel()

	if err := runJoinFlow(joinCtx, pkiState.agent, req.SeedAddresses, req.Token); err != nil {
		return err
	}

	if err := pkiState.agent.Load(); err != nil {
		return fmt.Errorf("load leaf: %w", err)
	}

	pkiState.SeedPinsFromAgentDisk()
	dbInstance.SetJoinSeeds(req.SeedAddresses, req.Suffrage)

	return nil
}

// runJoinFlow walks cluster.peers, presenting token, until one peer
// accepts the cert registration. Retries the full list until ctx is
// cancelled — every failure mode here (peer not yet listening, leader
// not yet past leader-init, self-resolving peer entry, transient
// network) clears on a later pass, so we let the orchestrator decide
// when to give up.
func runJoinFlow(ctx context.Context, agent *pkiagent.Agent, peers []string, token string) error {
	if token == "" {
		return nil
	}

	if len(peers) == 0 {
		return errors.New("cluster.join-token is set but cluster.peers is empty")
	}

	for {
		errs := make([]error, 0, len(peers))

		for _, addr := range peers {
			joinCtx, cancel := context.WithTimeout(ctx, 10*time.Second)

			err := agent.JoinFlow(joinCtx, addr, token)

			cancel()

			if err == nil {
				logger.EllaLog.Info("join flow completed; cert registered",
					zap.String("peer", addr))

				return nil
			}

			if errors.Is(err, pkiagent.ErrJoinRefused) {
				return fmt.Errorf("peer %s: %w", addr, err)
			}

			errs = append(errs, fmt.Errorf("peer %s: %w", addr, err))
		}

		logger.EllaLog.Warn("join flow: no peer accepted, retrying",
			zap.Duration("interval", joinRetryInterval),
			zap.Error(errors.Join(errs...)))

		select {
		case <-ctx.Done():
			return fmt.Errorf("join flow aborted: %w", errors.Join(append(errs, ctx.Err())...))
		case <-time.After(joinRetryInterval):
		}
	}
}

// runAMFPointerSubscriber reloads this node's AMF Pointer whenever the
// FSM applies a cluster_members change. The leader allocates the
// pointer into the replicated row; every node, leader or follower,
// picks its own up from the same entry.
func runAMFPointerSubscriber(ctx context.Context, dbInstance *db.Database) {
	wakeup, stop := dbInstance.Changefeed().Wakeup(db.TopicClusterMembers)
	defer stop()

	if err := dbInstance.RefreshAMFPointer(ctx); err != nil {
		logger.EllaLog.Warn("initial AMF Pointer refresh failed", zap.Error(err))
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-wakeup:
			if err := dbInstance.RefreshAMFPointer(ctx); err != nil {
				logger.EllaLog.Warn("AMF Pointer refresh on changefeed wakeup failed", zap.Error(err))
			}
		}
	}
}
