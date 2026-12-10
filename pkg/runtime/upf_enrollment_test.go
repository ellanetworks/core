// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/api/server"
	"github.com/ellanetworks/core/internal/upflink"
)

func TestUPFInvitationEnrollment(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	store := newTestDB(t)
	coreDir := t.TempDir()
	core := startLinkCore(t, store, coreDir, nil, time.Minute, nil, "first-boot")

	invite := server.InviteUPF(core.pool.inviter(core.core.Pin, nil))
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/integrations/upfs", strings.NewReader(`{"name":"factory-1"}`))
	response := httptest.NewRecorder()
	invite.ServeHTTP(response, req)

	if response.Code != http.StatusCreated || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("invitation status %d", response.Code)
	}

	var body struct{ Result server.UPFInvitation }
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}

	token := body.Result.Token

	list := httptest.NewRecorder()
	server.ListUPFs(core.pool.list, store, true, true).ServeHTTP(list, req)

	if !strings.Contains(list.Body.String(), "factory-1") || strings.Contains(list.Body.String(), token) {
		t.Fatal("pending invitation missing or secret disclosed")
	}

	stateDir := t.TempDir()
	identity, trust := workerIdentity(t, stateDir, token)

	if identity.Name != "factory-1" || identity.Token != token {
		t.Fatal("unexpected worker identity")
	}

	stranger := startLinkCore(t, store, t.TempDir(), nil, time.Minute, nil, "stranger")
	if _, _, err := upflink.Register(ctx, stranger.enrollment, identity.EnrollmentTLS(), identity.Name, "192.0.2.10:9443", token); err == nil {
		t.Fatal("worker trusted the wrong core")
	}

	w := newSharedWorker(1, trust)
	w.engine = new(fakeEngine)
	w.status = func() upflink.Status {
		return upflink.Status{Name: identity.Name, Boot: "boot", Capacity: 1, Instances: []string{"default"}}
	}
	worker := startLinkWorker(t, identity, trust, w)
	worker.register(ctx, core.enrollment)

	state := func(p *upfPool) string {
		for _, row := range p.list() {
			if row.Name == identity.Name {
				return row.State
			}
		}

		return ""
	}

	waitUntil(t, ctx, "the enrolled worker to become ready", func() bool { return state(core.pool) == "ready" })

	second, _ := workerIdentity(t, t.TempDir(), token)
	if _, _, err := upflink.Register(ctx, core.enrollment, second.EnrollmentTLS(), second.Name, "192.0.2.11:9443", token); !errors.Is(err, upflink.ErrInvalidInvitation) {
		t.Fatalf("token replay accepted a second key: %v", err)
	}

	if _, _, err := upflink.Register(ctx, core.enrollment, second.EnrollmentTLS(), second.Name, "192.0.2.11:9443", ""); !errors.Is(err, upflink.ErrEnrollmentRequired) {
		t.Fatalf("second key inherited approval: %v", err)
	}

	saved, err := os.ReadFile(filepath.Join(stateDir, "worker.json"))
	if err != nil || bytes.Contains(saved, []byte(token)) {
		t.Fatal("invalid worker state", err)
	}

	reloaded, _ := workerIdentity(t, stateDir, "")
	if reloaded.Token != "" || reloaded.Name != identity.Name || reloaded.Pin != identity.Pin {
		t.Fatal("worker did not reload its credentials")
	}

	core.stop()

	restarted := startLinkCore(t, store, coreDir, nil, time.Minute, nil, "second-boot")
	if restarted.core.Pin != core.core.Pin {
		t.Fatal("core identity changed across a restart")
	}

	waitUntil(t, ctx, "the restarted core to reconnect", func() bool { return state(restarted.pool) == "ready" })
}

func TestUPFReenrollmentIsAcceptedByEveryCore(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	store := newTestDB(t)

	const name = "factory-1"

	cores := []*linkCore{
		startLinkCore(t, store, t.TempDir(), nil, time.Minute, nil, "epoch-0"),
		startLinkCore(t, store, t.TempDir(), nil, time.Minute, nil, "epoch-1"),
	}
	pins := []string{cores[0].core.Pin, cores[1].core.Pin}

	enroll := func(boot string) *linkWorker {
		t.Helper()

		token, err := upflink.NewToken(name, pins[0], upflink.ControllerSet{Version: 1, Pins: pins})
		if err != nil {
			t.Fatal(err)
		}

		if err := store.CreateUPFInvitation(ctx, name, upflink.TokenDigest(token), time.Now().Add(time.Minute)); err != nil {
			t.Fatal(err)
		}

		identity, trust := workerIdentity(t, t.TempDir(), token)

		w := newSharedWorker(1, trust)
		w.engine = new(fakeEngine)
		w.status = func() upflink.Status {
			return upflink.Status{Name: name, Boot: boot, Capacity: 1, Instances: []string{"default"}}
		}

		worker := startLinkWorker(t, identity, trust, w)
		worker.register(ctx, cores[0].enrollment)

		return worker
	}

	connectedTo := func(key string) bool {
		for _, c := range cores {
			rows := c.pool.list()
			if len(rows) != 1 || rows[0].Fingerprint != key || rows[0].State != "ready" {
				return false
			}
		}

		return true
	}

	original := enroll("old-boot")

	waitUntil(t, ctx, "both cores to connect to the original worker", func() bool { return connectedTo(original.identity.Pin) })

	if err := store.SetSharedUPF(ctx, name, "revoke"); err != nil {
		t.Fatal(err)
	}

	replacement := enroll("new-boot")

	waitUntil(t, ctx, "both cores to connect to the replacement key", func() bool { return connectedTo(replacement.identity.Pin) })

	original.shared.mu.Lock()
	defer original.shared.mu.Unlock()

	for id, o := range original.shared.owners {
		if o.link != nil {
			t.Fatalf("a core stayed associated with the revoked worker: %+v", id)
		}
	}
}
