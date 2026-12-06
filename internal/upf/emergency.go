// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upf

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/upf/ebpf"
	"go.uber.org/zap"
)

const (
	emergencyLookupTimeout = 2 * time.Second
	maxEmergencyPeers      = ebpf.MaxRulesPerFilter - 1
)

type emergencyIsolationStore interface {
	EmergencyIsolation(ctx context.Context) (pcscf []string, dns string, ok bool, err error)
}

func (r *SettingsReconciler) emergencyFilters(ctx context.Context, desired map[string]filterSnapshot) error {
	store, ok := r.store.(emergencyIsolationStore)
	if !ok {
		return nil
	}

	pcscf, dns, ok, err := store.EmergencyIsolation(ctx)
	if err != nil || !ok {
		return err
	}

	peers := resolveEmergencyPeers(ctx, append(pcscf, dns))
	if len(peers) > maxEmergencyPeers {
		logger.UpfLog.Error("too many emergency peers for the isolation filter; keeping the first ones",
			zap.Int("peers", len(peers)), zap.Int("max", maxEmergencyPeers))

		peers = peers[:maxEmergencyPeers]
	}

	desired[models.EmergencyPolicyID] = filterSnapshot{
		uplink:   isolationRules(peers),
		downlink: isolationRules(peers),
	}

	return nil
}

func isolationRules(peers []netip.Prefix) []models.FilterRule {
	rules := make([]models.FilterRule, 0, len(peers)+1)

	for _, p := range peers {
		rules = append(rules, models.FilterRule{RemotePrefix: p.String(), Action: models.Allow})
	}

	return append(rules, models.FilterRule{Action: models.Deny})
}

func resolveEmergencyPeers(ctx context.Context, entries []string) []netip.Prefix {
	ctx, cancel := context.WithTimeout(ctx, emergencyLookupTimeout)
	defer cancel()

	var out []netip.Prefix

	add := func(a netip.Addr) {
		p := netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}

	for _, e := range entries {
		if e == "" {
			continue
		}

		if a, err := netip.ParseAddr(e); err == nil {
			add(a)
			continue
		}

		addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", e)
		if err != nil {
			logger.UpfLog.Warn("could not resolve an emergency peer; it is left out of the isolation filter", zap.String("peer", e), zap.Error(err))
			continue
		}

		for _, a := range addrs {
			add(a)
		}
	}

	return out
}
