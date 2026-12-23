// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/types"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/encryption"
	dto "github.com/prometheus/client_model/go"
)

const (
	testKi  = "465b5ce8b199b49faa5f0a2ee238a6bc"
	testOPc = "cd63cb71954a9f4e48a5994e37a02baf"
)

func newEncryptedDatabase(t *testing.T) (*Database, *fakeClusterKeys) {
	t.Helper()

	keys := newFakeClusterKeys(t)
	database := newDatabaseAtVersion(t, SchemaVersion())
	database.clusterKeys = keys
	keys.db = func() *Database { return database }

	if err := database.Initialize(t.Context()); err != nil {
		t.Fatalf("initialize: %v", err)
	}

	return database, keys
}

type secretFixture struct {
	db           *Database
	imsi         string
	otherIMSI    string
	oidcSecret   string
	bgpPassword  string
	bgpPeerID    int
	otherPeerID  int
	profileBHex  string
	operatorCode string
}

func writeEverySecret(t *testing.T, database *Database) secretFixture {
	t.Helper()

	ctx := t.Context()
	f := secretFixture{db: database, imsi: "001010000000001", otherIMSI: "001010000000002", oidcSecret: "the-oidc-client-secret", bgpPassword: "the-bgp-password"}

	profile, err := database.GetProfile(ctx, InitialProfileName)
	if err != nil {
		t.Fatalf("get profile: %v", err)
	}

	for _, imsi := range []string{f.imsi, f.otherIMSI} {
		if err := database.CreateSubscriber(ctx, &Subscriber{Imsi: imsi, SequenceNumber: "000000000020", PermanentKey: testKi, Opc: testOPc, ProfileID: profile.ID}); err != nil {
			t.Fatalf("create subscriber %s: %v", imsi, err)
		}
	}

	f.operatorCode = "00112233445566778899aabbccddeeff"
	if err := database.UpdateOperatorCode(ctx, f.operatorCode); err != nil {
		t.Fatalf("update operator code: %v", err)
	}

	profileB, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	f.profileBHex = hex.EncodeToString(profileB.Bytes())
	if err := database.CreateHomeNetworkKey(ctx, &HomeNetworkKey{ID: "01890000-0000-7000-8000-0000000000b1", KeyIdentifier: 1, Scheme: "B", PrivateKey: f.profileBHex}); err != nil {
		t.Fatalf("create home network key: %v", err)
	}

	if err := database.UpdateOIDC(ctx, OIDC{ClientSecret: f.oidcSecret, Scopes: []string{"openid", "email"}, SessionLifetime: time.Hour, GroupRoles: []GroupRole{}}); err != nil {
		t.Fatalf("update OIDC: %v", err)
	}

	if err := database.PutGeneratedSEPPIdentity(ctx, 1); err != nil {
		t.Fatalf("generate a SEPP identity: %v", err)
	}

	for _, address := range []string{"192.0.2.1", "192.0.2.2"} {
		peer := &BGPPeer{Address: address, RemoteAS: 65001, HoldTime: 90, Password: f.bgpPassword}
		if err := database.CreateBGPPeer(ctx, peer); err != nil {
			t.Fatalf("create BGP peer: %v", err)
		}

		if f.bgpPeerID == 0 {
			f.bgpPeerID = peer.ID
		} else {
			f.otherPeerID = peer.ID
		}
	}

	return f
}

type storedValue struct {
	kind  string
	value []byte
}

func storedValues(t *testing.T, database *Database, c secretColumn) []storedValue {
	t.Helper()

	rows, err := database.writer().QueryContext(t.Context(), "SELECT typeof("+c.Column+"), "+c.Column+" FROM "+c.Table)
	if err != nil {
		t.Fatalf("read %s: %v", c, err)
	}

	defer func() { _ = rows.Close() }()

	var out []storedValue

	for rows.Next() {
		var v storedValue
		if err := rows.Scan(&v.kind, &v.value); err != nil {
			t.Fatalf("scan %s: %v", c, err)
		}

		out = append(out, v)
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", c, err)
	}

	return out
}

func TestEverySecretColumnHoldsCiphertext(t *testing.T) {
	database, _ := newEncryptedDatabase(t)
	writeEverySecret(t, database)

	for _, c := range secretColumns {
		values := storedValues(t, database, c)
		if len(values) == 0 {
			t.Errorf("%s: no row was written", c)
		}

		for _, v := range values {
			if len(v.value) == 0 {
				continue
			}

			term, err := encryption.Term(v.value)
			if err != nil || term != 1 || v.kind != "blob" {
				t.Errorf("%s holds a %s value that is not ciphertext under term 1: term %d, %v", c, v.kind, term, err)
			}
		}
	}
}

func TestEncryptedSecretsReadBack(t *testing.T) {
	database, _ := newEncryptedDatabase(t)
	f := writeEverySecret(t, database)
	ctx := t.Context()

	creds, err := database.GetSubscriberCredentials(ctx, f.imsi)
	if err != nil || creds.PermanentKey != testKi || creds.Opc != testOPc {
		t.Fatalf("credentials = %+v, %v", creds, err)
	}

	advanced, err := database.AdvanceSubscriberSQN(ctx, f.imsi, "", "")
	if err != nil || advanced.PermanentKey != testKi || advanced.Opc != testOPc || advanced.SequenceNumber == "000000000020" {
		t.Fatalf("advanced = %+v, %v", advanced, err)
	}

	ims, err := database.AdvanceSubscriberIMSSQN(ctx, f.imsi, "", "")
	if err != nil || ims.PermanentKey != testKi || ims.Opc != testOPc {
		t.Fatalf("IMS advanced = %+v, %v", ims, err)
	}

	if code, err := database.GetOperatorCode(ctx); err != nil || code != f.operatorCode {
		t.Fatalf("operator code = %q, %v", code, err)
	}

	if op, err := database.GetOperator(ctx); err != nil || op.OperatorCode != "" {
		t.Fatalf("GetOperator = %+v, %v, want no operator code", op, err)
	}

	if key, err := database.GetHomeNetworkKeyBySchemeAndIdentifier(ctx, "B", 1); err != nil || key.PrivateKey != f.profileBHex {
		t.Fatalf("profile B key = %+v, %v", key, err)
	}

	keys, err := database.ListHomeNetworkKeys(ctx)
	if err != nil || len(keys) != 2 {
		t.Fatalf("home network keys = %+v, %v", keys, err)
	}

	for _, k := range keys {
		if _, err := k.GetPublicKey(); err != nil {
			t.Fatalf("home network key %s does not decrypt to a usable key: %v", k.ID, err)
		}
	}

	if secret, err := database.GetJWTSecret(ctx); err != nil || len(secret) != jwtSecretSize {
		t.Fatalf("JWT secret = %x, %v", secret, err)
	}

	if key, err := database.GetClusterJoinHMACKey(ctx); err != nil || len(key) != 32 {
		t.Fatalf("join HMAC key = %x, %v", key, err)
	}

	if o, err := database.GetOIDC(ctx); err != nil || o.ClientSecret != f.oidcSecret || o.ClientSecretLocked {
		t.Fatalf("OIDC = %+v, %v", o, err)
	}

	identity, err := database.GetSEPPIdentity(ctx, 1)
	if err != nil || identity.KeyUnavailable || identity.Validate() != nil {
		t.Fatalf("SEPP identity = %+v, %v", identity, err)
	}

	ca, err := database.seppCA(ctx, requireSecret)
	if err != nil || ca.Validate() != nil {
		t.Fatalf("SEPP CA = %+v, %v", ca, err)
	}

	if peer, err := database.GetBGPPeer(ctx, f.bgpPeerID); err != nil || peer.Password != f.bgpPassword || peer.PasswordUnavailable {
		t.Fatalf("BGP peer = %+v, %v", peer, err)
	}
}

func TestCommandsCarryCiphertext(t *testing.T) {
	database, _ := newEncryptedDatabase(t)
	f := writeEverySecret(t, database)
	ctx := t.Context()

	jwt, err := database.GetJWTSecret(ctx)
	if err != nil {
		t.Fatal(err)
	}

	hmacKey, err := database.GetClusterJoinHMACKey(ctx)
	if err != nil {
		t.Fatal(err)
	}

	defaultKey, err := database.GetHomeNetworkKeyBySchemeAndIdentifier(ctx, "A", 0)
	if err != nil {
		t.Fatal(err)
	}

	plaintexts := map[string]string{
		"Ki":                    testKi,
		"OPc":                   testOPc,
		"operator code":         f.operatorCode,
		"profile B key":         f.profileBHex,
		"default profile A key": defaultKey.PrivateKey,
		"OIDC client secret":    f.oidcSecret,
		"JWT secret":            base64.StdEncoding.EncodeToString(jwt),
		"join HMAC key":         base64.StdEncoding.EncodeToString(hmacKey),
		"SEPP private key":      "PRIVATE KEY",
	}

	commands := recordedCommands(t, database)
	if len(commands) == 0 || commands[0].Op != "InitializeEncryption" {
		t.Fatalf("the first command is not InitializeEncryption: %+v", commands)
	}

	var first initializeEncryptionPayload
	if err := json.Unmarshal(commands[0].Payload, &first); err != nil {
		t.Fatal(err)
	}

	if !isSealed(first.JWTSecret) || !isSealed(first.JoinHMACKey) {
		t.Fatalf("InitializeEncryption does not carry the encrypted cluster secrets: %+v", first)
	}

	for _, c := range commands {
		for name, plaintext := range plaintexts {
			if bytes.Contains(c.Payload, []byte(plaintext)) {
				t.Errorf("the %s command carries the %s in the clear", c.Op, name)
			}
		}

		switch c.Op {
		case "SetJWTSecret", "InitClusterJoinHMACKey", "CreateSubscriber", "UpdateOperatorCode", "InitializeOperator", "CreateHomeNetworkKey",
			"UpdateOIDC", "PutSEPPIdentity", "PutGeneratedSEPPIdentity", "InitSEPPCA", "ReplaceSEPPCA":
			t.Errorf("an encrypted database proposed the plaintext command %s", c.Op)
		}
	}
}

func recordedCommands(t *testing.T, database *Database) []wireCommand {
	t.Helper()

	rec := testRecorder.recordingFor(database)
	if rec == nil {
		t.Fatal("the database was not recorded")
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()

	var out []wireCommand

	for _, call := range rec.calls {
		for _, e := range call.entries {
			var batch commandBatch
			if err := json.Unmarshal(e.Data, &batch); err != nil {
				t.Fatalf("decode entry %d: %v", e.Index, err)
			}

			out = append(out, batch.Commands...)
		}
	}

	return out
}

func TestCiphertextIsBoundToItsRow(t *testing.T) {
	database, _ := newEncryptedDatabase(t)
	f := writeEverySecret(t, database)
	ctx := t.Context()

	for _, move := range []string{
		"UPDATE subscribers SET permanentKey = (SELECT permanentKey FROM subscribers WHERE imsi = '" + f.imsi + "') WHERE imsi = '" + f.otherIMSI + "'",
		"UPDATE home_network_keys SET private_key = (SELECT private_key FROM home_network_keys WHERE scheme = 'A') WHERE scheme = 'B'",
		fmt.Sprintf("UPDATE bgp_peers SET password = (SELECT password FROM bgp_peers WHERE id = %d) WHERE id = %d", f.bgpPeerID, f.otherPeerID),
	} {
		if _, err := database.writer().ExecContext(ctx, move); err != nil {
			t.Fatalf("%s: %v", move, err)
		}
	}

	before := undecryptableCount(t)

	if _, err := database.GetSubscriberCredentials(ctx, f.otherIMSI); !errors.Is(err, ErrUndecryptable) {
		t.Fatalf("credentials of the row the key was moved to: %v, want %v", err, ErrUndecryptable)
	}

	if _, err := database.AdvanceSubscriberSQN(ctx, f.otherIMSI, "", ""); !errors.Is(err, ErrUndecryptable) {
		t.Fatalf("authentication of the row the key was moved to: %v, want %v", err, ErrUndecryptable)
	}

	if _, err := database.GetSubscriberCredentials(ctx, f.imsi); err != nil {
		t.Fatalf("the original row no longer decrypts: %v", err)
	}

	if subs, _, err := database.ListSubscribersPage(ctx, nil, 1, 10); err != nil || len(subs) != 2 {
		t.Fatalf("list subscribers = %d, %v", len(subs), err)
	}

	if _, err := database.GetHomeNetworkKeyBySchemeAndIdentifier(ctx, "B", 1); !errors.Is(err, ErrUndecryptable) {
		t.Fatalf("SUCI key of the row the key was moved to: %v, want %v", err, ErrUndecryptable)
	}

	keys, err := database.ListHomeNetworkKeys(ctx)
	if err != nil || len(keys) != 2 {
		t.Fatalf("home network keys = %+v, %v", keys, err)
	}

	for _, k := range keys {
		if (k.Scheme == "B") != (k.PrivateKey == "") {
			t.Fatalf("home network key %s: the undecryptable key is not left out alone: %+v", k.ID, keys)
		}
	}

	peer, err := database.GetBGPPeer(ctx, f.otherPeerID)
	if err != nil || !peer.PasswordUnavailable || peer.Password != "" {
		t.Fatalf("BGP peer the password was moved to = %+v, %v", peer, err)
	}

	if got := undecryptableCount(t) - before; got != 5 {
		t.Fatalf("app_encryption_undecryptable_reads_total grew by %v, want 5", got)
	}
}

func TestPlaintextIsRefusedOnceEncrypted(t *testing.T) {
	database, _ := newEncryptedDatabase(t)
	f := writeEverySecret(t, database)
	ctx := t.Context()

	if state, err := database.EncryptionState(ctx); err != nil || state != KeyringEnabled {
		t.Fatalf("keyring state = %v, %v; want enabled", state, err)
	}

	attackerKey := "000102030405060708090a0b0c0d0e0f"

	for _, swap := range []string{
		"UPDATE subscribers SET permanentKey = '" + attackerKey + "' WHERE imsi = '" + f.imsi + "'",
		"UPDATE jwt_secret SET secret = x'" + strings.Repeat("5c", jwtSecretSize) + "'",
		"UPDATE home_network_keys SET private_key = '" + f.profileBHex + "' WHERE scheme = 'B'",
		fmt.Sprintf("UPDATE bgp_peers SET password = 'attacker-password' WHERE id = %d", f.bgpPeerID),
	} {
		if _, err := database.writer().ExecContext(ctx, swap); err != nil {
			t.Fatalf("%s: %v", swap, err)
		}
	}

	before := undecryptableCount(t)

	if _, err := database.GetSubscriberCredentials(ctx, f.imsi); !errors.Is(err, ErrUndecryptable) {
		t.Fatalf("credentials with a plaintext Ki = %v, want %v", err, ErrUndecryptable)
	}

	if _, err := database.AdvanceSubscriberSQN(ctx, f.imsi, "", ""); !errors.Is(err, ErrUndecryptable) {
		t.Fatalf("authentication with a plaintext Ki = %v, want %v", err, ErrUndecryptable)
	}

	if _, err := database.GetJWTSecret(ctx); !errors.Is(err, ErrUndecryptable) {
		t.Fatalf("plaintext JWT secret = %v, want %v", err, ErrUndecryptable)
	}

	if _, err := database.GetHomeNetworkKeyBySchemeAndIdentifier(ctx, "B", 1); !errors.Is(err, ErrUndecryptable) {
		t.Fatalf("plaintext SUCI key = %v, want %v", err, ErrUndecryptable)
	}

	peer, err := database.GetBGPPeer(ctx, f.bgpPeerID)
	if err != nil || !peer.PasswordUnavailable || peer.Password != "" {
		t.Fatalf("BGP peer with a plaintext password = %+v, %v", peer, err)
	}

	if got := undecryptableCount(t) - before; got != 5 {
		t.Fatalf("app_encryption_undecryptable_reads_total grew by %v, want 5", got)
	}

	if _, err := database.GetSubscriberCredentials(ctx, f.otherIMSI); err != nil {
		t.Fatalf("the untouched subscriber no longer reads: %v", err)
	}
}

func undecryptableCount(t *testing.T) float64 {
	t.Helper()

	var m dto.Metric
	if err := undecryptableReads.Write(&m); err != nil {
		t.Fatal(err)
	}

	return m.GetCounter().GetValue()
}

func TestLockedNodeCannotReadOrWriteSecrets(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	f := writeEverySecret(t, database)
	ctx := t.Context()

	before, err := database.GetSubscriber(ctx, f.imsi)
	if err != nil {
		t.Fatal(err)
	}

	keys.Keys().Lock()

	locked := map[string]error{}

	_, locked["credentials"] = database.GetSubscriberCredentials(ctx, f.imsi)
	_, locked["authentication"] = database.AdvanceSubscriberSQN(ctx, f.imsi, "", "")
	_, locked["IMS authentication"] = database.AdvanceSubscriberIMSSQN(ctx, f.imsi, "", "")
	_, locked["operator code"] = database.GetOperatorCode(ctx)
	_, locked["SUCI key"] = database.GetHomeNetworkKeyBySchemeAndIdentifier(ctx, "B", 1)
	_, locked["JWT secret"] = database.GetJWTSecret(ctx)
	_, locked["join HMAC key"] = database.GetClusterJoinHMACKey(ctx)
	locked["create subscriber"] = database.CreateSubscriber(ctx, &Subscriber{Imsi: "001010000000003", SequenceNumber: "000000000020", PermanentKey: testKi, Opc: testOPc, ProfileID: before.ProfileID})
	locked["create BGP peer"] = database.CreateBGPPeer(ctx, &BGPPeer{Address: "192.0.2.3", RemoteAS: 65001, HoldTime: 90, Password: "x"})
	locked["set JWT secret"] = database.SetJWTSecret(ctx, bytes.Repeat([]byte{1}, 32))

	for what, err := range locked {
		if !errors.Is(err, encryption.ErrLocked) {
			t.Errorf("%s on a locked node: %v, want %v", what, err, encryption.ErrLocked)
		}
	}

	after, err := database.GetSubscriber(ctx, f.imsi)
	if err != nil || after.SequenceNumber != before.SequenceNumber {
		t.Fatalf("a locked node advanced the sequence number from %s to %+v, %v", before.SequenceNumber, after, err)
	}

	if keys, err := database.ListHomeNetworkKeys(ctx); err != nil || len(keys) != 2 || keys[0].PrivateKey != "" || keys[1].PrivateKey != "" {
		t.Fatalf("home network keys on a locked node = %+v, %v", keys, err)
	}

	if o, err := database.GetOIDC(ctx); err != nil || !o.ClientSecretLocked || o.ClientSecret != "" {
		t.Fatalf("OIDC on a locked node = %+v, %v", o, err)
	}

	if identity, err := database.GetSEPPIdentity(ctx, 1); err != nil || !identity.KeyUnavailable || identity.KeyPEM != "" {
		t.Fatalf("SEPP identity on a locked node = %+v, %v", identity, err)
	}

	if peers, err := database.ListAllBGPPeers(ctx); err != nil || len(peers) != 2 || !peers[0].PasswordUnavailable {
		t.Fatalf("BGP peers on a locked node = %+v, %v", peers, err)
	}

	if err := database.CreateBGPPeer(ctx, &BGPPeer{Address: "192.0.2.4", RemoteAS: 65001, HoldTime: 90}); err != nil {
		t.Fatalf("a locked node cannot create a BGP peer without a password: %v", err)
	}

	if err := keys.Unlock(ctx); err != nil {
		t.Fatal(err)
	}

	if _, err := database.AdvanceSubscriberSQN(ctx, f.imsi, "", ""); err != nil {
		t.Fatalf("authentication after unlocking: %v", err)
	}
}

func TestAnUninitializedDatabaseKeepsPlaintext(t *testing.T) {
	for _, version := range []int{encryptionSchema - 1, SchemaVersion()} {
		t.Run(fmt.Sprintf("schema %d", version), func(t *testing.T) {
			database := newDatabaseAtVersion(t, version)
			ctx := t.Context()

			if err := database.Initialize(ctx); err != nil {
				t.Fatal(err)
			}

			profile, err := database.GetProfile(ctx, InitialProfileName)
			if err != nil {
				t.Fatal(err)
			}

			if err := database.CreateSubscriber(ctx, &Subscriber{Imsi: "001010000000001", SequenceNumber: "000000000020", PermanentKey: testKi, Opc: testOPc, ProfileID: profile.ID}); err != nil {
				t.Fatal(err)
			}

			peer := &BGPPeer{Address: "192.0.2.1", RemoteAS: 65001, HoldTime: 90, Password: "pw"}
			if err := database.CreateBGPPeer(ctx, peer); err != nil {
				t.Fatal(err)
			}

			for _, c := range []secretColumn{permanentKeyColumn, opcColumn, operatorCodeColumn, homeNetworkKeyColumn, bgpPasswordColumn} {
				for _, v := range storedValues(t, database, c) {
					if v.kind != "text" {
						t.Errorf("%s holds a %s value on an uninitialized database", c, v.kind)
					}
				}
			}

			advanced, err := database.AdvanceSubscriberSQN(ctx, "001010000000001", "", "")
			if err != nil || advanced.PermanentKey != testKi || advanced.Opc != testOPc {
				t.Fatalf("advanced = %+v, %v", advanced, err)
			}

			if got, err := database.GetBGPPeer(ctx, peer.ID); err != nil || got.Password != "pw" {
				t.Fatalf("BGP peer = %+v, %v", got, err)
			}

			if _, err := database.GetJWTSecret(ctx); err != nil {
				t.Fatal(err)
			}

			for _, c := range recordedCommands(t, database) {
				if strings.HasSuffix(c.Op, "Encrypted") {
					t.Errorf("an uninitialized database proposed %s", c.Op)
				}
			}
		})
	}
}

func TestAppliesRefusePlaintextSecretsOnceEncrypted(t *testing.T) {
	database, _ := newEncryptedDatabase(t)
	ctx := t.Context()

	profile, err := database.GetProfile(ctx, InitialProfileName)
	if err != nil {
		t.Fatal(err)
	}

	for op, payload := range map[string]any{
		"CreateSubscriber":   &Subscriber{ID: "01890000-0000-7000-8000-0000000000c1", Imsi: "001010000000009", SequenceNumber: "000000000020", PermanentKey: testKi, Opc: testOPc, ProfileID: profile.ID},
		"SetJWTSecret":       &bytesPayload{Value: bytes.Repeat([]byte{1}, 32)},
		"UpdateOperatorCode": &Operator{OperatorCode: "00112233445566778899aabbccddeeff"},
		"UpdateOIDC":         &OIDC{ClientSecret: "plain", Scopes: []string{"openid", "email"}, SessionLifetime: time.Hour, GroupRoles: []GroupRole{}},
	} {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := database.proposeCommand(ctx, op, body); !errors.Is(err, ErrStaleDataKey) || errors.Is(err, ErrInvalidCommand) {
			t.Errorf("%s with a plaintext secret: %v, want %v", op, err, ErrStaleDataKey)
		}
	}
}

func TestStaleDataKeysAreRetriedAfterReloadingTheKeys(t *testing.T) {
	database, keys := newEncryptedDatabase(t)

	calls := 0

	err := database.withSealer(t.Context(), func(sealer) error {
		calls++
		if calls == 1 {
			return fmt.Errorf("propose: %w", ErrStaleDataKey)
		}

		return nil
	})
	if err != nil || calls != 2 || keys.unlocks != 1 {
		t.Fatalf("err %v after %d calls and %d reloads, want success after 2 calls and 1 reload", err, calls, keys.unlocks)
	}

	calls = 0

	err = database.withSealer(t.Context(), func(sealer) error {
		calls++
		return ErrStaleDataKey
	})
	if !errors.Is(err, ErrStaleDataKey) || calls != staleKeyRetries+1 {
		t.Fatalf("err %v after %d calls, want %v after %d", err, calls, ErrStaleDataKey, staleKeyRetries+1)
	}
}

var decryptingFuncs = map[string]bool{
	"db.Database.keys": true, "db.Database.decrypt": true, "db.Database.openSecret": true, "db.Database.openText": true,
	"db.Database.openSecretText": true, "db.Database.sealer": true, "db.Database.withSealer": true,
}

func decryptingUse(obj types.Object) string {
	if obj == nil || obj.Pkg() == nil {
		return ""
	}

	if v, ok := obj.(*types.Var); ok {
		if v.IsField() && v.Name() == "clusterKeys" && v.Pkg().Path() == modulePath+"/internal/db" {
			return "Database.clusterKeys"
		}

		return ""
	}

	fn, ok := obj.(*types.Func)
	if !ok {
		return ""
	}

	switch {
	case fn.Pkg().Path() == modulePath+"/internal/encryption" && fn.Name() != "Term":
		return shortFuncName(fn)
	case decryptingFuncs[shortFuncName(fn)]:
		return shortFuncName(fn)
	}

	return ""
}

func TestAppliesNeverDecrypt(t *testing.T) {
	p := loadLintProgram(t)

	var (
		violations []string
		checks     int
	)

	for _, r := range p.reachable(p.applyRoots()) {
		if r.fn.name == "db.requireSealed" {
			checks++
		}

		ast.Inspect(r.fn.decl.Body, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}

			if what := decryptingUse(r.fn.pkg.info.Uses[id]); what != "" {
				violations = append(violations, fmt.Sprintf("%s: %s uses %s, reached from a registered apply function: %s",
					p.fset.Position(id.Pos()), r.fn.name, what, strings.Join(r.path, " -> ")))
			}

			return true
		})
	}

	if checks == 0 {
		t.Fatal("no apply function reaches requireSealed; the scan is broken")
	}

	sort.Strings(violations)

	for _, v := range violations {
		t.Error(v)
	}

	if len(violations) > 0 {
		t.Log("applies run on locked followers too: check ciphertext with encryption.Term and requireSealed, and decrypt only on the node that reads")
	}
}

func TestTheEncryptionStateIsCachedAndFollowsInitialization(t *testing.T) {
	database := newDatabaseAtVersion(t, SchemaVersion())
	keys := newFakeClusterKeys(t)
	database.clusterKeys = keys
	keys.db = func() *Database { return database }
	ctx := t.Context()

	if on, err := database.encryptionInitialized(ctx); err != nil || on {
		t.Fatalf("a new database is initialized: %v, %v", on, err)
	}

	if _, state := database.encryption.load(); state != encryptionOff {
		t.Fatalf("the uninitialized state is not cached: %d", state)
	}

	sealed, keyring, err := encryption.Initialize(keys.key)
	if err != nil {
		t.Fatal(err)
	}

	keys.keys.Install(keyring)

	body, err := json.Marshal(&initializeEncryptionPayload{
		Fingerprint: sealed.Wrap.Fingerprint, KeyType: sealed.Wrap.Type, Mechanism: sealed.Wrap.Mechanism,
		WrappedRoot: sealed.Wrap.Wrapped, KeyringID: sealed.KeyringID, Keyring: sealed.Keyring,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := database.proposeCommand(ctx, "InitializeEncryption", body); err != nil {
		t.Fatal(err)
	}

	if on, err := database.encryptionInitialized(ctx); err != nil || !on {
		t.Fatalf("an applied InitializeEncryption is not picked up: %v, %v", on, err)
	}

	if _, state := database.encryption.load(); state != encryptionOn {
		t.Fatalf("the initialized state is not cached: %d", state)
	}

	profile := &Profile{Name: "p", UeAmbrUplink: "1 Mbps", UeAmbrDownlink: "1 Mbps", Allow4G: true, Allow5G: true}
	if err := database.CreateProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}

	profile, err = database.GetProfile(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}

	if err := database.CreateSubscriber(ctx, &Subscriber{Imsi: "001010000000001", SequenceNumber: "000000000020", PermanentKey: testKi, Opc: testOPc, ProfileID: profile.ID}); err != nil {
		t.Fatalf("create a subscriber after initialization: %v", err)
	}

	for _, v := range storedValues(t, database, permanentKeyColumn) {
		if v.kind != "blob" {
			t.Fatalf("the Ki written after initialization is %s, want ciphertext", v.kind)
		}
	}

	if err := database.refreshAppliedSchema(ctx); err != nil {
		t.Fatal(err)
	}

	if _, state := database.encryption.load(); state != encryptionUnknown {
		t.Fatalf("a reopen keeps the cached encryption state: %d", state)
	}
}

func TestLockedNodeCanDeleteSecretRows(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	f := writeEverySecret(t, database)
	ctx := t.Context()

	keys.Keys().Lock()

	key, err := database.GetHomeNetworkKey(ctx, "01890000-0000-7000-8000-0000000000b1")
	if err != nil || key.Scheme != "B" || key.PrivateKey != "" {
		t.Fatalf("home network key on a locked node = %+v, %v", key, err)
	}

	if err := database.DeleteHomeNetworkKey(ctx, key.ID); err != nil {
		t.Fatalf("delete a home network key: %v", err)
	}

	if err := database.DeleteSEPPIdentity(ctx, 1); err != nil {
		t.Fatalf("delete a SEPP identity: %v", err)
	}

	if err := database.BGPPeerExists(ctx, f.bgpPeerID); err != nil {
		t.Fatalf("BGP peer existence: %v", err)
	}

	if err := database.DeleteBGPPeer(ctx, f.bgpPeerID); err != nil {
		t.Fatalf("delete a BGP peer: %v", err)
	}

	if err := database.BGPPeerExists(ctx, f.bgpPeerID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted BGP peer existence: %v, want %v", err, ErrNotFound)
	}

	if err := database.DeleteSubscriber(ctx, f.imsi); err != nil {
		t.Fatalf("delete a subscriber: %v", err)
	}
}
