// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package api

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/api/server"
	"github.com/ellanetworks/core/internal/bgp"
	"github.com/ellanetworks/core/internal/cluster/listener"
	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/kernel"
	"github.com/ellanetworks/core/internal/lmf"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/netutil"
	"github.com/ellanetworks/core/internal/smf"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"
)

// interfaceDBKernelMap maps the interface string to the kernel.NetworkInterface enum.
var interfaceDBKernelMap = map[db.NetworkInterface]kernel.NetworkInterface{
	db.N3: kernel.N3,
	db.N6: kernel.N6,
}

type Scheme string

const (
	HTTP  Scheme = "http"
	HTTPS Scheme = "https"
)

// routeReconciler is used to reconcile routes periodically.
// In tests we can override it to disable actual reconciliation.
var routeReconciler = ReconcileKernelRouting

var tracer = otel.Tracer("ella-core/api")

// routeReconcileBackstop is the periodic invariant-checking sweep
// when no change events have fired. The primary trigger is the
// changefeed; this exists only to recover from missed signals.
const routeReconcileBackstop = 5 * time.Minute

// Server wraps the HTTP server and supports two-phase startup. Phase one
// (StartDiscovery) starts the listener with only the routes needed for
// cluster discovery. Phase two (Upgrade) swaps in the full API handler
// after the cluster has formed and settings have been seeded.
type Server struct {
	httpServer *http.Server
	handler    handlerRef
	cfg        config.Config
	ready      atomic.Bool
	upgraded   chan struct{}
	encryption server.EncryptionNode
}

// handlerRef is a concurrency-safe swappable HTTP handler.
type handlerRef struct {
	mu sync.RWMutex
	h  http.Handler
}

func (hr *handlerRef) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hr.mu.RLock()
	h := hr.h
	hr.mu.RUnlock()

	h.ServeHTTP(w, r)
}

func (hr *handlerRef) set(h http.Handler) {
	hr.mu.Lock()
	hr.h = h
	hr.mu.Unlock()
}

// UpgradeConfig holds the dependencies needed to upgrade the API server
// from discovery-only routes to the full API.
type UpgradeConfig struct {
	DB                  *db.Database
	Sessions            smf.SessionQuerier
	AMF                 *amf.AMF
	MME                 *mme.MME
	HSS                 server.IMSSubscribers
	IMSProfiles         server.IMSProfileNotifier
	BGP                 *bgp.BGPService
	BGPLeaseReconcile   func()
	BGPSettingsWakeup   <-chan struct{}
	LMF                 *lmf.LMF
	Diameter            server.DiameterNode
	SEPP                server.SEPPRuntime
	EmbedFS             fs.FS
	RegisterExtraRoutes func(*http.ServeMux)
	ClusterListener     *listener.Listener
	DatapathAttachMode  func() string
}

// StartDiscovery creates and starts the HTTP server with only the routes
// required for cluster discovery (status, cluster membership, metrics,
// OpenAPI spec). Call Upgrade after cluster formation to enable the full API.
func StartDiscovery(ctx context.Context, dbInstance *db.Database, cfg config.Config, frontendFS fs.FS, enc server.EncryptionNode) (*Server, error) {
	s := &Server{cfg: cfg, upgraded: make(chan struct{}), encryption: enc}

	discoveryHandler := server.NewDiscoveryHandler(server.DiscoveryHandlerConfig{
		Context:     ctx,
		DB:          dbInstance,
		Config:      cfg,
		FrontendFS:  frontendFS,
		APIUpgraded: s.upgraded,
		Encryption:  enc,
	})

	s.handler.set(discoveryHandler)

	scheme := resolveScheme(cfg)

	httpAddr := fmt.Sprintf(":%s", strconv.Itoa(cfg.Interfaces.API.Port))
	if cfg.Interfaces.API.Address != "" {
		httpAddr = net.JoinHostPort(cfg.Interfaces.API.Address, strconv.Itoa(cfg.Interfaces.API.Port))
	}

	srv := &http.Server{
		Addr:              httpAddr,
		ErrorLog:          logger.StdLogger(logger.APILog),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       1 * time.Minute,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       120 * time.Second,
	}

	s.httpServer = srv

	go func() {
		ln, bindDevice, listenErr := listenAPI(ctx, cfg.Interfaces.API, httpAddr)
		if listenErr != nil {
			logger.APILog.Fatal("couldn't create listener", zap.Error(listenErr))
			return
		}

		logFields := []zap.Field{
			zap.String("scheme", string(scheme)),
			zap.String("address", httpAddr),
		}
		if cfg.Interfaces.API.Name != "" {
			logFields = append(logFields, zap.String("interface", cfg.Interfaces.API.Name))
		}

		if bindDevice != "" && bindDevice != cfg.Interfaces.API.Name {
			logFields = append(logFields, zap.String("vrf", bindDevice))
		}

		logger.APILog.Info("API server started", logFields...)

		var serveErr error

		if scheme == HTTPS {
			srv.Handler = &s.handler

			srv.TLSConfig = &tls.Config{
				MinVersion: tls.VersionTLS12,
				CipherSuites: []uint16{
					tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
					tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
					tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
					tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
					tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
					tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
				},
			}

			serveErr = srv.ServeTLS(ln, cfg.Interfaces.API.TLS.Cert, cfg.Interfaces.API.TLS.Key)
		} else {
			protocols := new(http.Protocols)
			protocols.SetHTTP1(true)
			protocols.SetUnencryptedHTTP2(true)
			srv.Protocols = protocols
			srv.Handler = &s.handler

			serveErr = srv.Serve(ln)
		}

		if serveErr != nil && serveErr != http.ErrServerClosed {
			logger.APILog.Fatal("couldn't start API server", zap.Error(serveErr))
		}
	}()

	return s, nil
}

// Upgrade swaps the discovery-only handler for the full API handler. It
// must be called after Initialize has seeded the replicated JWT secret on
// this node; it does not require a leader or a formed cluster.
func (s *Server) Upgrade(ctx context.Context, opts UpgradeConfig) error {
	jwtSecretWakeup, stopJWTSecretWakeup := opts.DB.Changefeed().Wakeup(db.TopicJWTSecret, db.TopicEncryptionKeys)

	jwtSecretBytes, err := opts.DB.GetJWTSecret(ctx)

	switch {
	case errors.Is(err, encryption.ErrLocked):
		logger.APILog.Warn("The JWT secret stays unavailable until this node unlocks its encryption keys: logins fail meanwhile")
	case errors.Is(err, db.ErrUndecryptable):
		logger.APILog.Error("The JWT secret cannot be decrypted: logins fail until it is replaced", zap.Error(err))
	case err != nil:
		stopJWTSecretWakeup()
		return fmt.Errorf("couldn't load jwt secret from database: %v", err)
	}

	jwtSecret := server.NewJWTSecret(jwtSecretBytes)

	go func() {
		defer stopJWTSecretWakeup()

		watchJWTSecret(ctx, opts.DB, jwtSecret, jwtSecretWakeup)
	}()

	kernelInt := kernel.NewRealKernel(s.cfg.Interfaces.N3.Name, s.cfg.Interfaces.N6.Name)
	secureCookie := resolveScheme(s.cfg) == HTTPS
	reconcile := routeReconciler
	reconcileRoutes := func(rcCtx context.Context) error {
		if opts.BGP != nil {
			if err := opts.BGP.ReleaseStaticConflicts(rcCtx); err != nil {
				return fmt.Errorf("remove BGP routes conflicting with static routes: %w", err)
			}
		}

		return reconcile(rcCtx, opts.DB, kernelInt)
	}

	fullHandler := server.NewHandler(server.HandlerConfig{
		DB:                  opts.DB,
		Config:              s.cfg,
		JWTSecret:           jwtSecret,
		SecureCookie:        secureCookie,
		FrontendFS:          opts.EmbedFS,
		Sessions:            opts.Sessions,
		AMF:                 opts.AMF,
		MME:                 opts.MME,
		HSS:                 opts.HSS,
		IMSProfiles:         opts.IMSProfiles,
		BGP:                 opts.BGP,
		LMF:                 opts.LMF,
		Diameter:            opts.Diameter,
		SEPP:                opts.SEPP,
		BcryptCost:          bcrypt.DefaultCost,
		DatapathAttachMode:  opts.DatapathAttachMode,
		Context:             ctx,
		Ready:               &s.ready,
		Encryption:          s.encryption,
		ReconcileRoutes:     reconcileRoutes,
		RegisterExtraRoutes: opts.RegisterExtraRoutes,
		ClusterListener:     opts.ClusterListener,
	})

	s.handler.set(fullHandler)
	s.ready.Store(true)
	close(s.upgraded)

	go func() {
		runReconcile := func() {
			if err := reconcileRoutes(ctx); err != nil {
				logger.APILog.Error("couldn't reconcile routes", zap.Error(err))
			}
		}

		runReconcile()

		backstop := time.NewTicker(routeReconcileBackstop)
		defer backstop.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-backstop.C:
				runReconcile()
			}
		}
	}()

	if opts.BGP != nil {
		bgpStore := &bgpSettingsStoreAdapter{db: opts.DB}
		filterBuilder := func(fbCtx context.Context) (*bgp.RouteFilter, error) {
			n3Addr, _ := netip.ParseAddr(s.cfg.Interfaces.N3.Address)

			return server.BuildBGPRouteFilter(fbCtx, opts.DB, n3Addr, s.cfg.Interfaces.N6.Name)
		}

		bgpSettingsWakeup, stopBGPSettingsWakeup := opts.DB.Changefeed().Wakeup(
			db.TopicBGPSettings,
			db.TopicBGPPeers,
			db.TopicDataNetworks,
			db.TopicFramedRoutes,
			db.TopicEncryptionKeys,
			db.TopicClusterMembers,
		)

		bgpReconciler := bgp.NewSettingsReconciler(opts.BGP, bgpStore, filterBuilder, bgpSettingsWakeup)
		bgpReconciler.SetAdvertisingReadyTrigger(opts.BGPLeaseReconcile)
		bgpReconciler.SetTopologyWakeup(opts.BGPSettingsWakeup)
		seedReconcilerFromCurrentState(ctx, bgpReconciler, bgpStore)
		bgpReconciler.Start()

		go func() {
			<-ctx.Done()
			bgpReconciler.Stop()
			stopBGPSettingsWakeup()
		}()
	}

	return nil
}

// bgpSettingsStoreAdapter adapts *db.Database to bgp.SettingsStore,
// converting from the DB row types into the BGP service's own types
// so the bgp package does not depend on db.
type bgpSettingsStoreAdapter struct {
	db *db.Database
}

func (a *bgpSettingsStoreAdapter) GetSettings(ctx context.Context) (bgp.BGPSettings, error) {
	settings, err := a.db.GetBGPSettings(ctx)
	if err != nil {
		return bgp.BGPSettings{}, err
	}

	return server.DBSettingsToBGPSettings(settings), nil
}

func (a *bgpSettingsStoreAdapter) ListPeers(ctx context.Context) ([]bgp.BGPPeer, error) {
	dbPeers, err := a.db.ListAllBGPPeers(ctx)
	if err != nil {
		return nil, err
	}

	return server.DBPeersToBGPPeers(dbPeers), nil
}

func (a *bgpSettingsStoreAdapter) NATOnEveryDataNetwork(ctx context.Context) (bool, error) {
	return a.db.NATCoversEveryDataNetwork(ctx)
}

func (a *bgpSettingsStoreAdapter) DrainEligible(ctx context.Context) (bool, error) {
	return a.db.LocalNodeDrainEligible(ctx)
}

func seedReconcilerFromCurrentState(ctx context.Context, r *bgp.SettingsReconciler, store *bgpSettingsStoreAdapter) {
	settings, err := store.db.GetBGPSettings(ctx)
	if err != nil {
		return
	}

	dbPeers, err := store.db.ListAllBGPPeers(ctx)
	if err != nil {
		return
	}

	natEnabled, err := store.db.NATCoversEveryDataNetwork(ctx)
	if err != nil {
		return
	}

	r.MarkApplied(server.DBSettingsToBGPSettings(settings), server.DBPeersToBGPPeers(dbPeers), !natEnabled)
}

// Handler returns the swappable HTTP handler backing the API server.
// The returned handler follows the server through Phase A (discovery)
// and Phase B (full API) automatically, so callers such as the cluster
// proxy mux always see the current handler without re-wiring.
func (s *Server) Handler() http.Handler {
	return &s.handler
}

// Shutdown gracefully shuts down the HTTP server.
func (s *Server) Shutdown(ctx context.Context) error {
	return s.httpServer.Shutdown(ctx)
}

func listenAPI(ctx context.Context, api config.APIInterface, addr string) (net.Listener, string, error) {
	var (
		ln         net.Listener
		bindDevice string
	)

	err := netutil.Retry(ctx, netutil.BindTimeout, netutil.BindInterval, netutil.IsAddrNotAvailable, func() error {
		lc := net.ListenConfig{}

		bindDevice = apiBindDevice(api)
		if bindDevice != "" {
			lc.Control = netutil.BindToDeviceControl(bindDevice)
		}

		l, err := lc.Listen(ctx, "tcp", addr)
		if err != nil {
			return err
		}

		ln = l

		return nil
	})
	if err != nil {
		return nil, "", err
	}

	return ln, bindDevice, nil
}

func apiBindDevice(api config.APIInterface) string {
	if api.Name != "" {
		return api.Name
	}

	device, err := netutil.VRFDeviceForAddress(api.Address)
	if err != nil {
		logger.APILog.Warn("could not resolve VRF device for API listener, running without VRF binding",
			zap.String("address", api.Address), zap.Error(err))

		return ""
	}

	return device
}

func resolveScheme(cfg config.Config) Scheme {
	if cfg.Interfaces.API.TLS.Cert == "" || cfg.Interfaces.API.TLS.Key == "" {
		return HTTP
	}

	return HTTPS
}

// ReconcileKernelRouting drives this node's kernel routing table from
// the replicated routes table. It both adds DB routes that are missing
// from the kernel and removes Ella-owned kernel routes that no longer
// have a DB counterpart. Operator-installed routes are untouched
// because the deletion pass is scoped to Ella's protocol marker.
func ReconcileKernelRouting(ctx context.Context, dbInstance *db.Database, kernelInt kernel.Kernel) (err error) {
	ctx, span := tracer.Start(ctx, "api/reconcile_routes",
		trace.WithSpanKind(trace.SpanKindInternal),
	)

	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "kernel route reconcile failed")
		}

		span.End()
	}()

	expectedRoutes, _, err := dbInstance.ListRoutesPage(ctx, 1, 100)
	if err != nil {
		return fmt.Errorf("couldn't list routes: %v", err)
	}

	ipForwardingEnabled, err := kernelInt.IsIPForwardingEnabled(ctx)
	if err != nil {
		return fmt.Errorf("couldn't check if IP forwarding is enabled: %v", err)
	}

	if !ipForwardingEnabled {
		err := kernelInt.EnableIPForwarding(ctx)
		if err != nil {
			return fmt.Errorf("couldn't enable IP forwarding: %v", err)
		}
	}

	type routeKey struct {
		destination string
		gateway     string
		priority    int
		ifKey       kernel.NetworkInterface
	}

	desired := make(map[routeKey]struct{}, len(expectedRoutes))

	for _, route := range expectedRoutes {
		destPrefix, err := netip.ParsePrefix(route.Destination)
		if err != nil {
			return fmt.Errorf("couldn't parse destination: %v", err)
		}

		gwAddr, err := netip.ParseAddr(route.Gateway)
		if err != nil {
			return fmt.Errorf("invalid gateway: %v", route.Gateway)
		}

		destPrefix = kernel.UnmapPrefix(destPrefix)
		gwAddr = gwAddr.Unmap()

		kernelNetworkInterface, ok := interfaceDBKernelMap[route.Interface]
		if !ok {
			return fmt.Errorf("invalid interface: %v", route.Interface)
		}

		desired[routeKey{
			destination: destPrefix.String(),
			gateway:     gwAddr.String(),
			priority:    route.Metric,
			ifKey:       kernelNetworkInterface,
		}] = struct{}{}

		routeExists, err := kernelInt.RouteExists(ctx, destPrefix, gwAddr, route.Metric, kernelNetworkInterface)
		if err != nil {
			return fmt.Errorf("couldn't check if route exists: %v", err)
		}

		if !routeExists {
			err := kernelInt.CreateRoute(ctx, destPrefix, gwAddr, route.Metric, kernelNetworkInterface)
			if err != nil {
				return fmt.Errorf("couldn't create route: %v", err)
			}
		}
	}

	for _, netIf := range interfaceDBKernelMap {
		managed, err := kernelInt.ListManagedRoutes(ctx, netIf)
		if err != nil {
			return fmt.Errorf("couldn't list managed routes on %v: %v", netIf, err)
		}

		for _, r := range managed {
			dest := kernel.UnmapPrefix(r.Destination)
			gw := r.Gateway.Unmap()

			key := routeKey{
				destination: dest.String(),
				gateway:     gw.String(),
				priority:    r.Priority,
				ifKey:       netIf,
			}

			if _, ok := desired[key]; ok {
				continue
			}

			if err := kernelInt.DeleteRoute(ctx, dest, gw, r.Priority, netIf); err != nil {
				logger.APILog.Warn("couldn't delete stale route",
					zap.String("destination", dest.String()),
					zap.String("gateway", gw.String()),
					zap.Int("priority", r.Priority),
					zap.Error(err))
			} else if netIf == kernel.N6 && r.Priority == bgp.RouteMetric {
				logger.APILog.Info("removed unmatched legacy Ella route",
					zap.String("prefix", dest.String()), zap.String("gateway", gw.String()),
					zap.Int("metric", r.Priority), zap.String("interface", "n6"), zap.Int("table", r.Table))
			}
		}
	}

	for _, netIf := range interfaceDBKernelMap {
		err := kernelInt.EnsureGatewaysOnInterfaceInNeighTable(ctx, netIf)
		if err != nil {
			logger.APILog.Warn("failed to ensure gateways are in neighbour table for interface", zap.Int("interface_id", int(netIf)), zap.Error(err))
		}
	}

	logger.APILog.Debug("Routes reconciled")

	return nil
}

func watchJWTSecret(ctx context.Context, dbInstance *db.Database, jwtSecret *server.JWTSecret, wakeup <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-wakeup:
			secret, err := dbInstance.GetJWTSecret(ctx)
			if errors.Is(err, encryption.ErrLocked) && dbInstance.EncryptionUnlocked() {
				continue
			}

			if errors.Is(err, encryption.ErrLocked) || errors.Is(err, db.ErrUndecryptable) {
				jwtSecret.Set(nil)
			}

			if err != nil {
				logger.APILog.Warn("couldn't reload the JWT secret after a replicated change", zap.Error(err))
				continue
			}

			jwtSecret.Set(secret)
		}
	}
}
