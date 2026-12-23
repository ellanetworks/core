// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package sepp

import (
	"context"
	"sync"
	"testing"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/roaming/wire"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestNotOperationalWarnsOnceWhenFirstPartnerAdded(t *testing.T) {
	var (
		mu       sync.Mutex
		partners []PartnerConfig
	)

	core, logs := observer.New(zapcore.DebugLevel)

	m := New(Config{
		Partners: func(context.Context) ([]PartnerConfig, error) {
			mu.Lock()
			defer mu.Unlock()

			return partners, nil
		},
		Identity: func(context.Context) (*IdentityConfig, error) { return nil, nil },
		Operator: func(context.Context) (wire.PlmnID, error) { return xPLMN, nil },
	}, zap.New(core))

	t.Cleanup(m.stopListener)

	count := func(level zapcore.Level) int {
		return logs.FilterMessage("SEPP is not operational on this node").FilterLevelExact(level).Len()
	}

	m.Reconcile(context.Background())
	m.Reconcile(context.Background())

	if debug, warn := count(zapcore.DebugLevel), count(zapcore.WarnLevel); debug != 1 || warn != 0 {
		t.Fatalf("without partners: debug = %d, warn = %d, want 1, 0", debug, warn)
	}

	mu.Lock()
	partners = []PartnerConfig{{
		ID: "p", Name: "p", PLMNs: []wire.PlmnID{yPLMN}, FQDN: yFQDN, N32cURI: "https://" + yFQDN,
		TrustAnchorPEM: newTestCA(t, "partner").pem(),
	}}
	mu.Unlock()

	m.Reconcile(context.Background())
	m.Reconcile(context.Background())

	if debug, warn := count(zapcore.DebugLevel), count(zapcore.WarnLevel); debug != 1 || warn != 1 {
		t.Fatalf("after adding a partner: debug = %d, warn = %d, want 1, 1", debug, warn)
	}

	if got := m.Problem(); got != errNoN32 {
		t.Fatalf("problem = %q, want %q", got, errNoN32)
	}
}

func TestAnUnavailablePrivateKeyClearsTheIdentityWithoutProvisioning(t *testing.T) {
	identity := identityFor(t, newTestCA(t, "ella"), ownFQDN)

	var (
		mu          sync.Mutex
		unavailable bool
		provisioned int
	)

	m := New(Config{
		Partners: func(context.Context) ([]PartnerConfig, error) { return nil, nil },
		Identity: func(context.Context) (*IdentityConfig, error) {
			mu.Lock()
			defer mu.Unlock()

			if unavailable {
				return nil, ErrKeyUnavailable
			}

			return &identity, nil
		},
		Operator: func(context.Context) (wire.PlmnID, error) { return ownPLMN, nil },
		Provision: func(context.Context) error {
			mu.Lock()
			defer mu.Unlock()

			provisioned++

			return nil
		},
		N32: config.N32Interface{Enabled: true, Address: "127.0.0.1"},
	}, zap.NewNop())
	t.Cleanup(m.stopListener)

	m.Reconcile(context.Background())

	if _, err := m.localCertificate(); err != nil || m.LocalFQDN() != ownFQDN {
		t.Fatalf("the identity is not loaded: %v", err)
	}

	mu.Lock()
	unavailable = true
	mu.Unlock()

	m.Reconcile(context.Background())

	if _, err := m.localCertificate(); err == nil || m.LocalFQDN() != "" {
		t.Fatal("the identity is still served after its private key became unavailable")
	}

	if m.Problem() != ErrKeyUnavailable.Error() || provisioned != 0 {
		t.Fatalf("problem = %q, provisioned %d times, want %q and none", m.Problem(), provisioned, ErrKeyUnavailable)
	}

	mu.Lock()
	unavailable = false
	mu.Unlock()

	m.Reconcile(context.Background())

	if m.LocalFQDN() != ownFQDN {
		t.Fatal("the identity is not reloaded once its private key is available")
	}
}
