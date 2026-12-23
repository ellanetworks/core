// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server_test

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/ellanetworks/core/internal/api/server"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/encryption/keymanager"
)

type fakeRotation struct {
	err   error
	calls int
}

func (f *fakeRotation) Status() keymanager.Status { return keymanager.Status{Initialized: true} }

func (f *fakeRotation) UnlockedWith() string { return "fingerprint" }

func (f *fakeRotation) RotateKeys(context.Context) (keymanager.Status, error) {
	f.calls++

	if f.err != nil {
		return keymanager.Status{}, f.err
	}

	return keymanager.Status{Initialized: true, ActiveTerm: 2}, nil
}

func rotationServer(t *testing.T, rotation server.EncryptionNode) (testEnv, *http.Client, string) {
	t.Helper()

	env, err := buildTestEnvWith(newTestDB(t), nil, nil, func(cfg *server.HandlerConfig) { cfg.Encryption = rotation })
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(env.Server.Close)

	client := newTestClient(env.Server)

	token, err := initializeAndRefresh(env.Server.URL, client)
	if err != nil {
		t.Fatal(err)
	}

	return env, client, token
}

func newTestDB(t *testing.T) *db.Database {
	t.Helper()

	database, err := db.NewDatabaseWithoutRaft(context.Background(), filepath.Join(t.TempDir(), "db.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = database.Close() })

	return database
}

func rotate(t *testing.T, env testEnv, client *http.Client, token string) (int, http.Header) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, env.Server.URL+"/api/v1/encryption/rotate", nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	return resp.StatusCode, resp.Header
}

func TestRotateEncryptionKeysStatusCodes(t *testing.T) {
	tests := map[string]struct {
		err   error
		want  int
		retry string
	}{
		"rotated":       {nil, http.StatusOK, ""},
		"key change":    {db.ErrKeyChange, http.StatusConflict, ""},
		"raced":         {fmt.Errorf("propose: %w", db.ErrKeysChanged), http.StatusConflict, ""},
		"in progress":   {keymanager.ErrRotationInProgress, http.StatusConflict, ""},
		"migrating":     {db.ErrEncryptionMigrating, http.StatusConflict, ""},
		"uninitialized": {keymanager.ErrNotInitialized, http.StatusConflict, ""},
		"follower":      {keymanager.ErrNotLeader, http.StatusMisdirectedRequest, ""},
		"locked":        {fmt.Errorf("%w: no key", encryption.ErrLocked), http.StatusServiceUnavailable, "5"},
		"failed":        {fmt.Errorf("boom"), http.StatusInternalServerError, ""},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			env, client, token := rotationServer(t, &fakeRotation{err: tt.err})

			code, header := rotate(t, env, client, token)
			if code != tt.want || header.Get("Retry-After") != tt.retry {
				t.Fatalf("rotate = %d (Retry-After %q), want %d (%q)", code, header.Get("Retry-After"), tt.want, tt.retry)
			}
		})
	}
}

func TestRotateEncryptionKeysNeedsAnAdminLogin(t *testing.T) {
	rotation := &fakeRotation{}
	env, client, token := rotationServer(t, rotation)

	status, created, err := createAPIToken(env.Server.URL, client, token, &CreateAPITokenParams{Name: "automation"})
	if err != nil || status != http.StatusCreated {
		t.Fatalf("create an API token = %d, %v", status, err)
	}

	if code, _ := rotate(t, env, client, created.Result.Token); code != http.StatusForbidden {
		t.Fatalf("rotate with an API token = %d, want %d", code, http.StatusForbidden)
	}

	readOnly, err := createUserAndLogin(env.Server.URL, token, "reader@ellanetworks.com", RoleReadOnly, newTestClient(env.Server))
	if err != nil {
		t.Fatal(err)
	}

	if code, _ := rotate(t, env, client, readOnly); code != http.StatusForbidden {
		t.Fatalf("rotate as read-only = %d, want %d", code, http.StatusForbidden)
	}

	if rotation.calls != 0 {
		t.Fatalf("%d rotations, want none", rotation.calls)
	}

	if code, _ := rotate(t, env, client, token); code != http.StatusOK || rotation.calls != 1 {
		t.Fatalf("rotate as admin = %d after %d rotations", code, rotation.calls)
	}
}

func TestRotateEncryptionKeysWithoutEncryption(t *testing.T) {
	env, client, token := rotationServer(t, nil)

	if code, _ := rotate(t, env, client, token); code != http.StatusServiceUnavailable {
		t.Fatalf("rotate without encryption = %d, want %d", code, http.StatusServiceUnavailable)
	}
}
