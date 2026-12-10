// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upflink

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ellanetworks/core/internal/config"
)

type fakeRegistrar struct {
	mu   sync.Mutex
	seen []Registration
	set  ControllerSet
	fail error
}

func (r *fakeRegistrar) Register(_ context.Context, reg Registration) (ControllerSet, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.seen = append(r.seen, reg)

	return r.set, r.fail
}

func (r *fakeRegistrar) calls() []Registration {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]Registration(nil), r.seen...)
}

func serveEnrollment(t *testing.T, core *CoreIdentity, r Registrar) string {
	t.Helper()

	var lc net.ListenConfig

	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	ctx, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)

	go func() { served <- ServeEnrollment(ctx, l, core.EnrollmentTLS(), r) }()

	t.Cleanup(func() {
		stop()

		if err := <-served; err != nil {
			t.Error(err)
		}
	})

	return l.Addr().String()
}

func TestRegistrationReachesTheRegistrarAuthenticated(t *testing.T) {
	ctx := t.Context()

	core, err := LoadCore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	token, err := NewToken("edge", core.Pin, ControllerSet{Version: 1, Pins: []string{core.Pin}})
	if err != nil {
		t.Fatal(err)
	}

	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}

	worker, err := LoadWorker(&config.UPFLink{StateDir: t.TempDir()}, file)
	if err != nil {
		t.Fatal(err)
	}

	registrar := &fakeRegistrar{set: ControllerSet{Version: 7, Pins: []string{core.Pin}}}
	address := serveEnrollment(t, core, registrar)

	set, pin, err := Register(ctx, address, worker.EnrollmentTLS(), "edge", "192.0.2.10:9443", token)
	if err != nil || pin != core.Pin || set.Version != 7 {
		t.Fatalf("register: %+v %q %v", set, pin, err)
	}

	if _, _, err := Register(ctx, address, worker.EnrollmentTLS(), "edge", "[2001:db8::10]:9443", ""); err != nil {
		t.Fatal(err)
	}

	calls := registrar.calls()
	if len(calls) != 2 {
		t.Fatalf("%d registrations", len(calls))
	}

	if c := calls[0]; c.Name != "edge" || c.Fingerprint != worker.Pin || c.Address != "192.0.2.10:9443" || !bytes.Equal(c.InvitationDigest, TokenDigest(token)) {
		t.Fatalf("first registration %+v", c)
	}

	if c := calls[1]; c.InvitationDigest != nil || c.Address != "[2001:db8::10]:9443" {
		t.Fatalf("second registration %+v", c)
	}

	for name, tc := range map[string]struct{ name, address string }{
		"name outside the certificate": {"other", "192.0.2.10:9443"},
		"unspecified address":          {"edge", "0.0.0.0:9443"},
		"address without a port":       {"edge", "192.0.2.10"},
		"empty address":                {"edge", ""},
	} {
		if _, _, err := Register(ctx, address, worker.EnrollmentTLS(), tc.name, tc.address, ""); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}

	if len(registrar.calls()) != 2 {
		t.Fatal("an invalid registration reached the registrar")
	}

	for _, want := range []error{ErrInvalidInvitation, ErrEnrollmentRequired, ErrNotAllowed} {
		registrar.fail = want

		if _, _, err := Register(ctx, address, worker.EnrollmentTLS(), "edge", "192.0.2.10:9443", token); !errors.Is(err, want) {
			t.Fatalf("registrar error %v arrived as %v", want, err)
		}
	}

	registrar.fail = nil

	stranger, err := LoadCore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := Register(ctx, serveEnrollment(t, stranger, registrar), worker.EnrollmentTLS(), "edge", "192.0.2.10:9443", token); err == nil {
		t.Fatal("the worker revealed its invitation to an untrusted core")
	}

	if _, _, err := Register(ctx, address, worker.EnrollmentTLS(), "edge", "192.0.2.10:9443", strings.Repeat("x", tokenLimit+1)); !errors.Is(err, ErrInvalidInvitation) {
		t.Fatalf("oversized invitation: %v", err)
	}
}

func TestControlAddressValidation(t *testing.T) {
	for _, ok := range []string{"upf.example:9443", "192.0.2.10:1", "[2001:db8::1]:65535"} {
		if err := ValidControlAddress(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}

	for _, bad := range []string{"", "upf", "upf:0", "upf:65536", ":9443", "0.0.0.0:9443", "[::]:9443", strings.Repeat("a", 250) + ".example:9443"} {
		if err := ValidControlAddress(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
