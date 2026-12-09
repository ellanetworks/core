// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"archive/tar"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/ellanetworks/core/diameter"
	"github.com/ellanetworks/core/diameter/cx"
	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/amf/nas"
	"github.com/ellanetworks/core/internal/amf/ngap"
	"github.com/ellanetworks/core/internal/api"
	"github.com/ellanetworks/core/internal/api/server"
	"github.com/ellanetworks/core/internal/ausf"
	"github.com/ellanetworks/core/internal/bgp"
	"github.com/ellanetworks/core/internal/cluster/drain"
	"github.com/ellanetworks/core/internal/cluster/joinreq"
	"github.com/ellanetworks/core/internal/cluster/listener"
	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/dbwriter"
	"github.com/ellanetworks/core/internal/diameternode"
	"github.com/ellanetworks/core/internal/encryption/keymanager"
	"github.com/ellanetworks/core/internal/hss"
	"github.com/ellanetworks/core/internal/hss/psi"
	"github.com/ellanetworks/core/internal/jobs"
	"github.com/ellanetworks/core/internal/kernel"
	"github.com/ellanetworks/core/internal/lmf"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/metrics"
	"github.com/ellanetworks/core/internal/mme"
	mmenas "github.com/ellanetworks/core/internal/mme/nas"
	mmes1ap "github.com/ellanetworks/core/internal/mme/s1ap"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/netutil"
	"github.com/ellanetworks/core/internal/pcf"
	ellaraft "github.com/ellanetworks/core/internal/raft"
	"github.com/ellanetworks/core/internal/reconciler"
	"github.com/ellanetworks/core/internal/roaming"
	"github.com/ellanetworks/core/internal/sctplisten"
	"github.com/ellanetworks/core/internal/sessions"
	"github.com/ellanetworks/core/internal/smf"
	"github.com/ellanetworks/core/internal/smsf"
	"github.com/ellanetworks/core/internal/supportbundle"
	"github.com/ellanetworks/core/internal/tracing"
	"github.com/ellanetworks/core/internal/udm"
	"github.com/ellanetworks/core/internal/ueregistration"
	"github.com/ellanetworks/core/internal/upf"
	"github.com/ellanetworks/core/internal/upf/bpfdump"
	"github.com/ellanetworks/core/internal/upf/ebpf"
	"github.com/ellanetworks/core/internal/upf/engine"
	"github.com/ellanetworks/core/internal/upflink"
	"github.com/ellanetworks/core/s1ap"
	amfsctp "github.com/ellanetworks/core/sctp"
	"github.com/ellanetworks/core/version"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/exp/zapslog"
)

var getInterfaceIPs = config.GetInterfaceIPs

var staleLeaseCleanup struct {
	mu   sync.Mutex
	done bool
}

func clearStaleDynamicLeases(ctx context.Context, dbInstance *db.Database) error {
	staleLeaseCleanup.mu.Lock()
	defer staleLeaseCleanup.mu.Unlock()

	if staleLeaseCleanup.done {
		return nil
	}

	if err := dbInstance.DeleteDynamicLeasesByNode(ctx, dbInstance.RaftID()); err != nil {
		return err
	}

	staleLeaseCleanup.done = true

	return nil
}

type RuntimeConfig struct {
	UPFTokenFile        string
	ConfigPath          string
	RegisterExtraRoutes func(mux *http.ServeMux)
	EmbedFS             fs.FS
}

func Start(ctx context.Context, rc RuntimeConfig) error {
	// A native-XDP attach on a NIC shared by N2 and N3 briefly flushes the RAN
	// interface's address, which can be absent at startup. Retry validation
	// across that window; any non-address error fails fast.
	var cfg config.Config

	err := netutil.Retry(ctx, netutil.BindTimeout, netutil.BindInterval,
		func(e error) bool { return errors.Is(e, config.ErrNoInterfaceIP) },
		func() error {
			var vErr error

			cfg, vErr = config.Validate(rc.ConfigPath)

			return vErr
		})
	if err != nil {
		return fmt.Errorf("couldn't validate config: %w", err)
	}

	if err := logger.ConfigureLogging(
		cfg.Logging.SystemLogging.Level,
		cfg.Logging.SystemLogging.Output,
		cfg.Logging.SystemLogging.Path,
		cfg.Logging.AuditLogging.Output,
		cfg.Logging.AuditLogging.Path,
	); err != nil {
		return fmt.Errorf("couldn't configure logging: %w", err)
	}

	ver := version.GetVersion()

	logger.EllaLog.Info("Starting Ella Core",
		zap.String("service.version", ver.Version),
		zap.String("service.revision", ver.Revision),
	)

	var tp *trace.TracerProvider

	if cfg.Telemetry.Enabled {
		tp, err = tracing.InitTracer(ctx, tracing.TelemetryConfig{
			OTLPEndpoint:    cfg.Telemetry.OTLPEndpoint,
			ServiceName:     "ella-core",
			ServiceVersion:  ver.Version,
			ServiceRevision: ver.Revision,
		})
		if err != nil {
			return fmt.Errorf("couldn't initialize tracer: %w", err)
		}
	}

	if cfg.Mode == config.UserPlane {
		if tp != nil {
			defer func() { _ = tp.Shutdown(context.Background()) }()
		}

		return runUPFWorker(ctx, cfg, rc.UPFTokenFile)
	}

	if rc.UPFTokenFile != "" {
		return errors.New("-upf-token-file is only valid in user-plane mode")
	}

	var upfCore *upflink.CoreIdentity
	if cfg.UPFLink != nil {
		upfCore, err = upflink.LoadCore(filepath.Dir(cfg.DB.Path))
		if err != nil {
			return fmt.Errorf("upf-link identity: %w", err)
		}
	}

	ellaraft.RegisterMetrics()

	apiAddress := advertisedAPIAddress(cfg)

	dataDir := filepath.Dir(cfg.DB.Path)

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("couldn't create data directory %s: %w", dataDir, err)
	}

	if err := ellaraft.CheckNotRemoved(dataDir); err != nil {
		return err
	}

	raftID, err := ellaraft.ResolveRaftID(dataDir)
	if err != nil {
		return err
	}

	if cfg.Cluster.NodeID != 0 && strconv.Itoa(cfg.Cluster.NodeID) != raftID {
		logger.EllaLog.Warn("cluster.node-id no longer sets this node's identity and does not match the persisted one",
			zap.Int("config_node_id", cfg.Cluster.NodeID), zap.String("node_id", raftID))
	}

	raftCfg := ellaraft.ClusterConfig{
		Enabled:           cfg.Cluster.Enabled,
		RaftID:            raftID,
		BindAddress:       cfg.Cluster.BindAddress,
		AdvertiseAddress:  cfg.Cluster.AdvertiseAddress,
		APIAddress:        apiAddress,
		Peers:             cfg.Cluster.Peers,
		HasJoinToken:      cfg.Cluster.JoinToken != "",
		JoinTimeout:       cfg.Cluster.JoinTimeout,
		ProposeTimeout:    cfg.Cluster.ProposeTimeout,
		SnapshotInterval:  cfg.Cluster.SnapshotInterval,
		SnapshotThreshold: cfg.Cluster.SnapshotThreshold,
		TrailingLogs:      cfg.Cluster.TrailingLogs,
		SchemaVersion:     db.SchemaVersion(),
		InitialSuffrage:   cfg.Cluster.InitialSuffrage,
		BinaryVersion:     ver.Version,
	}

	var clusterLn *listener.Listener

	var raftOpts []ellaraft.ManagerOption

	var pki *pkiState

	restoredFromBundle, err := maybeRestoreFromBundle(cfg.DB.Path)
	if err != nil {
		return fmt.Errorf("restore bundle: %w", err)
	}

	if cfg.Cluster.Enabled {
		dataDir := filepath.Dir(cfg.DB.Path)

		raftCfg.Bootstrap = restoredFromBundle

		// cluster-id is unknown at construction; on a fresh first
		// boot the agent gets it from the leader-init path; on a
		// joining node it gets it from the join token's claims;
		// across restarts it's recovered from the on-disk leaf's
		// SPIFFE URI.
		pki = newPKIState(raftID, "", dataDir, cfg.Cluster.BindAddress)

		if err := pki.loadLeaf(); err != nil {
			return err
		}

		clusterLn = listener.New(listener.Config{
			BindAddress:      cfg.Cluster.BindAddress,
			AdvertiseAddress: cfg.Cluster.AdvertiseAddress,
			NodeID:           raftID,
			Pin:              pki.PinFunc(),
			Leaf:             pki.LeafFunc(),
		})
		raftOpts = append(raftOpts, ellaraft.WithClusterListener(clusterLn))
	}

	keyManager := keymanager.New(cfg.Encryption, filepath.Join(dataDir, "raft"))

	dbInstance, err := db.NewDatabase(ctx, cfg.DB.Path, raftCfg, db.WithRaftOptions(raftOpts...), db.WithClusterKeys(keyManager))
	if err != nil {
		return fmt.Errorf("couldn't initialize database: %w", err)
	}

	ctx, stopOnRemoval := context.WithCancelCause(ctx)
	defer stopOnRemoval(nil)

	go func() {
		select {
		case <-dbInstance.Removed():
			stopOnRemoval(ellaraft.ErrRemoved)
		case <-ctx.Done():
		}
	}()

	encryptionWakeup, stopEncryptionWakeup := dbInstance.Changefeed().Wakeup(db.TopicEncryption, db.TopicClusterMembers)
	defer stopEncryptionWakeup()

	keyManager.Attach(dbInstance, encryptionWakeup)
	keyManager.OnKeysChanged(func() { dbInstance.Changefeed().Publish(db.TopicEncryptionKeys, 0) })
	keymanager.RegisterMetrics(keyManager)
	server.SetClusterKeys(keyManager)

	_ = keyManager.Unlock(ctx)

	if pki != nil {
		pki.agent.Keys = keyManager

		// Join-token path runs before the listener comes up so raft
		// can mTLS-handshake as soon as it forms.
		if !pki.agent.HaveLeafOnDisk() {
			if err := runJoinFlow(ctx, pki.agent, cfg.Cluster.Peers, cfg.Cluster.JoinToken); err != nil {
				return fmt.Errorf("join flow: %w", err)
			}

			if err := pki.loadLeaf(); err != nil {
				return err
			}
		}
	}

	bufferedWriter := startRadioEventWriter(dbInstance)

	// Provide the runtime config file contents to the supportbundle generator
	// so support bundles include the exact YAML used at startup. This is safe
	// because main controls what is exposed via the provider; here we simply
	// read the file from the configured path.
	supportbundle.ConfigProvider = func(ctx context.Context) ([]byte, error) {
		return os.ReadFile(rc.ConfigPath)
	}

	server.RegisterMetrics()

	// --- Phase A: start the HTTP server with discovery-only routes so
	// peers can probe /api/v1/status and POST /api/v1/cluster/members
	// during Raft cluster formation. ---
	apiServer, err := api.StartDiscovery(ctx, dbInstance, cfg, rc.EmbedFS, keyManager)
	if err != nil {
		return fmt.Errorf("couldn't start API (discovery): %w", err)
	}

	server.SetJoinCoordinator(joinreq.Default())

	if clusterLn != nil {
		stopClusterHTTP := server.StartClusterHTTP(dbInstance, clusterLn, cfg.Telemetry.Enabled)
		defer stopClusterHTTP()

		if pki != nil {
			pki.ensureIssuer(dbInstance)
			server.RegisterBootstrapALPN(clusterLn, pki.Issuer())
		}

		if err := clusterLn.Start(ctx); err != nil {
			return fmt.Errorf("cluster listener: %w", err)
		}
	}

	if cfg.Cluster.Enabled && cfg.Cluster.JoinToken == "" && !raftCfg.Bootstrap && dbInstance.DiscoveryPending() {
		if err := awaitAPIJoin(ctx, pki, dbInstance); err != nil {
			if ctx.Err() != nil {
				logger.EllaLog.Info("Shutdown signal received, exiting.")

				return removalCause(ctx)
			}

			return fmt.Errorf("await cluster join: %w", err)
		}
	}

	if err := dbInstance.StartDiscovery(ctx); err != nil {
		if ctx.Err() != nil {
			logger.EllaLog.Info("Shutdown signal received, exiting.")

			return removalCause(ctx)
		}

		return fmt.Errorf("couldn't form the cluster: %w", err)
	}

	var wg sync.WaitGroup

	wg.Go(func() {
		awaitInitialSettings(ctx, dbInstance, pki)
	})

	dbInstance.OnLeadership(server.LeadershipAudit(dbInstance.RaftID()))
	dbInstance.OnLeadership(keyManager.Lead)
	dbInstance.OnLeadership(keyManager.Maintain)
	dbInstance.OnLeadership(keyManager.Upgrade)

	wg.Go(func() {
		keyManager.Run(ctx)
	})

	purgeWakeup, stopPurgeWakeup := dbInstance.Changefeed().Wakeup(db.TopicEncryption, db.TopicEncryptionKeys)
	defer stopPurgeWakeup()

	wg.Go(func() {
		keyManager.Purge(ctx, purgeWakeup)
	})

	wg.Go(func() {
		keyManager.Probe(ctx)
	})

	if pki != nil {
		dbInstance.OnLeadership(newPKILeader(pki, dbInstance, raftID, ver.Version, restoredFromBundle).run)
	}

	wg.Go(func() {
		jobs.RunDataRetentionWorker(ctx, dbInstance)
	})

	wg.Go(func() {
		jobs.RunJoinTokenTidyWorker(ctx, dbInstance)
	})

	wg.Go(func() {
		sessions.CleanUp(ctx, dbInstance)
	})

	// Pin-cache propagation: runPinSubscriber rebuilds the in-memory
	// pin map every time the FSM applies a cluster_node_certs upsert
	// or delete on this node, so leaders and followers learn new
	// peers' pins the instant the entry replicates rather than
	// waiting on the slow refresh tick. runPinRefresher remains as a
	// drift backstop.
	if pki != nil {
		wg.Go(func() {
			runPinSubscriber(ctx, pki, dbInstance)
		})

		wg.Go(func() {
			runPinRefresher(ctx, pki, dbInstance)
		})
	}

	wg.Go(func() {
		runAMFPointerSubscriber(ctx, dbInstance)
	})

	wg.Go(func() {
		runRadioEventSettingsSubscriber(ctx, dbInstance)
	})

	forwarding, err := dbInstance.ListSliceDataNetworkForwarding(ctx)
	if err != nil {
		return fmt.Errorf("couldn't determine which data networks use NAT: %w", err)
	}

	anyNAT := slices.ContainsFunc(forwarding, func(f db.SliceDataNetworkForwarding) bool { return f.NAT })

	everyNAT, err := dbInstance.NATCoversEveryDataNetwork(ctx)
	if err != nil {
		return fmt.Errorf("couldn't determine which data networks use NAT: %w", err)
	}

	isFlowAccountingEnabled, err := dbInstance.IsFlowAccountingEnabled(ctx)
	if err != nil {
		return fmt.Errorf("couldn't determine if flow accounting is enabled: %w", err)
	}

	n6AddrV4, n6AddrV6 := lookupN6Addresses(cfg.Interfaces.N6.Name)
	if cfg.Mode != config.ControlPlane && !n6AddrV4.IsValid() {
		logger.EllaLog.Warn("N6 interface has no IPv4 address; starting without it. User-plane and BGP will be degraded until an address is present",
			zap.String("interface", cfg.Interfaces.N6.Name))
	}

	realKernel := kernel.NewRealKernel(cfg.Interfaces.N3.Name, cfg.Interfaces.N6.Name)

	uePools := collectUEPools(ctx, dbInstance)
	n3Addr, _ := netip.ParseAddr(cfg.Interfaces.N3.Address)
	routeFilter := bgp.BuildRouteFilter(uePools, n3Addr, cfg.Interfaces.N6.Name)
	importStore := &bgpImportPrefixAdapter{db: dbInstance}

	var bgpOpts []bgp.Option
	if cfg.Mode != config.ControlPlane {
		bgpOpts = []bgp.Option{
			bgp.WithKernel(realKernel),
			bgp.WithImportPrefixStore(importStore),
			bgp.WithRouteFilter(routeFilter),
			bgp.WithN6Interface(cfg.Interfaces.N6.Name),
		}
	}

	bgpService := bgp.New(n6AddrV4, n6AddrV6, logger.EllaLog, bgpOpts...)

	bgpSettings, err := dbInstance.GetBGPSettings(ctx)
	if err != nil {
		return fmt.Errorf("couldn't get BGP settings: %w", err)
	}

	if bgpSettings.Enabled {
		bgpPeers, err := dbInstance.ListAllBGPPeers(ctx)
		if err != nil {
			return fmt.Errorf("couldn't list BGP peers: %w", err)
		}

		servicePeers := server.DBPeersToBGPPeers(bgpPeers)

		if err := adoptRouterID(ctx, dbInstance, bgpSettings, n6AddrV4); err != nil {
			logger.EllaLog.Warn("BGP is enabled but has no router ID and none could be taken from the N6 interface; set one to start BGP",
				zap.String("interface", cfg.Interfaces.N6.Name), zap.Error(err))
		}

		if err := bgpService.Start(ctx, server.DBSettingsToBGPSettings(bgpSettings), servicePeers, !everyNAT); err != nil {
			listenAddr := bgpSettings.ListenAddress
			if listenAddr == "" {
				listenAddr = ":179"
			}

			logger.EllaLog.Error("BGP failed to start; the BGP settings reconciler will retry. If the listen address is in use, stop any external BGP daemon (FRR, BIRD) before enabling integrated BGP.", zap.String("address", listenAddr), zap.Error(err))
		}
	}

	// BGP reconciler: the single driver of BGP advertisements. Watches
	// the replicated ip_leases table and keeps the BGP RIB aligned with
	// the leases owned by this cluster node. Runs even when BGP is
	// disabled — the reconciler's calls are no-ops against a stopped
	// service, and starting here means re-enabling BGP via the API does
	// not need separate reconciler wiring.
	bgpWakeup, stopBgpWakeup := dbInstance.Changefeed().Wakeup(db.TopicIPLeases, db.TopicFramedRoutes, db.TopicDataNetworks)
	defer stopBgpWakeup()

	bgpStore := &bgpLeaseStoreAdapter{db: dbInstance}
	bgpReconciler := bgp.NewReconciler(bgpService, bgpStore, dbInstance.RaftID(), bgpWakeup)

	// The N6 address watcher keeps the BGP next-hops aligned with the
	// interface.
	n6WatchCtx, stopN6Watch := context.WithCancel(ctx)
	n6WatchDone := make(chan struct{})

	defer stopN6Watch()

	go func() {
		defer close(n6WatchDone)

		if cfg.Mode == config.ControlPlane {
			return
		}

		watchN6Addresses(n6WatchCtx, cfg.Interfaces.N6.Name, bgpService, func(v4 netip.Addr) {
			adoptRouterIDWhenMissing(n6WatchCtx, dbInstance, v4)
		})
	}()

	n3Settings, err := dbInstance.GetN3Settings(ctx)
	if err != nil {
		return fmt.Errorf("couldn't get N3 external address: %w", err)
	}

	n3IPv4, n3IPv6 := resolveN3Addresses(cfg.Interfaces.N3)

	advertisedN3IPv4 := n3IPv4
	advertisedN3IPv6 := n3IPv6

	if n3Settings != nil && n3Settings.ExternalAddress != "" {
		externalIPv4, externalIPv6, err := models.ParseN3ExternalAddress(n3Settings.ExternalAddress)
		if err != nil {
			logger.EllaLog.Warn("Ignoring invalid N3 external address from N3 settings", zap.Error(err))
		} else {
			advertisedN3IPv4 = externalIPv4
			advertisedN3IPv6 = externalIPv6
			logger.EllaLog.Debug("Using N3 external address from N3 settings",
				zap.Stringer("n3_external_ipv4", advertisedN3IPv4),
				zap.Stringer("n3_external_ipv6", advertisedN3IPv6))
		}
	}

	var smfOpts []smf.Option
	if cfg.UPFLink == nil {
		smfOpts = append(smfOpts, smf.WithMaxSessions(ebpf.NewMapSizing(cfg.Datapath.MaxSessions).MaxSessions))
	}

	cp := newControlPlane(ctx, dbInstance, raftID, smfOpts...)
	pcfInstance, smfInstance, subscriptions := cp.pcf, cp.smf, cp.subscriptions

	if cfg.Telemetry.Enabled {
		cp.enableRANTrace()
	}

	var (
		upfInstance   *upf.UPF
		upfReconciler *upf.SettingsReconciler
		pool          *upfPool
	)
	if cfg.UPFLink != nil {
		pool = newUPFPool(dbInstance, smfInstance)
		pool.pin, pool.core, pool.epoch, pool.allowed = upfCore.Pin, upfCore, uuid.NewString(), cfg.UPFLink.Allowed

		if dbInstance.ClusterEnabled() {
			wg.Go(func() {
				t := time.NewTicker(10 * time.Second)
				defer t.Stop()

				for {
					if err := dbInstance.PublishUPFController(ctx, dbInstance.RaftID(), upfCore.Pin); err != nil && ctx.Err() == nil {
						logger.SmfLog.Warn("UPF controller key registration pending", zap.Error(err))
					}

					select {
					case <-ctx.Done():
						return
					case <-t.C:
					}
				}
			})
		}

		pool.grace = cfg.UPFLink.DisconnectedLimit
		for _, name := range cfg.UPFLink.Allowed {
			pool.members[name] = &poolMember{status: upflink.Status{Name: name}}
		}

		bgpStore.pool = pool
	} else {
		logger.SmfLog.Info("Using the local UPF only; configure upf-link to accept remote UPFs")
	}

	var (
		listUPFs     func() []server.UPFStatus
		upfAdmission server.UPFAdmissionFunc
		inviteUPF    server.InviteUPFFunc
	)

	countedRadios := func() map[uint16]string { return nil }

	if cfg.Mode != config.ControlPlane {
		var localReporter engine.SMFReportHandler = smfInstance
		if pool != nil {
			localReporter = localReports{SMFReportHandler: smfInstance, pool: pool}
		}

		upfInstance, err = upf.Start(ctx, localReporter, cfg.Interfaces.N3, n3IPv4, n3IPv6, advertisedN3IPv4, advertisedN3IPv6, cfg.Interfaces.N6, cfg.Datapath, cfg.Interfaces.NetworkInstances, anyNAT, isFlowAccountingEnabled)
		if err != nil {
			return fmt.Errorf("couldn't start UPF: %w", err)
		}

		upfReconciler = upf.NewSettingsReconciler(upfInstance, dbInstance, dbInstance.Changefeed(), n3IPv4, n3IPv6)
		upfReconciler.Start()

		defer upfReconciler.Stop()

		eng := upfInstance.Engine()

		smfUPF := &smfUPFAdapter{engine: eng, upf: upfInstance}
		smfInstance.SetUPF(smfUPF)

		status := func() upflink.Status { return workerStatus(cfg, upfInstance, localUPFName, localUPFName) }
		listUPFs = func() []server.UPFStatus {
			s := poolMember{status: status(), ready: true, sessions: uint32(smfInstance.SessionCount()), lastSeen: time.Now()}
			return []server.UPFStatus{s.view()}
		}

		if pool != nil {
			local := &poolMember{status: status(), ready: true, link: localLink{smfUPF}}
			pool.members[localUPFName] = local
			watchCtx, cancel := context.WithCancel(ctx)
			stopped := make(chan struct{})

			defer func() { cancel(); <-stopped }()

			go func() {
				defer close(stopped)

				t := time.NewTicker(2 * time.Second)
				defer t.Stop()

				for {
					select {
					case <-watchCtx.Done():
						return
					case <-upfInstance.NetworkInstanceChanges():
					case <-t.C:
					}

					s := status()

					pool.mu.Lock()
					pool.updateStatus(local, &s)
					pool.mu.Unlock()
				}
			}()
		}

		// Initialize SDF filters from database
		if eng != nil && dbInstance != nil {
			eng.SetBPFObjects(ctx, eng.BpfObjects, dbInstance)
		}

		supportbundle.BpfDumper = func(ctx context.Context, tw *tar.Writer) (supportbundle.SectionStatus, error) {
			if eng == nil || eng.BpfObjects == nil {
				return supportbundle.SectionStatus{Status: "omitted", Reason: "BPF objects unavailable"}, nil
			}

			opts := bpfdump.DumpOptions{
				Exclude:          []string{"nat_ct", "flow_stats", "nocp_map"},
				MaxEntriesPerMap: 10000,
			}

			metas, err := bpfdump.DumpAll(ctx, eng.BpfObjects, opts, tw)
			if err != nil {
				logger.EllaLog.Error("supportbundle: bpf dump failed", zap.Error(err))
				return bpfdump.CollectionStatus(metas), err
			}

			logger.EllaLog.Info("supportbundle: bpf dump completed")

			return bpfdump.CollectionStatus(metas), nil
		}

		upf.RegisterMetrics(eng.TrafficClasses(), eng.Radios())
		countedRadios = eng.Radios().All
	}

	if pool != nil {
		listUPFs = pool.list
		upfAdmission = pool.admission
		inviteUPF = pool.inviter(upfCore.Pin, cfg.UPFLink.Allowed)
		smfInstance.SetUPF(pool)

		var lc net.ListenConfig

		ln, err := lc.Listen(ctx, "tcp", cfg.UPFLink.Listen)
		if err != nil {
			return fmt.Errorf("upf-link listener: %w", err)
		}

		linkCtx, stopLink := context.WithCancel(ctx)
		defer stopLink()

		wg.Go(func() {
			if err := upflink.ServeEnrollment(linkCtx, ln, upfCore.EnrollmentTLS(), pool); err != nil && linkCtx.Err() == nil {
				logger.EllaLog.Error("UPF enrollment listener stopped", zap.Error(err))
			}
		})
		wg.Go(func() { pool.watchWorkers(linkCtx, upflink.NewSupervisor(linkCtx, pool.connect), 30*time.Second) })
	}

	smf.RegisterMetrics(smfInstance)
	bgpReconciler.Start()
	prometheus.MustRegister(radioInfoCollector(knownRadios(cp.amf, cp.mme, countedRadios)))
	metrics.RegisterRadioSeries(knownRadioIDs(cp.amf, cp.mme))

	ausfStore, amfInstance, mmeInstance := cp.ausfStore, cp.amf, cp.mme

	cp.start(ctx, &wg)

	metrics.RegisterMetrics()
	metrics.RegisterRadioGauges(amfInstance.CountRadios, amfInstance.CountRegisteredSubscribersByRoaming, mmeInstance.CountRadios, mmeInstance.CountRegisteredSubscribersByRoaming)
	metrics.RegisterRadioEventDrops(bufferedWriter.Dropped)

	lmfInstance := lmf.New(amfInstance, mmeInstance, dbInstance)
	lmfInstance.Start(ctx)

	diameterNode := diameternode.New(diameterNodeSource(dbInstance), diameterPeersSource(dbInstance), diameternode.ListenConfig{
		Name:    cfg.Interfaces.Diameter.Name,
		Address: cfg.Interfaces.Diameter.Address,
		Port:    cfg.Interfaces.Diameter.Port,
	}, logger.DiameterLog)
	diameterNode.SetIMSPeersSource(imsPeersSource(dbInstance))
	diameternode.RegisterMetrics(diameterNode)
	smsf.RegisterMetrics()

	mmeInstance.HPLMN = roaming.NewS6a(func() roaming.DiameterNode {
		if node := diameterNode.Node(); node != nil {
			return node
		}

		return nil
	})
	mmeInstance.RegisterHPLMNHandlers(diameterNode)

	smsfInstance := smsf.New(dbInstance, &diameterDirectory{db: dbInstance, node: diameterNode}, smsf.PeersOver(diameterNode), newSMSTransport(amfInstance, mmeInstance), logger.SmsfLog, smsf.DefaultTimers())
	smsfInstance.Register(diameterNode)
	amfInstance.SMS = smsfInstance
	mmeInstance.SMS = smsfInstance

	hssInstance := hss.New(&hssDBAdapter{db: dbInstance, subscriptions: subscriptions}, hssCredentials{ims: udm.NewIMSCredentials(ausfStore)}, diameterNode, hssSMS{smsf: smsfInstance}, logger.HssLog)
	hssInstance.RegisterMetrics(prometheus.DefaultRegisterer)
	hssInstance.Register(diameterNode)

	amfInstance.IMSVoice = imsVoiceSetting{db: dbInstance}
	mmeInstance.IMSVoice = imsVoiceSetting{db: dbInstance}
	amfInstance.Emergency = dbInstance
	mmeInstance.Emergency = dbInstance
	pcfInstance.SetIdentities(emergencyIdentities{db: dbInstance, amf: amfInstance, mme: mmeInstance})

	pcfInstance.Attach(diameterNode, &rxOwners{db: dbInstance, directory: &diameterDirectory{db: dbInstance, node: diameterNode}, port: diameterPort(cfg)})

	diameterWakeup, stopDiameterWakeup := dbInstance.Changefeed().Wakeup(db.TopicSMSSettings, db.TopicIMSSettings, db.TopicClusterMembers, db.TopicOperatorIdentity, db.TopicRoaming)

	wg.Go(func() {
		defer stopDiameterWakeup()

		diameterNode.Run(ctx, diameterWakeup)
	})

	seppManager := newSEPP(dbInstance, cfg.Interfaces.N32)
	metrics.RegisterRoamingPartnerGauge(seppManager.ConnectedPartners, connectedS6aPartners(dbInstance, diameterNode))
	cp.vsmf.SetN32(seppManager)
	seppManager.SetCallbacks(seppCallbacks{amf: wireAMFRoaming(amfInstance, seppManager), smf: cp.vsmf})

	wg.Go(func() {
		runSEPP(ctx, dbInstance, seppManager)
	})

	smsGrantsWakeup, stopSMSGrantsWakeup := dbInstance.Changefeed().Wakeup(db.TopicSMSSettings, db.TopicSessionReconcile)

	wg.Go(func() {
		defer stopSMSGrantsWakeup()

		for {
			select {
			case <-ctx.Done():
				return
			case <-smsGrantsWakeup:
				amfInstance.ReevaluateSMS(ctx)
				mmeInstance.ReevaluateSMS(ctx)
			}
		}
	})

	lmfAMF := &lmfBridge{amf: amfInstance, mme: mmeInstance, lmf: lmfInstance}
	lmfInstance.SetLPPHandler(lmfAMF)
	amfInstance.LPPHandler = lmfAMF
	mmeInstance.LPPHandler = &mmeLPPUplink{lmf: lmfInstance}

	// Session reconciler: watches the session_reconcile changefeed topic
	// and reconciles every local session, 5G and EPS, against the current DB
	// policy. Triggered by profile, subscriber, and policy writes.
	changefeed := dbInstance.Changefeed()
	sessionFeed := changefeed.Track(db.TopicSessionReconcile)
	sessionReconciler := reconciler.New(sessionFeed, smfInstance.Reconcile, mmeInstance.ReconcileUEAMBR, amfInstance.ReconcileUEAMBR)
	sessionReconciler.Start()

	changefeed.Arm()

	go func() {
		<-ctx.Done()
		changefeed.Disarm()
		sessionFeed.Stop()
	}()

	// --- Phase B: upgrade the API server to serve all routes once the
	// replicated initial settings are visible on this node. ---
	logger.EllaLog.Info("Waiting for initial settings before serving the full API")

	if err := dbInstance.WaitForFSMCatchUp(ctx); err != nil {
		return fmt.Errorf("couldn't wait for the state machine to catch up: %w", err)
	}

	if err := dbInstance.WaitForStandaloneSchema(ctx); err != nil {
		return fmt.Errorf("couldn't wait for schema migrations: %w", err)
	}

	if err := dbInstance.WaitForInitialization(ctx, 0); err != nil {
		return fmt.Errorf("couldn't wait for initial settings: %w", err)
	}

	imsProfiles := newIMSProfileNotifier(dbInstance, hssInstance)
	go imsProfiles.run(ctx)

	drainWakeup, stopDrainWakeup := dbInstance.Changefeed().Wakeup(db.TopicClusterMembers)
	defer stopDrainWakeup()

	drainReconciler := drain.New(dbInstance, bgpService, drainWakeup, mmeInstance, amfInstance)
	drainReconciler.Start()

	defer drainReconciler.Stop()

	sctpServer := newNGAPServer(amfInstance)

	interfaceName := ""
	if cfg.Interfaces.N2.Name != "" {
		interfaceName = cfg.Interfaces.N2.Name
	}

	ngapListener, err := sctplisten.Listen(ctx, logger.AmfLog, cfg.Interfaces.N2.Address, cfg.Interfaces.N2.Port, interfaceName)
	if err != nil {
		return fmt.Errorf("couldn't start AMF: %w", err)
	}

	sctpServer.Serve(ctx, ngapListener)

	// 4G S1-MME control plane. The composition root owns the SCTP listener and
	// routes decoded PDUs into the S1AP transport layer (mirrors the AMF/NGAP
	// wiring above). Bind the RAN-facing interface (same address as N2).
	mmeServer := newS1APServer(mmeInstance)

	s1apListener, err := sctplisten.Listen(ctx, logger.MmeLog, cfg.Interfaces.N2.Address, cfg.Interfaces.N2.S1APPort, interfaceName)
	if err != nil {
		return fmt.Errorf("couldn't start MME: %w", err)
	}

	mmeServer.Serve(ctx, s1apListener)

	if err := apiServer.Upgrade(ctx, api.UpgradeConfig{
		DB:                  dbInstance,
		Sessions:            smfInstance,
		AMF:                 amfInstance,
		MME:                 mmeInstance,
		HSS:                 hssInstance,
		IMSProfiles:         imsProfiles,
		BGP:                 bgpService,
		LMF:                 lmfInstance,
		Diameter:            diameterNode,
		SEPP:                seppManager,
		EmbedFS:             rc.EmbedFS,
		RegisterExtraRoutes: rc.RegisterExtraRoutes,
		ClusterListener:     clusterLn,
		DatapathAttachMode:  upfInstance.DatapathAttachMode,
		UPFs:                listUPFs,
		UPFAdmission:        upfAdmission,
		InviteUPF:           inviteUPF,
	}); err != nil {
		return fmt.Errorf("couldn't upgrade API: %w", err)
	}

	supportbundle.AMFDumper = func(ctx context.Context) (any, error) {
		return amfInstance.ExportUEs(ctx)
	}

	supportbundle.MMEDumper = func(ctx context.Context) (any, error) {
		return mmeInstance.ExportUEs(ctx)
	}

	smfInstance.StartUsageCollection()

	wg.Go(func() {
		smfInstance.RunStaleLeaseReleaser(ctx, &smfOwnedLeases{db: dbInstance}, smf.StaleLeaseReleaseInterval)
	})

	defer func() {
		// Each shutdown step gets its own timeout so that a slow step
		// does not starve subsequent ones.
		stepTimeout := 5 * time.Second

		stepWithin := func(name string, timeout time.Duration, fn func(context.Context)) {
			logger.EllaLog.Info(name)

			stepCtx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()

			fn(stepCtx)
		}

		step := func(name string, fn func(context.Context)) {
			stepWithin(name, stepTimeout, fn)
		}

		// 0. Transfer leadership (HA only) so the cluster can continue
		//    serving writes while this node tears down.
		if dbInstance.ClusterEnabled() && dbInstance.IsLeader() {
			logger.EllaLog.Info("Transferring Raft leadership before shutdown")

			switch err := dbInstance.LeadershipTransfer(); {
			case err == nil:
				logger.EllaLog.Info("Leadership transferred successfully")
			case errors.Is(err, db.ErrNoTransferTarget):
				logger.EllaLog.Info("No peer is eligible to take over leadership; shutting down without transferring")
			default:
				logger.EllaLog.Warn("Leadership transfer failed", zap.Error(err))
			}
		}

		// 1. Stop accepting new HTTP requests.
		step("Shutting down API server", func(stepCtx context.Context) {
			if err := apiServer.Shutdown(stepCtx); err != nil {
				logger.EllaLog.Warn("API server shutdown error", zap.Error(err))
			}
		})

		step("Stopping deferred location requests", func(stepCtx context.Context) {
			lmfInstance.Stop(stepCtx)
		})

		// 1b. Stop the session reconciler so no more reconcile calls land
		// on a shutting-down SMF, gNB or eNB.
		logger.EllaLog.Info("Shutting down session reconciler")
		sessionReconciler.Stop()

		handoverDrainTimeout := max(amfInstance.HandoverGuardTimeout(), mmeInstance.HandoverGuardTimeout()) + stepTimeout

		stepWithin("Draining inter-system handovers", handoverDrainTimeout, func(stepCtx context.Context) {
			var draining sync.WaitGroup

			draining.Go(func() {
				if err := amfInstance.AwaitHandoversToEPS(stepCtx); err != nil {
					logger.EllaLog.Warn("Handovers to EPS did not drain", zap.Error(err))
				}
			})

			draining.Go(func() {
				if err := mmeInstance.AwaitHandoversToFiveGS(stepCtx); err != nil {
					logger.EllaLog.Warn("Handovers to 5GS did not drain", zap.Error(err))
				}
			})

			draining.Wait()
		})

		// 2. Cancel all AMF UE timers immediately so paging and other
		//    retransmissions stop firing during teardown.
		step("Cancelling AMF timers", func(stepCtx context.Context) {
			amfInstance.StopAllTimers(stepCtx)
		})

		// 3. Notify RANs and close SCTP connections.
		step("Shutting down AMF", func(stepCtx context.Context) {
			closeAMF(stepCtx, amfInstance, sctpServer)
		})

		// 3b. Shut down the 4G S1-MME server.
		step("Shutting down MME", func(stepCtx context.Context) {
			mmeServer.Shutdown(stepCtx)
		})

		// 4. Stop everything that writes into the BGP speaker: the N6
		// address watcher and the lease reconciler.
		logger.EllaLog.Info("Shutting down N6 address watcher")
		stopN6Watch()
		<-n6WatchDone

		logger.EllaLog.Info("Shutting down BGP reconciler")
		bgpReconciler.Stop()

		logger.EllaLog.Info("Shutting down BGP")

		if err := bgpService.Stop(); err != nil {
			logger.EllaLog.Error("BGP service shutdown error", zap.Error(err))
		}

		// 4c. Stop the UPF settings reconciler before closing the UPF, so no
		// ReloadNAT/ReloadFlowAccounting runs against closed BPF objects/links.
		logger.EllaLog.Info("Shutting down UPF settings reconciler")

		if upfReconciler != nil {
			upfReconciler.Stop()
		}

		step("Stopping the datapath", func(context.Context) {
			if upfInstance == nil {
				return
			}

			if err := upfInstance.StopDatapath(); err != nil {
				logger.EllaLog.Warn("Datapath did not stop cleanly", zap.Error(err))
			}
		})

		step("Collecting final subscriber usage", func(stepCtx context.Context) {
			smfInstance.StopUsageCollection(stepCtx)
		})

		// 5. Stop UPF — this flushes remaining flow reports to SMF.
		step("Shutting down UPF", func(stepCtx context.Context) {
			if upfInstance != nil {
				upfInstance.Close(stepCtx)
			}
		})

		// 6. Drain the buffered writer so queued events (including the
		//    flow reports just flushed by the UPF) are persisted to DB.
		step("Flushing buffered writer", func(stepCtx context.Context) {
			bufferedWriter.Stop(stepCtx)
		})

		// 7. Wait for background goroutines (data retention, session
		//    cleanup, AUSF) which were already signalled via ctx.Done().
		logger.EllaLog.Info("Waiting for background goroutines")
		wg.Wait()

		// 8. Close the database now that all writers have drained.
		logger.EllaLog.Info("Closing database")

		if err := dbInstance.Close(); err != nil {
			logger.EllaLog.Error("couldn't close database", zap.Error(err))
		}

		// 9. Flush the OpenTelemetry tracer.
		if tp != nil {
			step("Shutting down tracer", func(stepCtx context.Context) {
				if err := tp.Shutdown(stepCtx); err != nil {
					logger.EllaLog.Warn("could not shutdown tracer", zap.Error(err))
				}
			})
		}

		if err := logger.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "could not flush logs: %v\n", err)
		}
	}()

	<-ctx.Done()
	logger.EllaLog.Info("Shutdown signal received, exiting.")

	return removalCause(ctx)
}

func removalCause(ctx context.Context) error {
	if errors.Is(context.Cause(ctx), ellaraft.ErrRemoved) {
		return ellaraft.ErrRemoved
	}

	return nil
}

func closeAMF(ctx context.Context, amfInstance *amf.AMF, srv *amfsctp.Server) {
	// Use a short dedicated timeout for the DB query so it doesn't
	// consume the caller's full shutdown budget.
	queryCtx, queryCancel := context.WithTimeout(ctx, 2*time.Second)
	operatorInfo, err := amfInstance.OperatorInfo(queryCtx)

	queryCancel()

	if err != nil {
		logger.AmfLog.Error("Could not get operator info", zap.Error(err))
	} else {
		pkt, buildErr := amf.BuildAMFStatusIndication(operatorInfo.Guami)
		if buildErr != nil {
			logger.AmfLog.Error("failed to build AMF Status Indication", zap.Error(buildErr))
		} else {
			for _, ran := range amfInstance.SetupCompleteRadios() {
				ran.SendToRadio(ctx, amf.NGAPProcedureAMFStatusIndication, pkt)
			}
		}
	}

	srv.Shutdown(ctx)

	logger.AmfLog.Info("AMF terminated")
}

type nasAdapter struct {
	amf *amf.AMF
}

func (n *nasAdapter) HandleNAS(ctx context.Context, ue *amf.UeConn, nasPdu []byte) {
	nas.HandleNAS(ctx, n.amf, ue, nasPdu)
}

// mmeNASAdapter injects the 4G EMM/ESM NAS layer (internal/mme/nas) into the MME
// kernel so its S1AP layer dispatches uplink NAS without the kernel importing nas.
type mmeNASAdapter struct {
	mme *mme.MME
}

func (a *mmeNASAdapter) HandleNAS(ctx context.Context, conn *mme.UeConn, pdu []byte) {
	mmenas.HandleNAS(ctx, a.mme, conn, pdu)
}

func (a *mmeNASAdapter) HandleServiceRequest(ctx context.Context, conn mme.S1APWriter, msg *s1ap.InitialUEMessage) {
	mmenas.HandleServiceRequest(ctx, a.mme, conn, msg)
}

// lmfBridge implements both amf.LPPHandler and lmf.LPPHandler, enabling bidirectional
// LPP transport between AMF and LMF. The AMF uses it to forward UL NAS payloads
// containing LPP to the LMF; the LMF uses it to send LPP responses down to the UE
// via the NAS stack of the core serving it.
//
// The bridge holds direct pointers to both AMF and LMF, while both components hold
// interface references to the bridge (amf.LPPHandler and lmf.LPPHandler). This creates
// a cyclic reference graph, but it is safe: all structs live for process lifetime,
// Go's GC handles reference cycles, and the interface direction prevents true
// circular dependencies (neither AMF nor LMF calls back into the bridge from their
// constructors).
type lmfBridge struct {
	amf *amf.AMF
	mme *mme.MME
	lmf *lmf.LMF
}

func (b *lmfBridge) ForwardLPP(ctx context.Context, supi etsi.SUPI, correlationID, lppData []byte) error {
	return lmf.ForwardLPPToLMF(b.lmf, ctx, lmf.CoreAMF, supi, correlationID, lppData)
}

type mmeLPPUplink struct {
	lmf *lmf.LMF
}

func (u *mmeLPPUplink) ForwardLPP(ctx context.Context, supi etsi.SUPI, correlationID, lppData []byte) error {
	return lmf.ForwardLPPToLMF(u.lmf, ctx, lmf.CoreMME, supi, correlationID, lppData)
}

func (b *lmfBridge) ForwardLPPToUE(ctx context.Context, core lmf.Core, supi string, correlationID, lppData []byte) error {
	supiEtsi, err := etsi.NewSUPIFromPrefixed(supi)
	if err != nil {
		return fmt.Errorf("invalid SUPI %q: %w", supi, err)
	}

	if core == lmf.CoreMME {
		if err := b.mme.TransferLPPMsg(ctx, supiEtsi, correlationID, lppData); err != nil {
			return fmt.Errorf("transfer LPP to UE: %w", err)
		}

		return nil
	}

	if err := b.amf.TransferN1LPPMsg(ctx, supiEtsi, correlationID, lppData); err != nil {
		return fmt.Errorf("transfer LPP to UE: %w", err)
	}

	return nil
}

// ausfDBAdapter adapts *db.Database to the ausf.SubscriberStore interface.
type ausfDBAdapter struct {
	db *db.Database
}

func (a *ausfDBAdapter) AdvanceSequenceNumber(ctx context.Context, imsi, resyncAuts, resyncRand string) (*udm.AdvancedCredentials, error) {
	creds, err := a.db.AdvanceSubscriberSQN(ctx, imsi, resyncAuts, resyncRand)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, fmt.Errorf("%w: %w", udm.ErrSubscriberUnknown, err)
		}

		return nil, err
	}

	return &udm.AdvancedCredentials{
		PermanentKey:   creds.PermanentKey,
		Opc:            creds.Opc,
		SequenceNumber: creds.SequenceNumber,
	}, nil
}

func (a *ausfDBAdapter) AdvanceIMSSequenceNumber(ctx context.Context, imsi, resyncAuts, resyncRand string) (*udm.AdvancedCredentials, error) {
	creds, err := a.db.AdvanceSubscriberIMSSQN(ctx, imsi, resyncAuts, resyncRand)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, fmt.Errorf("%w: %w", udm.ErrSubscriberUnknown, err)
		}

		return nil, err
	}

	return &udm.AdvancedCredentials{
		PermanentKey:   creds.PermanentKey,
		Opc:            creds.Opc,
		SequenceNumber: creds.SequenceNumber,
	}, nil
}

type hssDBAdapter struct {
	db            *db.Database
	subscriptions *udm.Subscriptions
}

func (a *hssDBAdapter) IMSHomeDomains(ctx context.Context) (hss.HomeDomains, error) {
	domains, err := a.db.GetIMSHomeDomains(ctx)
	if err != nil {
		return hss.HomeDomains{}, err
	}

	return hss.HomeDomains{Primary: domains.Primary, Derived: domains.Derived}, nil
}

func (a *hssDBAdapter) CountRegistered(ctx context.Context) (int, error) {
	return a.db.CountIMSRegistrations(ctx, db.IMSRegistered)
}

func (a *hssDBAdapter) Subscriber(ctx context.Context, imsi string) (*hss.Subscriber, error) {
	sub, err := a.db.GetSubscriber(ctx, imsi)

	return a.hssSubscriber(ctx, sub, err)
}

func (a *hssDBAdapter) SubscriberByMSISDN(ctx context.Context, msisdn string) (*hss.Subscriber, error) {
	sub, err := a.db.GetSubscriberByMSISDN(ctx, msisdn)

	return a.hssSubscriber(ctx, sub, err)
}

func (a *hssDBAdapter) FilterCriteria(ctx context.Context, imsi string, set hss.RegistrationSet) ([]cx.InitialFilterCriteria, error) {
	dbSet, err := dbIMSRegistrationSet(set)
	if err != nil {
		return nil, err
	}

	return a.db.ListSubscriberIMSFilterCriteria(ctx, imsi, dbSet)
}

func (a *hssDBAdapter) ServiceIdentity(ctx context.Context, identity string) (*hss.ServiceIdentity, error) {
	servers, err := a.db.ListIMSApplicationServers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list IMS application servers: %w", err)
	}

	identities := make(map[string]string)

	for _, as := range servers {
		for _, p := range as.PublicServiceIdentities {
			identities[p] = as.ServerName
		}
	}

	m, ok := psi.NewMatcher(identities).Match(identity)
	if !ok {
		return nil, nil
	}

	return &hss.ServiceIdentity{ServerName: m.Owner, Wildcard: m.Wildcard}, nil
}

type hssSMS struct {
	smsf *smsf.SMSF
}

func (a hssSMS) RegisterIPSMGW(ctx context.Context, imsi string, r hss.IPSMGWRegistration) error {
	return hssSMSError(a.smsf.RegisterIPSMGW(ctx, db.IPSMGWRegistration{
		IMSI: imsi, Number: r.Number, DiameterHost: r.DiameterHost, DiameterRealm: r.DiameterRealm,
	}))
}

func (a hssSMS) DeregisterIPSMGW(ctx context.Context, imsi string) error {
	return hssSMSError(a.smsf.DeregisterIPSMGW(ctx, imsi))
}

func hssSMSError(err error) error {
	if errors.Is(err, db.ErrNotFound) {
		return fmt.Errorf("%w: %w", hss.ErrSubscriberUnknown, err)
	}

	return hssError(err)
}

func (a *hssDBAdapter) hssSubscriber(ctx context.Context, sub *db.Subscriber, err error) (*hss.Subscriber, error) {
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, fmt.Errorf("%w: %w", hss.ErrSubscriberUnknown, err)
		}

		return nil, err
	}

	sm, err := a.subscriptions.SessionManagement(ctx, sub.Imsi)
	if err != nil {
		return nil, err
	}

	serviceProfiles, err := a.db.GetProfileIMSServiceProfiles(ctx, sub.ProfileID)
	if err != nil {
		return nil, err
	}

	_, mcptt := serviceProfiles[db.IMSRegistrationSetMCPTT]

	return &hss.Subscriber{
		IMSI:           sub.Imsi,
		MSISDN:         sub.Msisdn,
		IMSDataNetwork: slices.ContainsFunc(sm.DNNs, func(c udm.DNNConfiguration) bool { return c.IMS }),
		MCPTT:          mcptt,
	}, nil
}

func (a *hssDBAdapter) Registration(ctx context.Context, imsi string) (*hss.Registration, error) {
	reg, err := a.db.GetIMSRegistration(ctx, imsi)
	if err != nil {
		return nil, err
	}

	return hssRegistration(reg)
}

func (a *hssDBAdapter) CompareAndSwapRegistration(ctx context.Context, imsi string, expected, next *hss.Registration) (*hss.Registration, bool, error) {
	dbExpected, err := dbIMSRegistration(imsi, expected)
	if err != nil {
		return nil, false, err
	}

	dbNext, err := dbIMSRegistration(imsi, next)
	if err != nil {
		return nil, false, err
	}

	current, swapped, err := a.db.CompareAndSwapIMSRegistration(ctx, imsi, dbExpected, dbNext)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, false, fmt.Errorf("%w: %w", hss.ErrSubscriberUnknown, err)
		}

		return nil, false, hssError(err)
	}

	reg, err := hssRegistration(current)
	if err != nil {
		return nil, false, err
	}

	return reg, swapped, nil
}

type hssCredentials struct {
	ims *udm.IMSCredentials
}

func (c hssCredentials) GenerateIMSVector(ctx context.Context, imsi string, resync *udm.IMSResync) (*udm.IMSAV, error) {
	av, err := c.ims.GenerateIMSVector(ctx, imsi, resync)

	return av, hssError(err)
}

func hssError(err error) error {
	if db.IsUnavailable(err) {
		return fmt.Errorf("%w: %w", hss.ErrUnavailable, err)
	}

	return err
}

var imsRegistrationStates = []struct {
	hss hss.State
	db  db.IMSRegistrationState
}{
	{hss.NotRegistered, db.IMSNotRegistered},
	{hss.Registered, db.IMSRegistered},
	{hss.Unregistered, db.IMSUnregistered},
}

func hssState(state db.IMSRegistrationState) (hss.State, error) {
	for _, s := range imsRegistrationStates {
		if s.db == state {
			return s.hss, nil
		}
	}

	return 0, fmt.Errorf("unknown stored IMS registration state %d", state)
}

func dbIMSState(state hss.State) (db.IMSRegistrationState, error) {
	for _, s := range imsRegistrationStates {
		if s.hss == state {
			return s.db, nil
		}
	}

	return 0, fmt.Errorf("unknown IMS registration state %d", state)
}

var imsRegistrationSets = []struct {
	hss hss.RegistrationSet
	db  db.IMSRegistrationSet
}{
	{hss.MMTel, db.IMSRegistrationSetMMTel},
	{hss.MCPTT, db.IMSRegistrationSetMCPTT},
}

func hssRegistrationSet(set db.IMSRegistrationSet) (hss.RegistrationSet, error) {
	for _, s := range imsRegistrationSets {
		if s.db == set {
			return s.hss, nil
		}
	}

	return "", fmt.Errorf("unknown stored IMS registration set %q", set)
}

func dbIMSRegistrationSet(set hss.RegistrationSet) (db.IMSRegistrationSet, error) {
	for _, s := range imsRegistrationSets {
		if s.hss == set {
			return s.db, nil
		}
	}

	return "", fmt.Errorf("unknown IMS registration set %q", set)
}

func hssRegistration(reg *db.IMSRegistration) (*hss.Registration, error) {
	if reg == nil {
		return nil, nil
	}

	out := &hss.Registration{
		ServerName:      reg.ServerName,
		OriginHost:      reg.OriginHost,
		OriginRealm:     reg.OriginRealm,
		PrivateIdentity: reg.PrivateIdentity,
		Sets:            make(map[hss.RegistrationSet]hss.SetRegistration, len(reg.Sets)),
	}

	for dbSet, s := range reg.Sets {
		set, err := hssRegistrationSet(dbSet)
		if err != nil {
			return nil, err
		}

		state, err := hssState(s.State)
		if err != nil {
			return nil, err
		}

		out.Sets[set] = hss.SetRegistration{
			State:           state,
			AuthPending:     s.AuthPending,
			DefaultIdentity: s.DefaultIdentity,
			ProfileDigest:   s.ProfileDigest,
			Emergency:       s.Emergency,
		}
	}

	return out, nil
}

func dbIMSRegistration(imsi string, reg *hss.Registration) (*db.IMSRegistration, error) {
	if reg == nil {
		return nil, nil
	}

	out := &db.IMSRegistration{
		IMSI:            imsi,
		ServerName:      reg.ServerName,
		OriginHost:      reg.OriginHost,
		OriginRealm:     reg.OriginRealm,
		PrivateIdentity: reg.PrivateIdentity,
		Sets:            make(map[db.IMSRegistrationSet]db.IMSSetRegistration, len(reg.Sets)),
	}

	for set, s := range reg.Sets {
		dbSet, err := dbIMSRegistrationSet(set)
		if err != nil {
			return nil, err
		}

		state, err := dbIMSState(s.State)
		if err != nil {
			return nil, err
		}

		out.Sets[dbSet] = db.IMSSetRegistration{
			State:           state,
			AuthPending:     s.AuthPending,
			DefaultIdentity: s.DefaultIdentity,
			ProfileDigest:   s.ProfileDigest,
			Emergency:       s.Emergency,
		}
	}

	return out, nil
}

// bgpImportPrefixAdapter adapts *db.Database to the bgp.ImportPrefixStore interface.
type bgpImportPrefixAdapter struct {
	db *db.Database
}

func (a *bgpImportPrefixAdapter) ListImportPrefixes(ctx context.Context, peerID int) ([]bgp.ImportPrefixEntry, error) {
	dbPrefixes, err := a.db.ListImportPrefixesByPeer(ctx, peerID)
	if err != nil {
		return nil, err
	}

	entries := make([]bgp.ImportPrefixEntry, len(dbPrefixes))
	for i, p := range dbPrefixes {
		entries[i] = bgp.ImportPrefixEntry{
			Prefix:    p.Prefix,
			MaxLength: p.MaxLength,
		}
	}

	return entries, nil
}

// bgpLeaseStoreAdapter adapts *db.Database to the bgp.LeaseStore
// interface the reconciler consumes. Keeps the bgp package decoupled
// from the full db surface.
type bgpLeaseStoreAdapter struct {
	db   *db.Database
	pool *upfPool
}

func (a *bgpLeaseStoreAdapter) ListActiveLeasesByNode(ctx context.Context, nodeID string) ([]bgp.Lease, error) {
	dbLeases, err := a.db.ListActiveLeasesByNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}

	if len(dbLeases) == 0 {
		return []bgp.Lease{}, nil
	}

	framedRows, err := a.db.ListAllFramedRoutes(ctx)
	if err != nil {
		return nil, err
	}

	withheld, err := a.db.WithheldLeaseOwners(ctx, nodeID)
	if err != nil {
		return nil, err
	}

	if withheld == nil {
		forwarding, err := a.db.ListSliceDataNetworkForwarding(ctx)
		if err != nil {
			return nil, err
		}

		withheld = withheldByDataNetwork(dbLeases, withheldOnEverySlice(forwarding))
	}

	leases := bgpLeases(routableLeases(dbLeases, withheld), framedRows)

	if a.pool != nil {
		hops := a.pool.nextHops()

		routed := leases[:0]
		for _, l := range leases {
			l.NextHop = hops[l.Address]
			if l.NextHop.IsValid() {
				routed = append(routed, l)
			}
		}

		leases = routed
	}

	return leases, nil
}

func withheldByDataNetwork(leases []db.IPLease, byDataNetwork map[string]db.LeaseWithholding) map[string]db.LeaseWithholding {
	out := make(map[string]db.LeaseWithholding, len(leases))

	for _, l := range leases {
		out[leaseOwnerKey(l)] = byDataNetwork[l.PoolID]
	}

	return out
}

func leaseOwnerKey(l db.IPLease) string {
	return l.IMSI + "/" + l.PoolID
}

func withheldOnEverySlice(forwarding []db.SliceDataNetworkForwarding) map[string]db.LeaseWithholding {
	out := make(map[string]db.LeaseWithholding, len(forwarding))
	seen := make(map[string]bool, len(forwarding))

	for _, f := range forwarding {
		offDefault := f.NetworkInstance != "" && f.NetworkInstance != models.DefaultNetworkInstanceName
		pair := db.LeaseWithholding{IPv4: (f.NAT && !f.IMS) || offDefault, IPv6: offDefault}

		if seen[f.DataNetworkID] {
			current := out[f.DataNetworkID]
			pair.IPv4 = pair.IPv4 && current.IPv4
			pair.IPv6 = pair.IPv6 && current.IPv6
		}

		seen[f.DataNetworkID] = true
		out[f.DataNetworkID] = pair
	}

	return out
}

func routableLeases(leases []db.IPLease, withheld map[string]db.LeaseWithholding) []db.IPLease {
	routable := make([]db.IPLease, 0, len(leases))

	for _, l := range leases {
		w := withheld[leaseOwnerKey(l)]

		blocked := w.IPv4
		if l.Address().Is6() {
			blocked = w.IPv6
		}

		if !blocked {
			routable = append(routable, l)
		}
	}

	return routable
}

type framedRouteOwner struct {
	imsi          string
	dataNetworkID string
}

func bgpLeases(dbLeases []db.IPLease, framedRows []db.SubscriberFramedRoute) []bgp.Lease {
	framedByOwner := make(map[framedRouteOwner][]netip.Prefix)

	for i := range framedRows {
		p, err := netip.ParsePrefix(framedRows[i].Prefix)
		if err != nil {
			continue
		}

		owner := framedRouteOwner{imsi: framedRows[i].Imsi, dataNetworkID: framedRows[i].DataNetworkID}
		framedByOwner[owner] = append(framedByOwner[owner], p)
	}

	out := make([]bgp.Lease, 0, len(dbLeases))

	for _, l := range dbLeases {
		addr := l.Address()
		if !addr.IsValid() {
			continue
		}

		// The lease's poolID is the data network ID, so the subscriber's framed
		// routes on that data network advertise from this anchor node (§6.4).
		owned := framedByOwner[framedRouteOwner{imsi: l.IMSI, dataNetworkID: l.PoolID}]

		// Same family only: the UPF installs a framed route only for a same-family
		// session, so advertising the other family would blackhole it.
		framed := make([]netip.Prefix, 0, len(owned))

		for _, p := range owned {
			if p.Addr().Is4() == addr.Is4() {
				framed = append(framed, p)
			}
		}

		out = append(out, bgp.Lease{Address: addr, IMSI: l.IMSI, FramedRoutes: framed})
	}

	return out
}

func resolveN3Addresses(n3Interface config.N3Interface) (n3IPv4, n3IPv6 netip.Addr) {
	if n3Interface.AddressExplicit && n3Interface.Address != "" {
		addr, err := netip.ParseAddr(n3Interface.Address)
		if err != nil {
			return netip.Addr{}, netip.Addr{}
		}

		if addr.Is4() {
			return addr, netip.Addr{}
		}

		return netip.Addr{}, addr
	}

	ips, err := getInterfaceIPs(n3Interface.Name)
	if err != nil {
		return netip.Addr{}, netip.Addr{}
	}

	for _, ipStr := range ips {
		addr, err := netip.ParseAddr(ipStr)
		if err != nil {
			continue
		}

		if addr.Is4() && !n3IPv4.IsValid() {
			n3IPv4 = addr
		} else if addr.Is6() && !n3IPv6.IsValid() {
			n3IPv6 = addr
		}
	}

	return n3IPv4, n3IPv6
}

// collectUEPools returns the UE IP pool CIDRs from all data networks.
func collectUEPools(ctx context.Context, dbInstance *db.Database) []netip.Prefix {
	dataNetworks, err := dbInstance.ListAllDataNetworks(ctx)
	if err != nil {
		logger.EllaLog.Warn("failed to list data networks for BGP filter", zap.Error(err))

		return nil
	}

	var pools []netip.Prefix

	for _, dn := range dataNetworks {
		if prefix, err := netip.ParsePrefix(dn.IPv4Pool); err == nil {
			pools = append(pools, prefix)
		}

		if dn.IPv6Pool != "" {
			if prefix, err := netip.ParsePrefix(dn.IPv6Pool); err == nil {
				pools = append(pools, prefix)
			}
		}
	}

	return pools
}

func sctpLogger(log *zap.Logger, name string) *slog.Logger {
	return slog.New(zapslog.NewHandler(log.Core(),
		zapslog.WithName(name),
		zapslog.WithCaller(true),
		zapslog.AddStacktraceAt(slog.LevelError+1),
	))
}

func diameterPeersSource(dbInstance *db.Database) diameternode.PeersSource {
	return func(ctx context.Context) ([]diameternode.PeerConfig, error) {
		smscs, err := dbInstance.ListSMSCs(ctx)
		if err != nil {
			return nil, err
		}

		var peers []diameternode.PeerConfig

		for _, smsc := range smscs {
			nodes, err := smsf.SMSCPeers(smsc)
			if err != nil {
				return nil, err
			}

			peers = append(peers, nodes...)
		}

		roamingPeers, err := dbInstance.ListRoamingDiameterPeers(ctx)
		if err != nil {
			return nil, err
		}

		partners, err := dbInstance.ListRoamingPartners(ctx)
		if err != nil {
			return nil, err
		}

		roamingConfigs, err := roaming.DiameterPeers(roamingPeers, partners)
		if err != nil {
			return nil, err
		}

		return append(peers, roamingConfigs...), nil
	}
}

type imsVoiceSetting struct {
	db *db.Database
}

func (s imsVoiceSetting) AdvertiseIMSVoice(ctx context.Context) (bool, error) {
	settings, err := s.db.GetIMSSettings(ctx)
	if err != nil {
		return false, err
	}

	return settings.AdvertiseVoice, nil
}

func imsPeersSource(dbInstance *db.Database) diameternode.IMSPeersSource {
	return func(ctx context.Context) (diameternode.IMSPeerPolicy, error) {
		settings, err := dbInstance.GetIMSSettings(ctx)
		if err != nil {
			return diameternode.IMSPeerPolicy{}, err
		}

		peers, err := dbInstance.ListIMSPeers(ctx)
		if err != nil {
			return diameternode.IMSPeerPolicy{}, err
		}

		policy := diameternode.IMSPeerPolicy{Restrict: settings.RestrictPeers, Peers: make([]diameternode.IMSPeer, 0, len(peers))}
		for _, p := range peers {
			policy.Peers = append(policy.Peers, p.Rule())
		}

		return policy, nil
	}
}

func diameterNodeSource(dbInstance *db.Database) diameternode.NodeSource {
	return func(ctx context.Context) (diameternode.NodeSettings, error) {
		if dbInstance.ClusterEnabled() && !dbInstance.IsRaftConfigurationMember(dbInstance.RaftID()) {
			return diameternode.NodeSettings{}, diameternode.ErrNotClusterMember
		}

		pointer := dbInstance.AMFPointer()
		if pointer < 1 {
			return diameternode.NodeSettings{}, errors.New("this node has no AMF Pointer yet; the leader allocates it into cluster_members on join")
		}

		op, err := dbInstance.GetOperator(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			return diameternode.NodeSettings{}, diameternode.ErrNoOperator
		}

		if err != nil {
			return diameternode.NodeSettings{}, fmt.Errorf("get operator: %w", err)
		}

		ims, err := dbInstance.GetIMSSettings(ctx)
		if err != nil {
			return diameternode.NodeSettings{}, fmt.Errorf("get IMS settings: %w", err)
		}

		settings := diameterNodeSettings(op, pointer)
		settings.HomeDomain = ims.HomeDomain

		return settings, nil
	}
}

func diameterNodeSettings(op *db.Operator, pointer int) diameternode.NodeSettings {
	return diameternode.NodeSettingsOf(op.Mcc, op.Mnc, op.GUAMIRegionID(), uint16(op.AmfSetID), uint8(pointer)) // #nosec G115 -- AMF Set ID bounded to 10 bits by the operator API, pointer to [1, 63]
}

type rxOwners struct {
	db        *db.Database
	directory *diameterDirectory
	port      uint16
}

func (o *rxOwners) Owner(ctx context.Context, ue netip.Addr) (pcf.Owner, error) {
	lease, err := o.imsLease(ctx, ue)
	if err != nil {
		return pcf.Owner{}, err
	}

	if lease.NodeID == o.db.RaftID() {
		return pcf.Owner{Local: true}, nil
	}

	identity, err := o.directory.Identity(ctx, lease.NodeID)
	if errors.Is(err, smsf.ErrNotClusterMember) {
		return pcf.Owner{}, pcf.ErrNoOwner
	}

	if err != nil {
		return pcf.Owner{}, err
	}

	return pcf.Owner{URI: diameter.URI{Host: identity.Host, Port: o.port, Transport: diameter.TransportSCTP}}, nil
}

func (o *rxOwners) imsLease(ctx context.Context, ue netip.Addr) (*db.IPLease, error) {
	dns, err := o.db.ListAllDataNetworks(ctx)
	if err != nil {
		return nil, fmt.Errorf("list data networks: %w", err)
	}

	for _, dn := range dns {
		if !dn.IMS {
			continue
		}

		lease, err := o.db.GetActiveLeaseByAddress(ctx, dn.ID, ue)
		if errors.Is(err, db.ErrNotFound) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("get the lease of %s: %w", ue, err)
		}

		return lease, nil
	}

	return nil, pcf.ErrNoOwner
}

func diameterPort(cfg config.Config) uint16 {
	if p := cfg.Interfaces.Diameter.Port; p > 0 && p <= math.MaxUint16 {
		return uint16(p)
	}

	return config.DefaultDiameterPort
}

type diameterDirectory struct {
	db   *db.Database
	node *diameternode.Manager
}

func (d *diameterDirectory) Identity(ctx context.Context, nodeID string) (diameternode.Identity, error) {
	if nodeID == d.db.RaftID() {
		return d.node.Identity(ctx)
	}

	member, err := d.db.GetClusterMember(ctx, nodeID)
	if errors.Is(err, db.ErrNotFound) {
		return diameternode.Identity{}, fmt.Errorf("%w: %s", smsf.ErrNotClusterMember, nodeID)
	}

	if err != nil {
		return diameternode.Identity{}, fmt.Errorf("cluster member %s: %w", nodeID, err)
	}

	if member.AMFPointer < 1 {
		return diameternode.Identity{}, fmt.Errorf("cluster member %s has no AMF Pointer", nodeID)
	}

	op, err := d.db.GetOperator(ctx)
	if err != nil {
		return diameternode.Identity{}, fmt.Errorf("get operator: %w", err)
	}

	return diameternode.IdentityOf(diameterNodeSettings(op, member.AMFPointer))
}

func newNGAPServer(amfInstance *amf.AMF) *amfsctp.Server {
	return amfsctp.NewServer(amfsctp.Config{
		PPID:   amf.NGAPPPID,
		Name:   "NGAP",
		Logger: sctpLogger(logger.AmfLog, "AMF"),
	}, amfsctp.Callbacks{
		Dispatch: func(ctx context.Context, conn *amfsctp.SCTPConn, msg []byte) {
			ngap.Dispatch(ctx, amfInstance, conn, msg)
		},
		// A single disconnect path (mirroring the S1-MME wiring below): the server
		// always runs OnDisconnect when a connection's read loop ends, which covers
		// every SCTP teardown (COMM_LOST/SHUTDOWN deliver a notification and then end
		// the read loop), so no separate Notify handler is needed.
		OnDisconnect: func(conn *amfsctp.SCTPConn) {
			if ran, ok := amfInstance.FindRadioByConn(conn); ok {
				amfInstance.DisconnectRadioOnConnLoss(ran)
			}
		},
	})
}

func newS1APServer(mmeInstance *mme.MME) *amfsctp.Server {
	return amfsctp.NewServer(amfsctp.Config{
		PPID:   mme.S1apPPID,
		Name:   "S1-MME",
		Logger: sctpLogger(logger.MmeLog, "MME"),
	}, amfsctp.Callbacks{
		Dispatch: func(ctx context.Context, conn *amfsctp.SCTPConn, msg []byte) {
			mmes1ap.Dispatch(ctx, mmeInstance, conn, msg)
		},
		OnDisconnect: func(conn *amfsctp.SCTPConn) {
			mmeInstance.DisconnectRadio(conn)
		},
	})
}

type controlPlane struct {
	db            *db.Database
	pcf           *pcf.PCF
	smf           *smf.SMF
	vsmf          *roaming.VSMF
	subscriptions *udm.Subscriptions
	ausfStore     *ausfDBAdapter
	ausf          *ausf.AUSF
	amf           *amf.AMF
	mme           *mme.MME
	registrations *ueregistration.Registry
}

func newControlPlane(ctx context.Context, dbInstance *db.Database, raftID string, smfOpts ...smf.Option) *controlPlane {
	// Create SMF with dependency-injected adapters.
	pcfInstance := pcf.New(dbInstance, logger.PcfLog)
	smfStore := &smfDBAdapter{db: dbInstance}
	smfAMF := &smfAMFAdapter{}
	subscriptions := udm.NewSubscriptions(dbInstance, &sessionSubscriptionAdapter{smf: smfStore})
	n26 := roaming.NewN26(dbInstance)
	vsmf := roaming.NewVSMF(logger.SmfLog)

	smfInstance := smf.New(pcfInstance, smfStore, nil, smfAMF, append([]smf.Option{smf.WithSubscriptions(smfSubscriptions{Subscriptions: subscriptions, n26: n26}), smf.WithHPLMNClient(vsmf)}, smfOpts...)...)
	pcfInstance.SetEnforcer(smfInstance)
	vsmf.SetSessions(smfInstance)

	ausfStore := &ausfDBAdapter{db: dbInstance}
	keyResolver := func(scheme string, keyID int) (string, error) {
		key, err := dbInstance.GetHomeNetworkKeyBySchemeAndIdentifier(ctx, scheme, keyID)
		if err != nil {
			return "", err
		}

		return key.PrivateKey, nil
	}

	ausfInstance := ausf.New(ausfStore, keyResolver)

	amfInstance := amf.New(dbInstance, ausfInstance, smfInstance)
	amfInstance.NAS = &nasAdapter{amf: amfInstance}
	amfInstance.Roaming = dbInstance
	smfAMF.amf = amfInstance
	mmeInstance := mme.New(udm.New(ausfStore, keyResolver), dbInstance, smfInstance)
	mmeInstance.NAS = &mmeNASAdapter{mme: mmeInstance}
	mmeInstance.Roaming = dbInstance

	amfInstance.N26 = n26
	mmeInstance.N26 = n26

	smfInstance.SetMME(&smfMMEAdapter{MME: mmeInstance})
	amfInstance.EPS = mmeInstance
	mmeInstance.FiveGS = amfInstance
	ueRegistrations := ueregistration.New(dbInstance, raftID, logger.EllaLog)
	amfInstance.Registrations = ueRegistrations.Bind(db.UERegistrationTypeAMF3GPPAccess, db.UERegistrationTypeMME, amfInstance)
	mmeInstance.Registrations = ueRegistrations.Bind(db.UERegistrationTypeMME, db.UERegistrationTypeAMF3GPPAccess, mmeInstance)

	return &controlPlane{
		db:            dbInstance,
		pcf:           pcfInstance,
		smf:           smfInstance,
		vsmf:          vsmf,
		subscriptions: subscriptions,
		ausfStore:     ausfStore,
		ausf:          ausfInstance,
		amf:           amfInstance,
		mme:           mmeInstance,
		registrations: ueRegistrations,
	}
}

func (cp *controlPlane) enableRANTrace() {
	sessions := tracing.NewTraceSessions(cp.db.AMFPointer)
	cp.amf.EnableRANTrace(sessions)
	cp.mme.EnableRANTrace(sessions)
}

func (cp *controlPlane) start(ctx context.Context, wg *sync.WaitGroup) {
	wg.Go(func() {
		cp.ausf.Run(ctx)
	})

	registrationsWakeup, stopRegistrationsWakeup := cp.db.Changefeed().Wakeup(db.TopicUERegistrations)

	wg.Go(func() {
		defer stopRegistrationsWakeup()

		cp.registrations.Run(ctx, registrationsWakeup, cp.vsmf.RenewSubscriptions)
	})
}

func startRadioEventWriter(dbInstance *db.Database) *dbwriter.BufferedDBWriter {
	writer := dbwriter.NewBufferedDBWriter(dbInstance, 16384, logger.NetworkLog)
	logger.SetDb(writer)

	return writer
}

func runRadioEventSettingsSubscriber(ctx context.Context, dbInstance *db.Database) {
	wakeup, stop := dbInstance.Changefeed().Wakeup(db.TopicRadioEventSettings)
	defer stop()

	refresh := func() {
		enabled, err := dbInstance.IsRadioEventsEnabled(ctx)
		if err != nil {
			logger.EllaLog.Warn("couldn't load the radio event settings", zap.Error(err))
			return
		}

		logger.SetRadioEventsEnabled(enabled)
	}

	refresh()

	for {
		select {
		case <-ctx.Done():
			return
		case <-wakeup:
			refresh()
		}
	}
}

func connectedS6aPartners(dbInstance *db.Database, node *diameternode.Manager) func() int {
	return func() int {
		partners, err := dbInstance.ListRoamingPartners(context.Background())
		if err != nil {
			return 0
		}

		return roaming.ConnectedS6aPartners(partners, node.Peers())
	}
}
