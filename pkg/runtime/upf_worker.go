// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/ellanetworks/core/internal/api/server"
	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/kernel"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/upf"
	"github.com/ellanetworks/core/internal/upf/ebpf"
	"github.com/ellanetworks/core/internal/upflink"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

func runUPFWorker(ctx context.Context, cfg config.Config, tokenFile string) error {
	link := cfg.UPFLink

	trust := new(upflink.ControllerTrust)

	identity, err := upflink.LoadWorker(link, tokenFile, trust)
	if err != nil {
		return err
	}

	v4, v6 := resolveN3Addresses(cfg.Interfaces.N3)

	advert4, advert6 := v4, v6
	if link.ExternalN3 != "" {
		advert4, advert6, err = models.ParseN3ExternalAddress(link.ExternalN3)
		if err != nil {
			return err
		}
	}

	k := kernel.NewRealKernel(cfg.Interfaces.N3.Name, cfg.Interfaces.N6.Name)
	if err := kernel.EnsureIPForwarding(ctx, k); err != nil {
		return fmt.Errorf("prepare standalone UPF: %w", err)
	}

	shared := newSharedWorker(ebpf.NewMapSizing(cfg.Datapath.MaxSessions).MaxSessions, trust)

	u, err := upf.Start(ctx, shared, cfg.Interfaces.N3, v4, v6, advert4, advert6, cfg.Interfaces.N6, cfg.Datapath, cfg.Interfaces.NetworkInstances, false, false)
	if err != nil {
		return err
	}

	defer func() { _ = u.StopDatapath(); u.Close(context.Background()) }()

	if link.MetricsListen != "" {
		var lc net.ListenConfig

		ln, err := lc.Listen(ctx, "tcp", link.MetricsListen)
		if err != nil {
			return fmt.Errorf("worker metrics listener: %w", err)
		}

		upf.RegisterMetrics(u.Engine().TrafficClasses(), u.Engine().Radios())

		mux := http.NewServeMux()
		mux.Handle("GET /api/v1/metrics", server.GetMetrics())

		srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second}
		defer func() { _ = srv.Shutdown(context.Background()) }()

		go func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.UpfLog.Error("Worker metrics server stopped", zap.Error(err))
			}
		}()
	}

	boot := uuid.NewString()
	shared.status = func() upflink.Status { return workerStatus(cfg, u, identity.Name, boot) }
	shared.engine = localEngine{&smfUPFAdapter{engine: u.Engine(), upf: u}}

	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, "tcp", link.Listen)
	if err != nil {
		return fmt.Errorf("UPF control listener: %w", err)
	}

	serveCtx, stop := context.WithCancel(ctx)
	defer stop()

	var wg sync.WaitGroup
	defer wg.Wait()

	wg.Go(func() { shared.maintain(serveCtx, u.NetworkInstanceChanges()) })
	wg.Go(func() { registerWorker(serveCtx, link.Cores, identity, link.AdvertiseAddress, trust) })

	err = upflink.ServeUserPlane(serveCtx, ln, identity.ServerTLS(), shared)

	stop()

	return err
}

const registrationRetryLimit = 30 * time.Second

func registerWorker(ctx context.Context, cores []string, identity *upflink.WorkerIdentity, address string, trust *upflink.ControllerTrust) {
	delay := time.Second

	for attempt := 0; ctx.Err() == nil; attempt++ {
		endpoint := cores[attempt%len(cores)]

		set, pin, err := upflink.Register(ctx, endpoint, identity.EnrollmentTLS(), identity.Name, address, "")
		if errors.Is(err, upflink.ErrEnrollmentRequired) && identity.Token != "" {
			set, pin, err = upflink.Register(ctx, endpoint, identity.EnrollmentTLS(), identity.Name, address, identity.Token)
		}

		if err == nil {
			if err := trust.Update(pin, set); err != nil {
				logger.UpfLog.Warn("Could not adopt the cluster's controller keys", zap.Error(err))
			}

			logger.UpfLog.Info("Registered with the cluster", zap.String("core", endpoint), zap.String("address", address))

			return
		}

		if ctx.Err() != nil {
			return
		}

		logger.UpfLog.Warn("UPF registration failed", zap.String("core", endpoint), zap.Error(err))

		if attempt%len(cores) != len(cores)-1 {
			continue
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}

		delay = min(2*delay, registrationRetryLimit)
	}
}

type localEngine struct{ *smfUPFAdapter }

func (e localEngine) ApplyDatapathSettings(nat, flowAccounting bool) error {
	return e.upf.ApplyDatapathSettings(upf.DatapathSettings{NAT: nat, FlowAccounting: flowAccounting})
}

func (e localEngine) HasSession(seid uint64) bool { return e.engine.GetSession(seid) != nil }

func (e localEngine) UpdateFilters(ctx context.Context, policy string, direction models.Direction, rules []models.FilterRule) error {
	if len(rules) > ebpf.MaxRulesPerFilter {
		return fmt.Errorf("policy filter exceeds %d rules", ebpf.MaxRulesPerFilter)
	}

	return e.smfUPFAdapter.UpdateFilters(ctx, policy, direction, rules)
}

func workerStatus(cfg config.Config, u *upf.UPF, name, boot string) upflink.Status {
	s := upflink.Status{Name: name, Boot: boot, Capacity: ebpf.NewMapSizing(cfg.Datapath.MaxSessions).MaxSessions, Instances: []string{models.DefaultNetworkInstanceName}}

	n3v4, n3v6 := u.Engine().GetAdvertisedN3Addresses()
	for _, a := range []netip.Addr{n3v4, n3v6} {
		if a.IsValid() {
			s.N3 = append(s.N3, a.String())
		}
	}

	for _, ni := range cfg.Interfaces.NetworkInstances {
		if u.HasNetworkInstance(ni.Name) {
			s.Instances = append(s.Instances, ni.Name)
		}
	}

	v4, v6 := lookupN6Addresses(cfg.Interfaces.N6.Name)
	if v4.IsValid() {
		s.N6v4 = v4.String()
	}

	if v6.IsValid() {
		s.N6v6 = v6.String()
	}

	return s
}
