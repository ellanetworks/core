// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/encryption"
)

func prepareRotation(t *testing.T, database *Database, keys *fakeClusterKeys) (KeyChange, *encryption.Keyring) {
	t.Helper()

	ctx := t.Context()

	st, err := database.EncryptionKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}

	sealed, next, upgrade, err := keys.keys.Rotate(keys.key)
	if err != nil {
		t.Fatal(err)
	}

	change, err := database.PrepareKeyChange(ctx, st, false, sealed, next, upgrade)
	if err != nil {
		t.Fatal(err)
	}

	return change, next
}

func rotateKeys(t *testing.T, database *Database, keys *fakeClusterKeys) KeyChange {
	t.Helper()

	change, next := prepareRotation(t, database, keys)

	if err := database.ChangeKeys(t.Context(), change); err != nil {
		t.Fatalf("change the keys: %v", err)
	}

	keys.keys.Install(next)

	return change
}

func reencryptAll(t *testing.T, database *Database, limit int) (ReencryptCursor, int, int) {
	t.Helper()

	var (
		cursor ReencryptCursor
		moved  int
		bad    int
	)

	for {
		next, n, undecryptable, err := database.ReencryptStale(t.Context(), cursor, limit)
		if err != nil {
			t.Fatalf("re-encrypt: %v", err)
		}

		if n == 0 {
			return next, moved, bad
		}

		moved += n - undecryptable
		bad += undecryptable
		cursor = next
	}
}

func readEverySecret(t *testing.T, f secretFixture) map[string]string {
	t.Helper()

	ctx := t.Context()
	d := f.db
	out := map[string]string{}

	for _, imsi := range []string{f.imsi, f.otherIMSI} {
		creds, err := d.GetSubscriberCredentials(ctx, imsi)
		if err != nil {
			t.Fatalf("credentials of %s: %v", imsi, err)
		}

		out["ki "+imsi], out["opc "+imsi] = creds.PermanentKey, creds.Opc
	}

	code, err := d.GetOperatorCode(ctx)
	if err != nil {
		t.Fatalf("operator code: %v", err)
	}

	out["operator code"] = code

	homeKeys, err := d.ListHomeNetworkKeys(ctx)
	if err != nil {
		t.Fatalf("home network keys: %v", err)
	}

	for _, k := range homeKeys {
		out["home network key "+k.ID] = k.PrivateKey
	}

	jwt, err := d.GetJWTSecret(ctx)
	if err != nil {
		t.Fatalf("JWT secret: %v", err)
	}

	out["jwt"] = hex.EncodeToString(jwt)

	hmacKey, err := d.GetClusterJoinHMACKey(ctx)
	if err != nil {
		t.Fatalf("join HMAC key: %v", err)
	}

	out["join hmac"] = hex.EncodeToString(hmacKey)

	o, err := d.GetOIDC(ctx)
	if err != nil {
		t.Fatalf("OIDC: %v", err)
	}

	out["oidc"] = o.ClientSecret

	identity, err := d.GetSEPPIdentity(ctx, 1)
	if err != nil || identity.KeyUnavailable {
		t.Fatalf("SEPP identity: %+v, %v", identity, err)
	}

	out["sepp identity"] = identity.KeyPEM

	ca, err := d.seppCA(ctx, requireSecret)
	if err != nil {
		t.Fatalf("SEPP CA: %v", err)
	}

	out["sepp ca"] = ca.KeyPEM

	for _, id := range []int{f.bgpPeerID, f.otherPeerID} {
		peer, err := d.GetBGPPeer(ctx, id)
		if err != nil || peer.PasswordUnavailable {
			t.Fatalf("BGP peer %d: %+v, %v", id, peer, err)
		}

		out["bgp "+peer.Address] = peer.Password
	}

	for name, v := range out {
		if v == "" {
			t.Fatalf("the %s is empty", name)
		}
	}

	return out
}

func storedTerms(t *testing.T, database *Database) map[uint32]int {
	t.Helper()

	return storedTermsOf(t, database, secretColumnsWhere(true))
}

func storedTermsOf(t *testing.T, database *Database, columns []secretColumn) map[uint32]int {
	t.Helper()

	out := map[uint32]int{}

	for _, c := range columns {
		for _, v := range storedValues(t, database, c) {
			if len(v.value) == 0 {
				continue
			}

			term, err := encryption.Term(v.value)
			if err != nil {
				t.Fatalf("%s holds a value that is not ciphertext: %v", c, err)
			}

			out[term]++
		}
	}

	return out
}

func corrupt(t *testing.T, database *Database, c secretColumn) {
	t.Helper()

	for _, v := range storedValues(t, database, c) {
		bad := slices.Clone(v.value)
		clear(bad[6:])

		if _, err := database.writer().ExecContext(t.Context(), "UPDATE "+c.Table+" SET "+c.Column+" = ? WHERE "+c.Column+" = ?", bad, v.value); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRotationReencryptionAndPruningKeepEverySecret(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	f := writeEverySecret(t, database)
	ctx := t.Context()
	before := readEverySecret(t, f)
	total := storedTerms(t, database)[1]

	change := rotateKeys(t, database, keys)
	if change.Term != 2 || len(change.Secrets) != len(resealable) {
		t.Fatalf("the rotation is to term %d and reseals %d secrets, want term 2 and %d", change.Term, len(change.Secrets), len(resealable))
	}

	st, err := database.EncryptionKeys(ctx)
	if err != nil || st.ActiveTerm != 2 || !slices.Equal(st.Terms, []uint32{1, 2}) || len(st.Upgrades) != 1 {
		t.Fatalf("keys after the rotation = term %d, terms %v, %d upgrades, %v", st.ActiveTerm, st.Terms, len(st.Upgrades), err)
	}

	if got := storedTerms(t, database); got[2] != len(resealable) || got[1] != total-len(resealable) {
		t.Fatalf("stored terms after the rotation = %v, want the %d singletons under term 2", got, len(resealable))
	}

	if after := readEverySecret(t, f); !maps.Equal(after, before) {
		t.Fatalf("the secrets changed with the rotation:\n before %v\n after  %v", before, after)
	}

	if err := database.ChangeKeys(ctx, change); !errors.Is(err, ErrKeysChanged) {
		t.Fatalf("the same change twice = %v, want %v", err, ErrKeysChanged)
	}

	if n, err := database.StaleValues(ctx); err != nil || n != total-len(resealable) {
		t.Fatalf("stale values = %d, %v; want %d", n, err, total-len(resealable))
	}

	if unused, err := database.UnusedTerms(ctx, st); err != nil || len(unused) != 0 {
		t.Fatalf("unused terms before the re-encryption = %v, %v", unused, err)
	}

	if _, moved, bad := reencryptAll(t, database, 3); moved != total-len(resealable) || bad != 0 {
		t.Fatalf("re-encrypted %d values, %d undecryptable; want %d, 0", moved, bad, total-len(resealable))
	}

	if got := storedTerms(t, database); got[1] != 0 || got[2] != total {
		t.Fatalf("stored terms after the re-encryption = %v", got)
	}

	if after := readEverySecret(t, f); !maps.Equal(after, before) {
		t.Fatal("the secrets changed with the re-encryption")
	}

	local := secretColumnsWhere(false)

	if got := storedTermsOf(t, database, local); got[1] != 2 {
		t.Fatalf("local secrets before their re-encryption = %v, want 2 under term 1", got)
	}

	if moved, bad, err := database.ReencryptLocalSecrets(ctx); err != nil || moved != 2 || bad != 0 {
		t.Fatalf("local re-encryption = %d moved, %d undecryptable, %v; want 2, 0", moved, bad, err)
	}

	if got := storedTermsOf(t, database, local); got[1] != 0 || got[2] != 2 {
		t.Fatalf("local secrets after their re-encryption = %v", got)
	}

	unused, err := database.UnusedTerms(ctx, st)
	if err != nil || !slices.Equal(unused, []uint32{1}) {
		t.Fatalf("unused terms = %v, %v; want [1]", unused, err)
	}

	sealed, err := keys.keys.Prune(keys.key, unused)
	if err != nil {
		t.Fatal(err)
	}

	if err := database.PruneTerms(ctx, st, sealed, unused); err != nil {
		t.Fatalf("prune: %v", err)
	}

	if err := database.PruneTerms(ctx, st, sealed, unused); !errors.Is(err, ErrKeysChanged) {
		t.Fatalf("the same prune twice = %v, want %v", err, ErrKeysChanged)
	}

	pruned, err := database.EncryptionKeys(ctx)
	if err != nil || !slices.Equal(pruned.Terms, []uint32{2}) {
		t.Fatalf("terms after pruning = %v, %v", pruned.Terms, err)
	}

	keyring, err := encryption.Unlock(keys.key, pruned.Wraps, pruned.Keyring, pruned.KeyringID)
	if err != nil || !slices.Equal(keyring.Terms(), []uint32{2}) {
		t.Fatalf("the pruned keyring does not unlock to term 2 alone: %v", err)
	}

	keys.keys.Install(keyring)

	if after := readEverySecret(t, f); !maps.Equal(after, before) {
		t.Fatal("the secrets changed with the pruning")
	}
}

func TestRotationLeavesTheUpgradeEntryForTwoMinutes(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	ctx := t.Context()

	rotateKeys(t, database, keys)

	if err := database.ForgetUpgrades(ctx, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	if st, err := database.EncryptionKeys(ctx); err != nil || len(st.Upgrades) != 1 {
		t.Fatalf("upgrade entries before the grace period = %d, %v; want 1", len(st.Upgrades), err)
	}

	if err := database.ForgetUpgrades(ctx, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if st, err := database.EncryptionKeys(ctx); err != nil || len(st.Upgrades) != 0 {
		t.Fatalf("upgrade entries after the grace period = %d, %v; want none", len(st.Upgrades), err)
	}
}

func TestTheUpgradeEntryStaysUntilEveryMemberHoldsTheTerm(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	ctx := t.Context()

	addMember(t, database, "2")
	addMember(t, database, "3")

	for _, node := range []string{"2", "3"} {
		if err := database.SetClusterMemberLocalTerm(ctx, node, 1); err != nil {
			t.Fatal(err)
		}
	}

	rotateKeys(t, database, keys)

	if err := database.SetClusterMemberLocalTerm(ctx, "2", 2); err != nil {
		t.Fatal(err)
	}

	if err := database.ForgetUpgrades(ctx, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if st, err := database.EncryptionKeys(ctx); err != nil || len(st.Upgrades) != 1 {
		t.Fatalf("upgrade entries while member 3 holds term 1 = %d, %v; want 1", len(st.Upgrades), err)
	}

	if err := database.SetClusterMemberLocalTerm(ctx, "3", 2); err != nil {
		t.Fatal(err)
	}

	if err := database.ForgetUpgrades(ctx, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	if st, err := database.EncryptionKeys(ctx); err != nil || len(st.Upgrades) != 1 {
		t.Fatalf("upgrade entries before the grace period = %d, %v; want 1", len(st.Upgrades), err)
	}

	if err := database.ForgetUpgrades(ctx, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if st, err := database.EncryptionKeys(ctx); err != nil || len(st.Upgrades) != 0 {
		t.Fatalf("upgrade entries once every member holds term 2 = %d, %v; want none", len(st.Upgrades), err)
	}
}

func TestARotationFromStaleKeysIsRefused(t *testing.T) {
	database, keys := newEncryptedDatabase(t)

	stale, _ := prepareRotation(t, database, keys)
	rotateKeys(t, database, keys)

	if err := database.ChangeKeys(t.Context(), stale); !errors.Is(err, ErrKeysChanged) {
		t.Fatalf("a rotation from a stale keyring = %v, want %v", err, ErrKeysChanged)
	}
}

func TestReencryptionKeepsAValueChangedMeanwhile(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	f := writeEverySecret(t, database)
	ctx := t.Context()

	rotateKeys(t, database, keys)

	subscriber, err := database.GetSubscriber(ctx, f.imsi)
	if err != nil {
		t.Fatal(err)
	}

	sealed, err := keys.keys.Encrypt([]byte(testKi), permanentKeyColumn.at(subscriber.ID))
	if err != nil {
		t.Fatal(err)
	}

	updated, err := opReencrypt.Invoke(ctx, database, &reencryptPayload{Values: []ReencryptedValue{{
		Table: permanentKeyColumn.Table, Column: permanentKeyColumn.Column, Row: subscriber.ID,
		Old: []byte("not the stored value"), New: sealed,
	}}})
	if err != nil || updated != 0 {
		t.Fatalf("re-encrypting a value that changed meanwhile updated %d rows, %v", updated, err)
	}
}

func TestReencryptionRefusesPlaintextAndUnknownColumns(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	ctx := t.Context()

	rotateKeys(t, database, keys)

	for name, v := range map[string]ReencryptedValue{
		"plaintext":     {Table: jwtSecretColumn.Table, Column: jwtSecretColumn.Column, Old: []byte{1}, New: []byte("plaintext")},
		"not a secret":  {Table: UsersTableName, Column: "email", Old: []byte{1}, New: goldenSealed(2, 1)},
		"unknown term":  {Table: jwtSecretColumn.Table, Column: jwtSecretColumn.Column, Old: []byte{1}, New: goldenSealed(9, 1)},
		"malformed row": {Table: bgpPasswordColumn.Table, Column: bgpPasswordColumn.Column, Row: "x", Old: []byte{1}, New: goldenSealed(2, 1)},
		"empty new":     {Table: jwtSecretColumn.Table, Column: jwtSecretColumn.Column, Old: []byte{1}},
		"empty old":     {Table: jwtSecretColumn.Table, Column: jwtSecretColumn.Column, New: goldenSealed(2, 1)},
	} {
		_, err := opReencrypt.Invoke(ctx, database, &reencryptPayload{Values: []ReencryptedValue{v}})
		if !errors.Is(err, ErrInvalidCommand) && !errors.Is(err, ErrStaleDataKey) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}
}

func TestReencryptionResumesAfterACrash(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	f := writeEverySecret(t, database)
	ctx := t.Context()
	before := readEverySecret(t, f)

	rotateKeys(t, database, keys)

	stale, err := database.StaleValues(ctx)
	if err != nil || stale < 3 {
		t.Fatalf("stale values = %d, %v", stale, err)
	}

	if _, n, _, err := database.ReencryptStale(ctx, ReencryptCursor{}, 2); err != nil || n != 2 {
		t.Fatalf("first batch = %d, %v", n, err)
	}

	st, err := database.EncryptionKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}

	sealed, err := keys.keys.Prune(keys.key, []uint32{1})
	if err != nil {
		t.Fatal(err)
	}

	if err := database.PruneTerms(ctx, st, sealed, []uint32{1}); !errors.Is(err, ErrKeysChanged) {
		t.Fatalf("pruning a term still in use = %v, want %v", err, ErrKeysChanged)
	}

	if _, moved, _ := reencryptAll(t, database, 200); moved != stale-2 {
		t.Fatalf("the restarted job re-encrypted %d values, want %d", moved, stale-2)
	}

	if n, err := database.StaleValues(ctx); err != nil || n != 0 {
		t.Fatalf("stale values after the restarted job = %d, %v", n, err)
	}

	if after := readEverySecret(t, f); !maps.Equal(after, before) {
		t.Fatal("the secrets changed")
	}
}

func TestUndecryptableSecretsDoNotBlockRotation(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	f := writeEverySecret(t, database)
	ctx := t.Context()

	oidc := OIDC{
		Enabled: true, ExternalURL: "https://core.example.com", Issuer: "https://idp.example.com", ClientID: "core",
		ClientSecret: f.oidcSecret, DisplayName: "IdP", Scopes: []string{"openid", "email"}, SessionLifetime: time.Hour,
		GroupRoles: []GroupRole{},
	}

	if err := database.UpdateOIDC(ctx, oidc); err != nil {
		t.Fatal(err)
	}

	jwt, err := database.GetJWTSecret(ctx)
	if err != nil {
		t.Fatal(err)
	}

	hmacKey, err := database.GetClusterJoinHMACKey(ctx)
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range []secretColumn{jwtSecretColumn, joinHMACColumn, clientSecretColumn, operatorCodeColumn} {
		corrupt(t, database, c)
	}

	change := rotateKeys(t, database, keys)

	if newJWT, err := database.GetJWTSecret(ctx); err != nil || len(newJWT) != jwtSecretSize || slices.Equal(newJWT, jwt) {
		t.Fatalf("JWT secret after the rotation = %x, %v; want a new one", newJWT, err)
	}

	if newHMAC, err := database.GetClusterJoinHMACKey(ctx); err != nil || len(newHMAC) != 32 || slices.Equal(newHMAC, hmacKey) {
		t.Fatalf("join HMAC key after the rotation = %x, %v; want a new one", newHMAC, err)
	}

	if o, err := database.GetOIDC(ctx); err != nil || o.Enabled || o.ClientSecret != "" || o.ClientSecretLocked {
		t.Fatalf("OIDC after the rotation = enabled %v, secret %q, %v; want it cleared and off", o.Enabled, o.ClientSecret, err)
	}

	for _, v := range storedValues(t, database, operatorCodeColumn) {
		if term, err := encryption.Term(v.value); err != nil || term != 1 {
			t.Fatalf("the undecryptable operator code moved to term %d, %v", term, err)
		}
	}

	if len(change.Secrets) != len(resealable)-1 {
		t.Fatalf("%d secrets resealed, want all but the operator code", len(change.Secrets))
	}

	if _, _, bad := reencryptAll(t, database, 200); bad != 1 {
		t.Fatalf("%d undecryptable values, want the operator code", bad)
	}
}

func TestReencryptionPagesPastUndecryptableRows(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	f := writeEverySecret(t, database)
	ctx := t.Context()

	corrupt(t, database, permanentKeyColumn)

	rotateKeys(t, database, keys)

	cursor, _, bad := reencryptAll(t, database, 1)
	if bad != 2 || cursor.column != len(secretColumnsWhere(true)) {
		t.Fatalf("paged to column %d past %d undecryptable rows; want the end past 2", cursor.column, bad)
	}

	if got := storedTerms(t, database); got[1] != 2 {
		t.Fatalf("stored terms = %v, want the 2 undecryptable keys left under term 1", got)
	}

	if _, err := database.GetSubscriberCredentials(ctx, f.imsi); !errors.Is(err, ErrUndecryptable) {
		t.Fatalf("credentials of an undecryptable subscriber = %v, want %v", err, ErrUndecryptable)
	}
}

func TestRotationIsRefusedDuringAKeyChangeOrMigration(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	ctx := t.Context()

	change, _ := prepareRotation(t, database, keys)

	if _, err := database.writer().ExecContext(ctx, "INSERT INTO "+EncryptionRootWrapsTableName+" (fingerprint, keyType, mechanism, wrappedRoot) VALUES ('other', 'file', 'aes-gcm', x'01')"); err != nil {
		t.Fatal(err)
	}

	if err := database.ChangeKeys(ctx, change); !errors.Is(err, ErrKeyChange) {
		t.Fatalf("a rotation with two cluster keys = %v, want %v", err, ErrKeyChange)
	}

	if _, err := database.writer().ExecContext(ctx, "DELETE FROM "+EncryptionRootWrapsTableName+" WHERE fingerprint = 'other'"); err != nil {
		t.Fatal(err)
	}

	if _, err := database.writer().ExecContext(ctx, "UPDATE "+EncryptionKeyringTableName+" SET state = 'migrating'"); err != nil {
		t.Fatal(err)
	}

	if err := database.ChangeKeys(ctx, change); !errors.Is(err, ErrEncryptionMigrating) {
		t.Fatalf("a rotation during the migration = %v, want %v", err, ErrEncryptionMigrating)
	}

	st, err := database.EncryptionKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}

	sealed, next, upgrade, err := keys.keys.Rotate(keys.key)
	if err != nil {
		t.Fatal(err)
	}

	defer next.Zeroize()

	if _, err := database.PrepareKeyChange(ctx, st, false, sealed, next, upgrade); !errors.Is(err, ErrEncryptionMigrating) {
		t.Fatalf("preparing a rotation during the migration = %v, want %v", err, ErrEncryptionMigrating)
	}
}

func TestALockedNodeCannotPrepareARotationOrReencrypt(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	ctx := t.Context()

	st, err := database.EncryptionKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}

	sealed, next, upgrade, err := keys.keys.Rotate(keys.key)
	if err != nil {
		t.Fatal(err)
	}

	defer next.Zeroize()

	keys.keys.Lock()

	if _, err := database.PrepareKeyChange(ctx, st, false, sealed, next, upgrade); !errors.Is(err, encryption.ErrLocked) {
		t.Fatalf("PrepareKeyChange while locked = %v, want %v", err, encryption.ErrLocked)
	}

	if _, _, _, err := database.ReencryptStale(ctx, ReencryptCursor{}, 10); !errors.Is(err, encryption.ErrLocked) {
		t.Fatalf("ReencryptStale while locked = %v, want %v", err, encryption.ErrLocked)
	}
}

func pruneOldTerms(t *testing.T, database *Database, keys *fakeClusterKeys, remove []uint32) error {
	t.Helper()

	st, err := database.EncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	sealed, err := keys.keys.Prune(keys.key, remove)
	if err != nil {
		t.Fatal(err)
	}

	if err := database.PruneTerms(t.Context(), st, sealed, remove); err != nil {
		return err
	}

	pruned, err := database.EncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	keyring, err := encryption.Unlock(keys.key, pruned.Wraps, pruned.Keyring, pruned.KeyringID)
	if err != nil {
		t.Fatal(err)
	}

	keys.keys.Install(keyring)

	return nil
}

func unusedTerms(t *testing.T, database *Database) []uint32 {
	t.Helper()

	st, err := database.EncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	unused, err := database.UnusedTerms(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}

	return unused
}

func addMember(t *testing.T, database *Database, nodeID string) {
	t.Helper()

	if err := database.UpsertClusterMember(t.Context(), &ClusterMember{NodeID: nodeID, APIAddress: "https://10.0.0." + nodeID + ":5002"}); err != nil {
		t.Fatal(err)
	}
}

func TestAMemberDownAcrossARotationKeepsItsLocalSecrets(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	f := writeEverySecret(t, database)
	ctx := t.Context()
	before := readEverySecret(t, f)

	addMember(t, database, "2")

	if term, ok, err := database.LocalSecretsTerm(ctx); err != nil || !ok || term != 1 {
		t.Fatalf("local secrets term = %d, %v, %v; want 1", term, ok, err)
	}

	if err := database.SetClusterMemberLocalTerm(ctx, "2", 1); err != nil {
		t.Fatal(err)
	}

	rotateKeys(t, database, keys)
	reencryptAll(t, database, 200)

	if unused := unusedTerms(t, database); len(unused) != 0 {
		t.Fatalf("unused terms while member 2 still uses term 1 = %v", unused)
	}

	if err := pruneOldTerms(t, database, keys, []uint32{1}); !errors.Is(err, ErrKeysChanged) {
		t.Fatalf("pruning a term a member still uses = %v, want %v", err, ErrKeysChanged)
	}

	if moved, _, err := database.ReencryptLocalSecrets(ctx); err != nil || moved != 2 {
		t.Fatalf("the returning member re-encrypts %d values, %v; want 2", moved, err)
	}

	term, ok, err := database.LocalSecretsTerm(ctx)
	if err != nil || !ok || term != 2 {
		t.Fatalf("local secrets term after the re-encryption = %d, %v, %v; want 2", term, ok, err)
	}

	if err := database.SetClusterMemberLocalTerm(ctx, "2", term); err != nil {
		t.Fatal(err)
	}

	if unused := unusedTerms(t, database); !slices.Equal(unused, []uint32{1}) {
		t.Fatalf("unused terms after member 2 reports = %v, want [1]", unused)
	}

	if err := pruneOldTerms(t, database, keys, []uint32{1}); err != nil {
		t.Fatalf("prune: %v", err)
	}

	if after := readEverySecret(t, f); !maps.Equal(after, before) {
		t.Fatal("the secrets changed")
	}
}

func TestRemovingAMemberUnblocksThePrune(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	ctx := t.Context()

	addMember(t, database, "2")
	addMember(t, database, "3")

	rotateKeys(t, database, keys)
	reencryptAll(t, database, 200)

	if err := database.SetClusterMemberLocalTerm(ctx, "2", 2); err != nil {
		t.Fatal(err)
	}

	if terms, err := database.ClusterMemberLocalTerms(ctx); err != nil || terms["2"] != 2 || terms["3"] != 0 {
		t.Fatalf("member terms = %v, %v", terms, err)
	}

	if unused := unusedTerms(t, database); len(unused) != 0 {
		t.Fatalf("unused terms while member 3 never reported = %v", unused)
	}

	if err := pruneOldTerms(t, database, keys, []uint32{1}); !errors.Is(err, ErrKeysChanged) {
		t.Fatalf("pruning before member 3 reports = %v, want %v", err, ErrKeysChanged)
	}

	if err := database.DeleteClusterMember(ctx, "3"); err != nil {
		t.Fatal(err)
	}

	if unused := unusedTerms(t, database); !slices.Equal(unused, []uint32{1}) {
		t.Fatalf("unused terms after removing member 3 = %v, want [1]", unused)
	}

	if err := pruneOldTerms(t, database, keys, []uint32{1}); err != nil {
		t.Fatalf("prune after removing member 3: %v", err)
	}
}

func TestUndecryptableSecretsDoNotBlockThePrune(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	f := writeEverySecret(t, database)
	ctx := t.Context()

	corrupt(t, database, permanentKeyColumn)
	corrupt(t, database, operatorCodeColumn)
	corrupt(t, database, seppCAKeyColumn)

	rotateKeys(t, database, keys)

	if _, _, bad := reencryptAll(t, database, 200); bad != 4 {
		t.Fatalf("%d undecryptable values, want 2 keys, the operator code and the SEPP CA key", bad)
	}

	if _, _, err := database.ReencryptLocalSecrets(ctx); err != nil {
		t.Fatal(err)
	}

	if unused := unusedTerms(t, database); !slices.Equal(unused, []uint32{1}) {
		t.Fatalf("unused terms with only undecryptable values left = %v, want [1]", unused)
	}

	if err := pruneOldTerms(t, database, keys, []uint32{1}); err != nil {
		t.Fatalf("prune: %v", err)
	}

	if _, err := database.GetSubscriberCredentials(ctx, f.imsi); !errors.Is(err, ErrUndecryptable) {
		t.Fatalf("credentials under a removed term = %v, want %v", err, ErrUndecryptable)
	}

	if _, err := database.GetOperatorCode(ctx); !errors.Is(err, ErrUndecryptable) {
		t.Fatalf("operator code under a removed term = %v, want %v", err, ErrUndecryptable)
	}

	if _, _, bad := reencryptAll(t, database, 200); bad != 4 {
		t.Fatalf("%d undecryptable values after the prune, want 4", bad)
	}

	if n := len(unusedTerms(t, database)); n != 0 {
		t.Fatalf("%d unused terms after the prune", n)
	}
}

func TestAPruneThatDropsAReadableValueIsRefused(t *testing.T) {
	database, keys := newEncryptedDatabase(t)
	writeEverySecret(t, database)
	ctx := t.Context()

	rotateKeys(t, database, keys)

	st, err := database.EncryptionKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}

	sealed, err := keys.keys.Prune(keys.key, []uint32{1})
	if err != nil {
		t.Fatal(err)
	}

	rows, _, err := staleRows(ctx, database.reader(), secretColumnsWhere(true), 2, ReencryptCursor{}, maxReencryptValues)
	if err != nil {
		t.Fatal(err)
	}

	p := &pruneTermsPayload{
		KeyringSum: KeyringSum(st.Keyring), Fingerprint: sealed.Wrap.Fingerprint, KeyType: sealed.Wrap.Type,
		Mechanism: sealed.Wrap.Mechanism, WrappedRoot: sealed.Wrap.Wrapped, Keyring: sealed.Keyring, Remove: []uint32{1},
	}

	for _, r := range rows[1:] {
		p.Abandoned = append(p.Abandoned, ReencryptedValue{Table: r.value.Table, Column: r.value.Column, Row: r.value.Row, Old: r.value.Old})
	}

	if _, err := opPruneTerms.Invoke(ctx, database, p); !errors.Is(err, ErrKeysChanged) {
		t.Fatalf("a prune that leaves a value out = %v, want %v", err, ErrKeysChanged)
	}

	p.Abandoned = append(p.Abandoned, p.Abandoned[0])

	if _, err := opPruneTerms.Invoke(ctx, database, p); !errors.Is(err, ErrInvalidCommand) {
		t.Fatalf("a prune that abandons a value twice = %v, want %v", err, ErrInvalidCommand)
	}
}
