// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	"golang.org/x/crypto/bcrypt"
)

func lockedHandler(status int, err error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(r.Context(), w, status, "Failed to do the thing", err, logger.APILog)
	})
}

func serve(t *testing.T, h http.Handler, req *http.Request) (*httptest.ResponseRecorder, ErrorResponse) {
	t.Helper()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	var body ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}

	return rec, body
}

func TestWriteErrorLocked(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		err        error
		wantStatus int
		wantRetry  string
		wantError  string
	}{
		{"locked", http.StatusInternalServerError, encryption.ErrLocked, http.StatusServiceUnavailable, "5", "The encryption keys are locked"},
		{"wrapped locked", http.StatusInternalServerError, fmt.Errorf("decrypt ki: %w", encryption.ErrLocked), http.StatusServiceUnavailable, "5", "The encryption keys are locked"},
		{"locked 503", http.StatusServiceUnavailable, errJWTSecretUnavailable, http.StatusServiceUnavailable, "5", "The encryption keys are locked"},
		{"locked 4xx unchanged", http.StatusBadRequest, encryption.ErrLocked, http.StatusBadRequest, "", "Failed to do the thing"},
		{"other error unchanged", http.StatusInternalServerError, errors.New("boom"), http.StatusInternalServerError, "", "Failed to do the thing"},
		{"nil error unchanged", http.StatusNotFound, nil, http.StatusNotFound, "", "Failed to do the thing"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec, body := serve(t, lockedHandler(tc.status, tc.err), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}

			if got := rec.Header().Get("Retry-After"); got != tc.wantRetry {
				t.Fatalf("Retry-After = %q, want %q", got, tc.wantRetry)
			}

			if body.Error != tc.wantError {
				t.Fatalf("error = %q, want %q", body.Error, tc.wantError)
			}
		})
	}
}

func lockedAuthDB(t *testing.T) (*db.Database, *db.User) {
	t.Helper()

	ctx := t.Context()

	database, err := db.NewDatabaseWithoutRaft(ctx, filepath.Join(t.TempDir(), "db.sqlite3"))
	if err != nil {
		t.Fatalf("db: %v", err)
	}

	t.Cleanup(func() { _ = database.Close() })

	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt: %v", err)
	}

	user := &db.User{Email: "admin@ellanetworks.com", RoleID: db.RoleID(RoleAdmin), HashedPassword: string(hash)}

	userID, err := database.CreateUser(ctx, user)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	user.ID = userID

	return database, user
}

func TestLoginLockedJWTSecret(t *testing.T) {
	database, user := lockedAuthDB(t)

	body, err := json.Marshal(LoginParams{Email: user.Email, Password: "password123"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	h := Login(database, NewJWTSecret(nil), false, newIPRateLimiter(100, time.Minute))
	rec, resp := serve(t, h, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body)))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}

	if got := rec.Header().Get("Retry-After"); got != "5" {
		t.Fatalf("Retry-After = %q, want 5", got)
	}

	if resp.Error != "The encryption keys are locked" {
		t.Fatalf("error = %q", resp.Error)
	}

	if rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("a session cookie was set while locked")
	}

	n, err := database.CountSessionsByUser(t.Context(), user.ID)
	if err != nil {
		t.Fatalf("count sessions: %v", err)
	}

	if n != 0 {
		t.Fatalf("sessions = %d, want 0", n)
	}
}

func TestRefreshLockedJWTSecret(t *testing.T) {
	database, user := lockedAuthDB(t)

	raw := bytes.Repeat([]byte{7}, TokenLength)
	hashed := sha256.Sum256(raw)

	err := database.CreateSession(t.Context(), &db.Session{
		UserID:    user.ID,
		TokenHash: hashed[:],
		CreatedAt: time.Now().Unix(),
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/refresh", nil)
	req.AddCookie(&http.Cookie{Name: SessionTokenCookieName, Value: base64.URLEncoding.EncodeToString(raw)})

	rec, resp := serve(t, Refresh(database, NewJWTSecret(nil), false), req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}

	if got := rec.Header().Get("Retry-After"); got != "5" {
		t.Fatalf("Retry-After = %q, want 5", got)
	}

	if resp.Error != "The encryption keys are locked" {
		t.Fatalf("error = %q", resp.Error)
	}
}
