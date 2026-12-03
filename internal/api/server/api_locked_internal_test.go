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

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/encryption/keymanager"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/oidc"
	"github.com/golang-jwt/jwt/v5"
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

	h := Login(database, NewJWTSecret(nil), nil, false, newIPRateLimiter(100, time.Minute))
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

	rec, resp := serve(t, Refresh(database, NewJWTSecret(nil), nil, false), req)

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

type lockedNode struct{}

func (lockedNode) Status() keymanager.Status {
	return keymanager.Status{Initialized: true, Locked: true, Detail: "locked"}
}

func (lockedNode) UnlockedWith() string { return "" }

func TestLoginAsksTheKeyManagerWhetherTheNodeIsLocked(t *testing.T) {
	database, user := lockedAuthDB(t)

	body, err := json.Marshal(LoginParams{Email: user.Email, Password: "password123"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	h := Login(database, NewJWTSecret(bytes.Repeat([]byte{1}, 32)), lockedNode{}, false, newIPRateLimiter(100, time.Minute))
	rec, resp := serve(t, h, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body)))

	if rec.Code != http.StatusServiceUnavailable || resp.Error != "The encryption keys are locked" {
		t.Fatalf("status = %d, error = %q, want 503 locked", rec.Code, resp.Error)
	}

	if rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("a session cookie was set while locked")
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/refresh", nil)
	req.AddCookie(&http.Cookie{Name: SessionTokenCookieName, Value: base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{7}, TokenLength))})

	rec, resp = serve(t, Refresh(database, NewJWTSecret(bytes.Repeat([]byte{1}, 32)), lockedNode{}, false), req)

	if rec.Code != http.StatusServiceUnavailable || resp.Error != "The encryption keys are locked" {
		t.Fatalf("refresh status = %d, error = %q, want 503 locked", rec.Code, resp.Error)
	}
}

func TestTokensSignedWithAnEmptySecretAreRejected(t *testing.T) {
	forged, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{ID: "admin", SessionID: "session"}).SignedString([]byte{})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := getClaimsFromJWT(forged, nil); !errors.Is(err, errJWTSecretUnavailable) {
		t.Fatalf("a token signed with an empty secret: %v, want %v", err, errJWTSecretUnavailable)
	}
}

func TestOIDCLoginIsUnavailableWithoutTheJWTSecret(t *testing.T) {
	_, err := oidcCookieKey(NewJWTSecret(nil))

	var refusal oidcRefusal
	if !errors.As(err, &refusal) || refusal.outcome != OIDCUnavailable {
		t.Fatalf("cookie key without a JWT secret: %v, want an %q refusal", err, OIDCUnavailable)
	}
}

func encryptedAPIDB(t *testing.T) (*db.Database, *keymanager.Manager) {
	t.Helper()

	dir := t.TempDir()
	keys := keymanager.New(config.Encryption{Key: config.EncryptionKey{Type: config.KeyTypeFile, FilePath: filepath.Join(dir, "encryption.key")}}, dir)

	database, err := db.NewDatabaseWithoutRaft(t.Context(), filepath.Join(dir, "ella.db"), db.WithClusterKeys(keys))
	if err != nil {
		t.Fatalf("db: %v", err)
	}

	t.Cleanup(func() { _ = database.Close() })

	keys.Attach(database, nil)

	return database, keys
}

func TestCredentialReadBackOnAnEncryptedDatabase(t *testing.T) {
	database, keys := encryptedAPIDB(t)
	ctx := t.Context()

	profile, err := database.GetProfile(ctx, db.InitialProfileName)
	if err != nil {
		t.Fatal(err)
	}

	const imsi, ki, opc = "001010000000001", "465b5ce8b199b49faa5f0a2ee238a6bc", "cd63cb71954a9f4e48a5994e37a02baf"

	if err := database.CreateSubscriber(ctx, &db.Subscriber{Imsi: imsi, SequenceNumber: "000000000020", PermanentKey: ki, Opc: opc, ProfileID: profile.ID}); err != nil {
		t.Fatal(err)
	}

	hnKeys, err := database.ListHomeNetworkKeys(ctx)
	if err != nil || len(hnKeys) != 1 {
		t.Fatalf("home network keys = %+v, %v", hnKeys, err)
	}

	credentials := func() *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/subscribers/"+imsi+"/credentials", nil)
		req.SetPathValue("imsi", imsi)

		rec := httptest.NewRecorder()
		GetSubscriberCredentials(database).ServeHTTP(rec, req)

		return rec
	}

	privateKey := func() *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/operator/home-network-keys/"+hnKeys[0].ID+"/private-key", nil)
		req.SetPathValue("id", hnKeys[0].ID)

		rec := httptest.NewRecorder()
		GetHomeNetworkKeyPrivateKey(database).ServeHTTP(rec, req)

		return rec
	}

	var got struct {
		Result SubscriberCredentials `json:"result"`
	}

	rec := credentials()
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || got.Result.Key != ki || got.Result.Opc != opc {
		t.Fatalf("credentials = %d %s", rec.Code, rec.Body.String())
	}

	var key struct {
		Result HomeNetworkKeyPrivateKeyResponse `json:"result"`
	}

	rec = privateKey()
	if err := json.Unmarshal(rec.Body.Bytes(), &key); err != nil || rec.Code != http.StatusOK || key.Result.PrivateKey != hnKeys[0].PrivateKey {
		t.Fatalf("private key = %d %s", rec.Code, rec.Body.String())
	}

	keys.Keys().Lock()

	for name, rec := range map[string]*httptest.ResponseRecorder{"credentials": credentials(), "private key": privateKey()} {
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" {
			t.Fatalf("%s on a locked node = %d %s, want 503", name, rec.Code, rec.Body.String())
		}
	}

	rec = httptest.NewRecorder()
	GetOperator(database).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/operator", nil))

	var operator struct {
		Result GetOperatorResponse `json:"result"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &operator); err != nil || rec.Code != http.StatusOK || len(operator.Result.HomeNetworkKeys) != 1 || operator.Result.HomeNetworkKeys[0].PublicKey != "" {
		t.Fatalf("operator on a locked node = %d %s", rec.Code, rec.Body.String())
	}

	req := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/v1/operator/home-network-keys/"+hnKeys[0].ID, nil)
	req.SetPathValue("id", hnKeys[0].ID)

	rec = httptest.NewRecorder()
	DeleteHomeNetworkKey(database).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("delete a home network key on a locked node = %d %s", rec.Code, rec.Body.String())
	}
}

func TestOIDCSettingsCannotChangeWhileTheClientSecretIsLocked(t *testing.T) {
	database, _ := lockedAuthDB(t)
	live := oidc.NewLive(database, db.OIDC{Enabled: true, ClientSecretLocked: true})

	body, err := json.Marshal(UpdateOIDCParams{SessionLifetimeSeconds: int64(time.Hour / time.Second)})
	if err != nil {
		t.Fatal(err)
	}

	rec, resp := serve(t, UpdateOIDC(live), httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/v1/settings/oidc", bytes.NewReader(body)))
	if rec.Code != http.StatusServiceUnavailable || resp.Error != "The encryption keys are locked" {
		t.Fatalf("update = %d %q, want 503 locked", rec.Code, resp.Error)
	}

	if !oidcResponse(live.Get()).ClientSecretSet {
		t.Fatal("a locked client secret is reported as not set")
	}

	if _, err := live.Client(t.Context(), time.Now); !errors.Is(err, oidc.ErrSecretLocked) {
		t.Fatalf("OIDC client with a locked secret: %v, want %v", err, oidc.ErrSecretLocked)
	}
}

func TestBGPPeersCarryWhetherTheirPasswordIsAvailable(t *testing.T) {
	peers := DBPeersToBGPPeers([]db.BGPPeer{
		{ID: 1, Address: "192.0.2.1", RemoteAS: 65001, Password: "pw"},
		{ID: 2, Address: "192.0.2.2", RemoteAS: 65001, PasswordUnavailable: true},
	})

	if len(peers) != 2 || peers[0].Password != "pw" || peers[0].PasswordUnavailable || !peers[1].PasswordUnavailable {
		t.Fatalf("peers = %+v", peers)
	}
}
