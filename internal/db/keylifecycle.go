// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/pki"
	"go.uber.org/zap"
)

const (
	keyringStateMigrating = "migrating"
	maxReencryptValues    = 1000
	maxPrunedTerms        = 1 << 16

	getKeyringStateSQL      = "SELECT state FROM " + EncryptionKeyringTableName + " WHERE id = 1"
	deleteRootWrapsSQL      = "DELETE FROM " + EncryptionRootWrapsTableName
	updateKeyringSQL        = "UPDATE " + EncryptionKeyringTableName + " SET sealed = ?, activeTerm = ? WHERE id = 1"
	updateSealedKeyringSQL  = "UPDATE " + EncryptionKeyringTableName + " SET sealed = ? WHERE id = 1"
	updateRootWrapSQL       = "UPDATE " + EncryptionRootWrapsTableName + " SET wrappedRoot = ? WHERE fingerprint = ?"
	insertUpgradeTermSQL    = "INSERT INTO " + EncryptionTermsTableName + " (term, upgrade, createdAt) VALUES (?, ?, ?)"
	deleteTermSQL           = "DELETE FROM " + EncryptionTermsTableName + " WHERE term = ?"
	countUpgradesBeforeSQL  = "SELECT COUNT(*) FROM " + EncryptionTermsTableName + " WHERE upgrade IS NOT NULL AND createdAt < ? AND " + heldByEveryMemberSQL
	forgetUpgradesBeforeSQL = "UPDATE " + EncryptionTermsTableName + " SET upgrade = NULL WHERE upgrade IS NOT NULL AND createdAt < ? AND " + heldByEveryMemberSQL
	heldByEveryMemberSQL    = "term <= COALESCE((SELECT MIN(localTerm) FROM " + ClusterMembersTableName + "), term)"
	clearClientSecretSQL    = "UPDATE " + OIDCSettingsTableName + " SET clientSecret = '', enabled = FALSE WHERE clientSecret = ?"

	sealedHeaderSQLFmt    = "typeof(%[1]s) = 'blob' AND substr(%[1]s, 1, 2) = x'E101'"
	termUsageSQLFmt       = "SELECT COUNT(*) FROM %s WHERE %s AND substr(%s, 3, 4) = ?"
	staleCountSQLFmt      = "SELECT COUNT(*) FROM %s WHERE %s AND substr(%s, 3, 4) != ?"
	staleSingletonSQLFmt  = "SELECT %s FROM %s WHERE %s AND substr(%s, 3, 4) != ?"
	singletonValueSQLFmt  = "SELECT %s FROM %s WHERE %s"
	reencryptRowSQLFmt    = "UPDATE %s SET %s = ? WHERE %s = ? AND %s = ?"
	reencryptSingleSQLFmt = "UPDATE %s SET %s = ? WHERE %s = ?"
)

const (
	stalePermanentKeysSQL    = "SELECT id, permanentKey FROM " + SubscribersTableName + " WHERE typeof(permanentKey) = 'blob' AND substr(permanentKey, 1, 2) = x'E101' AND substr(permanentKey, 3, 4) != ? AND id > ? ORDER BY id LIMIT ?"
	staleOPcsSQL             = "SELECT id, opc FROM " + SubscribersTableName + " WHERE typeof(opc) = 'blob' AND substr(opc, 1, 2) = x'E101' AND substr(opc, 3, 4) != ? AND id > ? ORDER BY id LIMIT ?"
	staleHomeNetworkKeysSQL  = "SELECT id, private_key FROM " + HomeNetworkKeysTableName + " WHERE typeof(private_key) = 'blob' AND substr(private_key, 1, 2) = x'E101' AND substr(private_key, 3, 4) != ? AND id > ? ORDER BY id LIMIT ?"
	staleSEPPIdentityKeysSQL = "SELECT seppID, keyPEM FROM " + SEPPIdentitiesTableName + " WHERE typeof(keyPEM) = 'blob' AND substr(keyPEM, 1, 2) = x'E101' AND substr(keyPEM, 3, 4) != ? AND seppID > ? ORDER BY seppID LIMIT ?"
	staleBGPPasswordsSQL     = "SELECT cipherID, password FROM " + BGPPeersTableName + " WHERE typeof(password) = 'blob' AND substr(password, 1, 2) = x'E101' AND substr(password, 3, 4) != ? AND cipherID > ? ORDER BY cipherID, id LIMIT ?"
)

var staleRowsSQL = map[secretColumn]string{
	permanentKeyColumn:    stalePermanentKeysSQL,
	opcColumn:             staleOPcsSQL,
	homeNetworkKeyColumn:  staleHomeNetworkKeysSQL,
	seppIdentityKeyColumn: staleSEPPIdentityKeysSQL,
	bgpPasswordColumn:     staleBGPPasswordsSQL,
}

var (
	ErrKeysChanged         = errors.New("the encryption keys changed meanwhile")
	ErrKeyChange           = errors.New("a cluster key change is in progress")
	ErrEncryptionMigrating = errors.New("the stored secrets are being encrypted")
)

var resealable = []secretColumn{jwtSecretColumn, joinHMACColumn, operatorCodeColumn, clientSecretColumn, seppCAKeyColumn}

type secretKey int

const (
	textKey secretKey = iota
	integerKey
	cipherIDKey
)

var secretKeys = map[string]secretKey{
	SubscribersTableName:     textKey,
	HomeNetworkKeysTableName: textKey,
	SEPPIdentitiesTableName:  integerKey,
	BGPPeersTableName:        cipherIDKey,
}

func (c secretColumn) key() (secretKey, bool) {
	k, ok := secretKeys[c.Table]
	return k, ok && c.RowKey != ""
}

func (c secretColumn) sealedWhere() string {
	return fmt.Sprintf(sealedHeaderSQLFmt, c.Column)
}

func secretColumnsWhere(replicated bool) []secretColumn {
	var out []secretColumn

	for _, c := range secretColumns {
		if isReplicatedTable(c.Table) == replicated {
			out = append(out, c)
		}
	}

	return out
}

func replicatedSecretNamed(table, column string) (secretColumn, bool) {
	columns := secretColumnsWhere(true)

	at := slices.IndexFunc(columns, func(c secretColumn) bool { return c.Table == table && c.Column == column })
	if at < 0 {
		return secretColumn{}, false
	}

	return columns[at], true
}

func KeyringSum(sealed []byte) []byte {
	sum := sha256.Sum256(sealed)
	return sum[:]
}

func termBytes(term uint32) []byte {
	return binary.BigEndian.AppendUint32(nil, term)
}

func sameWrapKey(a, b encryption.RootWrap) bool {
	return a.Fingerprint == b.Fingerprint && a.Type == b.Type && a.Mechanism == b.Mechanism
}

func validWrap(w encryption.RootWrap) error {
	switch {
	case w.Fingerprint == "" || len(w.Fingerprint) > maxFingerprintSize:
		return fmt.Errorf("the cluster key fingerprint is %d bytes, want 1 to %d", len(w.Fingerprint), maxFingerprintSize)
	case w.Type == "" || len(w.Type) > maxFingerprintSize:
		return errors.New("the cluster key type is empty or too long")
	case w.Mechanism == "" || len(w.Mechanism) > maxFingerprintSize:
		return errors.New("the cluster key mechanism is empty or too long")
	case len(w.Wrapped) == 0 || len(w.Wrapped) > maxKeyMaterialSize:
		return fmt.Errorf("the wrapped root key is %d bytes", len(w.Wrapped))
	}

	return nil
}

func keyringMigrating(ctx context.Context, q querier) (bool, error) {
	var state string

	err := q.QueryRowContext(ctx, getKeyringStateSQL).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("read the keyring state: %w", err)
	}

	return state == keyringStateMigrating, nil
}

type ResealedSecret struct {
	Table  string `json:"table"`
	Column string `json:"column"`
	Old    []byte `json:"old"`
	New    []byte `json:"new"`
}

type KeyChange struct {
	KeyringSum  []byte           `json:"keyringSum"`
	Term        uint32           `json:"term"`
	Retire      bool             `json:"retire"`
	Fingerprint string           `json:"fingerprint"`
	KeyType     string           `json:"keyType"`
	Mechanism   string           `json:"mechanism"`
	WrappedRoot []byte           `json:"wrappedRoot"`
	Keyring     []byte           `json:"keyring"`
	Upgrade     []byte           `json:"upgrade"`
	Secrets     []ResealedSecret `json:"secrets"`
}

func (p *KeyChange) wrap() encryption.RootWrap {
	return encryption.RootWrap{Fingerprint: p.Fingerprint, Type: p.KeyType, Mechanism: p.Mechanism, Wrapped: p.WrappedRoot}
}

func (p *KeyChange) validate() error {
	if err := validWrap(p.wrap()); err != nil {
		return err
	}

	switch {
	case len(p.KeyringSum) != sha256.Size:
		return fmt.Errorf("the keyring sum is %d bytes, want %d", len(p.KeyringSum), sha256.Size)
	case len(p.Keyring) == 0 || len(p.Keyring) > maxKeyMaterialSize:
		return fmt.Errorf("the sealed keyring is %d bytes", len(p.Keyring))
	case len(p.Upgrade) > maxKeyMaterialSize:
		return fmt.Errorf("the upgrade entry is %d bytes", len(p.Upgrade))
	case p.Retire && p.Upgrade != nil:
		return errors.New("retiring a cluster key leaves no upgrade entry")
	case !p.Retire && len(p.Upgrade) == 0:
		return errors.New("a rotation without an upgrade entry")
	case len(p.Secrets) > len(resealable):
		return fmt.Errorf("%d resealed secrets, want at most %d", len(p.Secrets), len(resealable))
	}

	return nil
}

func (db *Database) ChangeKeys(ctx context.Context, c KeyChange) (err error) {
	ctx, finish := startDBQuery(ctx, EncryptionKeyringTableName, "UPDATE")
	defer func() { finish(err) }()

	_, err = opChangeKeys.Invoke(ctx, db, &c)

	return err
}

func (db *Database) applyChangeKeys(ctx context.Context, p *KeyChange) (any, error) {
	if err := p.validate(); err != nil {
		return nil, invalidCommand(err)
	}

	q := db.runner(ctx)

	st, err := readEncryptionKeys(ctx, q)
	if err != nil {
		return nil, err
	}

	migrating, err := keyringMigrating(ctx, q)
	if err != nil {
		return nil, err
	}

	wrap := p.wrap()

	switch {
	case !st.Initialized():
		return nil, invalidCommand(errors.New("the cluster has no encryption keys"))
	case migrating:
		return nil, ErrEncryptionMigrating
	case !bytes.Equal(KeyringSum(st.Keyring), p.KeyringSum) || st.ActiveTerm+1 != p.Term:
		return nil, ErrKeysChanged
	case !p.Retire && len(st.Wraps) != 1:
		return nil, ErrKeyChange
	case !p.Retire && !sameWrapKey(st.Wraps[0], wrap):
		return nil, fmt.Errorf("%w: the cluster key is %s", ErrKeysChanged, st.Wraps[0].Fingerprint)
	case p.Retire && (len(st.Wraps) < 2 || !slices.ContainsFunc(st.Wraps, func(w encryption.RootWrap) bool {
		return sameWrapKey(w, wrap)
	})):
		return nil, ErrKeysChanged
	}

	if p.Retire {
		if err := everyMemberUses(ctx, q, wrap.Fingerprint); err != nil {
			return nil, err
		}
	}

	if err := reseal(ctx, q, p.Term, p.Secrets); err != nil {
		return nil, err
	}

	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{deleteRootWrapsSQL, nil},
		{insertEncryptionRootWrapSQL, []any{wrap.Fingerprint, wrap.Type, wrap.Mechanism, wrap.Wrapped}},
		{updateKeyringSQL, []any{p.Keyring, p.Term}},
		{insertUpgradeTermSQL, []any{p.Term, p.Upgrade, applyTime(ctx).Unix()}},
	} {
		if _, err := q.ExecContext(ctx, stmt.sql, stmt.args...); err != nil {
			return nil, fmt.Errorf("change the encryption keys: %w", err)
		}
	}

	return nil, nil
}

func everyMemberUses(ctx context.Context, q querier, fingerprint string) error {
	type member struct{ nodeID, key string }

	members, err := queryAll(ctx, q, listMemberEncryptionKeysSQL, func(s scanner) (member, error) {
		var m member

		err := s.Scan(&m.nodeID, &m.key)

		return m, err
	})
	if err != nil {
		return fmt.Errorf("read the cluster keys of the members: %w", err)
	}

	for _, m := range members {
		if m.key != fingerprint {
			return fmt.Errorf("%w: member %s uses the cluster key %q, not %s", ErrKeysChanged, m.nodeID, m.key, fingerprint)
		}
	}

	return nil
}

func reseal(ctx context.Context, q querier, term uint32, values []ResealedSecret) error {
	for _, v := range values {
		at := slices.IndexFunc(resealable, func(c secretColumn) bool { return c.Table == v.Table && c.Column == v.Column })
		if at < 0 {
			return invalidCommand(fmt.Errorf("%s.%s is not a resealed secret", v.Table, v.Column))
		}

		c := resealable[at]

		if v.New == nil && c != clientSecretColumn {
			return invalidCommand(fmt.Errorf("the %s cannot be cleared", c))
		}

		if got, err := encryption.Term(v.New); v.New != nil && (err != nil || got != term) {
			return invalidCommand(fmt.Errorf("the %s is not encrypted under term %d", c, term))
		}

		var (
			res sql.Result
			err error
		)

		if v.New == nil {
			res, err = q.ExecContext(ctx, clearClientSecretSQL, v.Old)
		} else {
			res, err = q.ExecContext(ctx, fmt.Sprintf(reencryptSingleSQLFmt, c.Table, c.Column, c.Column), v.New, v.Old)
		}

		if err != nil {
			return fmt.Errorf("reseal the %s: %w", c, err)
		}

		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("%w: the %s changed", ErrKeysChanged, c)
		}
	}

	return nil
}

func (db *Database) resealSecrets(ctx context.Context, keys *encryption.Keys, next *encryption.Keyring) ([]ResealedSecret, error) {
	var out []ResealedSecret

	for _, c := range resealable {
		var value []byte

		err := db.reader().QueryRowContext(ctx, fmt.Sprintf(singletonValueSQLFmt, c.Column, c.Table, c.sealedWhere())).Scan(&value)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("read the %s: %w", c, err)
		}

		plain, err := keys.Decrypt(value, c.at(""))

		switch {
		case err != nil && !undecryptable(err):
			return nil, fmt.Errorf("decrypt the %s: %w", c, err)
		case err != nil && c == clientSecretColumn:
			logger.DBLog.Warn("The OIDC client secret cannot be decrypted: the rotation clears it and turns single sign-on off", zap.Error(err))

			out = append(out, ResealedSecret{Table: c.Table, Column: c.Column, Old: value})

			continue
		case err != nil && (c == jwtSecretColumn || c == joinHMACColumn):
			logger.DBLog.Warn("A cluster secret cannot be decrypted: the rotation replaces it", zap.String("secret", c.String()), zap.Error(err))

			if plain, err = newClusterSecret(c); err != nil {
				return nil, err
			}
		case err != nil:
			logger.DBLog.Warn("A secret cannot be decrypted: it stays under its data key", zap.String("secret", c.String()), zap.Error(err))

			continue
		}

		sealed, err := next.Encrypt(plain, c.at(""))
		clear(plain)

		if err != nil {
			return nil, err
		}

		out = append(out, ResealedSecret{Table: c.Table, Column: c.Column, Old: value, New: sealed})
	}

	return out, nil
}

func newClusterSecret(c secretColumn) ([]byte, error) {
	if c == joinHMACColumn {
		return pki.NewHMACKey()
	}

	secret := make([]byte, jwtSecretSize)
	_, _ = rand.Read(secret)

	return secret, nil
}

func (db *Database) PrepareKeyChange(ctx context.Context, st EncryptionKeys, retire bool, sealed encryption.Sealed,
	next *encryption.Keyring, upgrade encryption.Upgrade,
) (_ KeyChange, err error) {
	ctx, finish := startDBQuery(ctx, EncryptionKeyringTableName, "SELECT")
	defer func() { finish(err) }()

	keys := db.keys()
	if keys == nil || !keys.Unlocked() {
		return KeyChange{}, encryption.ErrLocked
	}

	migrating, err := keyringMigrating(ctx, db.reader())
	if err != nil {
		return KeyChange{}, err
	}

	if migrating {
		return KeyChange{}, ErrEncryptionMigrating
	}

	secrets, err := db.resealSecrets(ctx, keys, next)
	if err != nil {
		return KeyChange{}, err
	}

	c := KeyChange{
		KeyringSum: KeyringSum(st.Keyring), Term: upgrade.Term, Retire: retire, Fingerprint: sealed.Wrap.Fingerprint,
		KeyType: sealed.Wrap.Type, Mechanism: sealed.Wrap.Mechanism, WrappedRoot: sealed.Wrap.Wrapped,
		Keyring: sealed.Keyring, Upgrade: upgrade.Sealed, Secrets: secrets,
	}

	if retire {
		c.Upgrade = nil
	}

	return c, nil
}

type forgetUpgradesPayload struct {
	Before int64 `json:"before"`
}

func (db *Database) ForgetUpgrades(ctx context.Context, before time.Time) (err error) {
	ctx, finish := startDBQuery(ctx, EncryptionTermsTableName, "UPDATE")
	defer func() { finish(err) }()

	var pending int
	if err := db.reader().QueryRowContext(ctx, countUpgradesBeforeSQL, before.Unix()).Scan(&pending); err != nil || pending == 0 {
		return err
	}

	_, err = opForgetUpgrades.Invoke(ctx, db, &forgetUpgradesPayload{Before: before.Unix()})

	return err
}

func (db *Database) applyForgetUpgrades(ctx context.Context, p *forgetUpgradesPayload) (any, error) {
	if _, err := db.runner(ctx).ExecContext(ctx, forgetUpgradesBeforeSQL, p.Before); err != nil {
		return nil, fmt.Errorf("forget the upgrade entries: %w", err)
	}

	return nil, nil
}

type ReencryptedValue struct {
	Table  string `json:"table"`
	Column string `json:"column"`
	Row    string `json:"row"`
	Old    []byte `json:"old"`
	New    []byte `json:"new"`
}

type reencryptPayload struct {
	Values []ReencryptedValue `json:"values"`
}

func (db *Database) applyReencrypt(ctx context.Context, p *reencryptPayload) (any, error) {
	if len(p.Values) > maxReencryptValues {
		return nil, invalidCommand(fmt.Errorf("%d re-encrypted values, want at most %d", len(p.Values), maxReencryptValues))
	}

	q := db.runner(ctx)
	updated := 0

	for _, v := range p.Values {
		c, ok := replicatedSecretNamed(v.Table, v.Column)
		if !ok {
			return nil, invalidCommand(fmt.Errorf("%s.%s is not a secret", v.Table, v.Column))
		}

		if len(v.New) == 0 || len(v.Old) == 0 {
			return nil, invalidCommand(fmt.Errorf("a re-encrypted %s is empty", c))
		}

		if err := requireSealed(ctx, q, v.New, c); err != nil {
			return nil, err
		}

		var (
			res sql.Result
			err error
		)

		if key, keyed := c.key(); keyed {
			row, rowErr := key.arg(v.Row)
			if rowErr != nil {
				return nil, invalidCommand(fmt.Errorf("the %s row %q: %w", c, v.Row, rowErr))
			}

			res, err = q.ExecContext(ctx, fmt.Sprintf(reencryptRowSQLFmt, c.Table, c.Column, c.RowKey, c.Column), v.New, row, v.Old)
		} else {
			res, err = q.ExecContext(ctx, fmt.Sprintf(reencryptSingleSQLFmt, c.Table, c.Column, c.Column), v.New, v.Old)
		}

		if err != nil {
			return nil, fmt.Errorf("re-encrypt the %s: %w", c, err)
		}

		n, err := res.RowsAffected()
		if err != nil {
			return nil, fmt.Errorf("rows affected: %w", err)
		}

		updated += int(n)
	}

	return updated, nil
}

func (k secretKey) arg(row string) (any, error) {
	switch k {
	case integerKey:
		return strconv.ParseInt(row, 10, 64)
	case cipherIDKey:
		id, err := hex.DecodeString(row)
		if err == nil && len(id) != cipherIDSize {
			err = fmt.Errorf("a cipher ID of %d bytes", len(id))
		}

		return id, err
	default:
		return row, nil
	}
}

func (k secretKey) start() any {
	switch k {
	case integerKey:
		return int64(math.MinInt64)
	case cipherIDKey:
		return []byte{}
	default:
		return ""
	}
}

func (k secretKey) row(v any) string {
	switch v := v.(type) {
	case int64:
		return strconv.FormatInt(v, 10)
	case []byte:
		if k == cipherIDKey {
			return cipherIDRow(v)
		}

		return string(v)
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}

type ReencryptCursor struct {
	column int
	after  any
}

type staleRow struct {
	value ReencryptedValue
	at    encryption.Location
}

func staleRows(ctx context.Context, q querier, columns []secretColumn, active uint32, after ReencryptCursor, limit int) ([]staleRow, ReencryptCursor, error) {
	var out []staleRow

	next := after

	for next.column < len(columns) && len(out) < limit {
		c := columns[next.column]

		rows, done, err := staleColumnRows(ctx, q, c, active, next.after, limit-len(out))
		if err != nil {
			return nil, after, err
		}

		out = append(out, rows...)

		if done {
			next = ReencryptCursor{column: next.column + 1}
			continue
		}

		key, _ := c.key()

		if next.after, err = key.arg(rows[len(rows)-1].value.Row); err != nil {
			return nil, after, err
		}
	}

	return out, next, nil
}

func staleColumnRows(ctx context.Context, q querier, c secretColumn, active uint32, after any, limit int) ([]staleRow, bool, error) {
	key, keyed := c.key()
	if !keyed {
		var value []byte

		err := q.QueryRowContext(ctx, fmt.Sprintf(staleSingletonSQLFmt, c.Column, c.Table, c.sealedWhere(), c.Column), termBytes(active)).Scan(&value)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, true, nil
		}

		if err != nil {
			return nil, false, fmt.Errorf("read the %s: %w", c, err)
		}

		return []staleRow{{value: ReencryptedValue{Table: c.Table, Column: c.Column, Old: value}, at: c.at("")}}, true, nil
	}

	if after == nil {
		after = key.start()
	}

	query, ok := staleRowsSQL[c]
	if !ok {
		return nil, false, fmt.Errorf("the %s has no re-encryption query", c)
	}

	rows, err := queryAll(ctx, q, query, func(row scanner) (staleRow, error) {
		var (
			r      staleRow
			rowKey any
		)

		if err := row.Scan(&rowKey, &r.value.Old); err != nil {
			return staleRow{}, err
		}

		r.value.Table, r.value.Column, r.value.Row = c.Table, c.Column, key.row(rowKey)
		r.at = c.at(r.value.Row)

		return r, nil
	}, termBytes(active), after, limit)
	if err != nil {
		return nil, false, fmt.Errorf("read the %s: %w", c, err)
	}

	return rows, len(rows) < limit, nil
}

func (db *Database) ReencryptStale(ctx context.Context, after ReencryptCursor, limit int) (
	next ReencryptCursor, stale, undecryptableValues int, err error,
) {
	keys := db.keys()
	if keys == nil || !keys.Unlocked() {
		return after, 0, 0, encryption.ErrLocked
	}

	active, err := keys.ActiveTerm()
	if err != nil {
		return after, 0, 0, err
	}

	rows, next, err := staleRows(ctx, db.reader(), secretColumnsWhere(true), active, after, limit)
	if err != nil {
		return after, 0, 0, err
	}

	var batch reencryptPayload

	for _, r := range rows {
		plain, err := keys.Decrypt(r.value.Old, r.at)
		if errors.Is(err, encryption.ErrUnknownTerm) || err != nil && undecryptable(err) {
			undecryptableValues++
			continue
		}

		if err != nil {
			return after, 0, 0, err
		}

		r.value.New, err = keys.Encrypt(plain, r.at)
		clear(plain)

		if err != nil {
			return after, 0, 0, err
		}

		batch.Values = append(batch.Values, r.value)
	}

	if len(batch.Values) > 0 {
		if _, err := opReencrypt.Invoke(ctx, db, &batch); err != nil {
			return after, 0, 0, err
		}
	}

	return next, len(rows), undecryptableValues, nil
}

func (db *Database) ReencryptLocalSecrets(ctx context.Context) (moved, undecryptableValues int, err error) {
	keys := db.keys()
	if keys == nil || !keys.Unlocked() {
		return 0, 0, nil
	}

	active, err := keys.ActiveTerm()
	if err != nil {
		return 0, 0, nil
	}

	if !db.restoreMu.TryLock() {
		return 0, 0, ErrRestoreInProgress
	}

	defer db.restoreMu.Unlock()

	if moved, err = db.encryptLocalPlaintext(ctx, keys); err != nil {
		return moved, 0, err
	}

	rows, _, err := staleRows(ctx, db.writer(), secretColumnsWhere(false), active, ReencryptCursor{}, math.MaxInt32)
	if err != nil {
		return moved, 0, err
	}

	for _, r := range rows {
		plain, err := keys.Decrypt(r.value.Old, r.at)
		if errors.Is(err, encryption.ErrUnknownTerm) || err != nil && undecryptable(err) {
			undecryptableValues++
			continue
		}

		if err != nil {
			return moved, undecryptableValues, err
		}

		sealed, err := keys.Encrypt(plain, r.at)
		clear(plain)

		if err != nil {
			return moved, undecryptableValues, err
		}

		c, _ := secretColumnNamed(r.value.Table, r.value.Column)
		key, _ := c.key()

		row, err := key.arg(r.value.Row)
		if err != nil {
			return moved, undecryptableValues, err
		}

		res, err := db.writer().ExecContext(ctx, fmt.Sprintf(reencryptRowSQLFmt, c.Table, c.Column, c.RowKey, c.Column), sealed, row, r.value.Old)
		if err != nil {
			return moved, undecryptableValues, fmt.Errorf("re-encrypt the %s: %w", c, err)
		}

		if n, err := res.RowsAffected(); err == nil {
			moved += int(n)
		}
	}

	return moved, undecryptableValues, nil
}

func secretColumnNamed(table, column string) (secretColumn, bool) {
	at := slices.IndexFunc(secretColumns, func(c secretColumn) bool { return c.Table == table && c.Column == column })
	if at < 0 {
		return secretColumn{}, false
	}

	return secretColumns[at], true
}

func (db *Database) StaleValues(ctx context.Context) (int, error) {
	keys := db.keys()
	if keys == nil {
		return 0, encryption.ErrLocked
	}

	active, err := keys.ActiveTerm()
	if err != nil {
		return 0, err
	}

	total := 0

	for _, c := range secretColumnsWhere(true) {
		var n int
		if err := db.reader().QueryRowContext(ctx, fmt.Sprintf(staleCountSQLFmt, c.Table, c.sealedWhere(), c.Column), termBytes(active)).Scan(&n); err != nil {
			return 0, fmt.Errorf("count the %s values: %w", c, err)
		}

		total += n
	}

	plaintext, err := plaintextValues(ctx, db.reader(), secretColumnsWhere(true))
	if err != nil {
		return 0, err
	}

	return total + plaintext, nil
}

func termUsage(ctx context.Context, q querier, term uint32) (int, error) {
	total := 0

	for _, c := range secretColumnsWhere(true) {
		var n int
		if err := q.QueryRowContext(ctx, fmt.Sprintf(termUsageSQLFmt, c.Table, c.sealedWhere(), c.Column), termBytes(term)).Scan(&n); err != nil {
			return 0, fmt.Errorf("count the %s values: %w", c, err)
		}

		total += n
	}

	return total, nil
}

const (
	minMemberLocalTermSQL    = "SELECT MIN(localTerm) FROM " + ClusterMembersTableName
	listMemberLocalTermsSQL  = "SELECT nodeID, localTerm FROM " + ClusterMembersTableName + " ORDER BY nodeID"
	setMemberLocalTermSQL    = "UPDATE " + ClusterMembersTableName + " SET localTerm = ? WHERE nodeID = ?"
	abandonedRowSQLFmt       = "SELECT COUNT(*) FROM %s WHERE %s = ? AND %s = ?"
	abandonedSingletonSQLFmt = "SELECT COUNT(*) FROM %s WHERE %s = ?"
)

func memberTermFloor(ctx context.Context, q querier) (uint32, bool, error) {
	var floor sql.NullInt64
	if err := q.QueryRowContext(ctx, minMemberLocalTermSQL).Scan(&floor); err != nil {
		return 0, false, fmt.Errorf("read the terms the members use: %w", err)
	}

	if !floor.Valid {
		return 0, false, nil
	}

	return uint32(min(max(floor.Int64, 0), math.MaxUint32)), true, nil
}

func (db *Database) ClusterMemberLocalTerms(ctx context.Context) (_ map[string]uint32, err error) {
	if errors.Is(db.checkOpSchema(encryptionSchema), ErrMigrationPending) {
		return map[string]uint32{}, nil
	}

	ctx, finish := startDBQuery(ctx, ClusterMembersTableName, "SELECT")
	defer func() { finish(err) }()

	type row struct {
		nodeID string
		term   uint32
	}

	rows, err := queryAll(ctx, db.reader(), listMemberLocalTermsSQL, func(s scanner) (row, error) {
		var r row

		err := s.Scan(&r.nodeID, &r.term)

		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	terms := make(map[string]uint32, len(rows))
	for _, r := range rows {
		terms[r.nodeID] = r.term
	}

	return terms, nil
}

type memberLocalTermPayload struct {
	NodeID    pki.NodeID `json:"nodeId"`
	LocalTerm uint32     `json:"localTerm"`
}

func (db *Database) SetClusterMemberLocalTerm(ctx context.Context, nodeID string, term uint32) (err error) {
	ctx, finish := startDBQuery(ctx, ClusterMembersTableName, "UPDATE")
	defer func() { finish(err) }()

	node, err := payloadNodeID(nodeID)
	if err != nil {
		return err
	}

	_, err = opSetMemberLocalTerm.Invoke(ctx, db, &memberLocalTermPayload{NodeID: node, LocalTerm: term})

	return err
}

func (db *Database) applySetMemberLocalTerm(ctx context.Context, p *memberLocalTermPayload) (any, error) {
	res, err := db.runner(ctx).ExecContext(ctx, setMemberLocalTermSQL, p.LocalTerm, string(p.NodeID))
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("rows affected: %w", err)
	}

	if n == 0 {
		return nil, ErrNotFound
	}

	return nil, nil
}

func (db *Database) LocalSecretsTerm(ctx context.Context) (uint32, bool, error) {
	keys := db.keys()
	if keys == nil || !keys.Unlocked() {
		return 0, false, nil
	}

	active, err := keys.ActiveTerm()
	if err != nil {
		return 0, false, nil
	}

	if plaintext, err := db.localPlaintextRemains(ctx); err != nil || plaintext {
		return 0, err == nil, err
	}

	rows, _, err := staleRows(ctx, db.reader(), secretColumnsWhere(false), active, ReencryptCursor{}, math.MaxInt32)
	if err != nil {
		return 0, false, err
	}

	lowest := active

	for _, r := range rows {
		plain, err := keys.Decrypt(r.value.Old, r.at)
		if err != nil {
			continue
		}

		clear(plain)

		if term, err := encryption.Term(r.value.Old); err == nil {
			lowest = min(lowest, term)
		}
	}

	return lowest, true, nil
}

type leftovers struct {
	inUse     map[uint32]bool
	abandoned []ReencryptedValue
}

func (db *Database) leftovers(ctx context.Context, keys *encryption.Keys, active uint32) (leftovers, error) {
	out := leftovers{inUse: map[uint32]bool{}}

	rows, _, err := staleRows(ctx, db.reader(), secretColumnsWhere(true), active, ReencryptCursor{}, maxReencryptValues+1)
	if err != nil {
		return out, err
	}

	for _, r := range rows {
		term, err := encryption.Term(r.value.Old)
		if err != nil {
			continue
		}

		plain, err := keys.Decrypt(r.value.Old, r.at)

		switch {
		case err == nil:
			clear(plain)

			out.inUse[term] = true
		case errors.Is(err, encryption.ErrUnknownTerm) || undecryptable(err):
			out.abandoned = append(out.abandoned, ReencryptedValue{Table: r.value.Table, Column: r.value.Column, Row: r.value.Row, Old: r.value.Old})
		default:
			return out, err
		}
	}

	if len(rows) > maxReencryptValues {
		for _, r := range out.abandoned {
			term, _ := encryption.Term(r.Old)
			out.inUse[term] = true
		}

		out.abandoned = nil
	}

	return out, nil
}

func (db *Database) UnusedTerms(ctx context.Context, st EncryptionKeys) (_ []uint32, err error) {
	ctx, finish := startDBQuery(ctx, EncryptionTermsTableName, "SELECT")
	defer func() { finish(err) }()

	keys := db.keys()
	if keys == nil || !keys.Unlocked() {
		return nil, encryption.ErrLocked
	}

	floor, bounded, err := memberTermFloor(ctx, db.reader())
	if err != nil {
		return nil, err
	}

	left, err := db.leftovers(ctx, keys, st.ActiveTerm)
	if err != nil {
		return nil, err
	}

	var unused []uint32

	for _, term := range st.Terms {
		if term != st.ActiveTerm && !left.inUse[term] && (!bounded || term < floor) {
			unused = append(unused, term)
		}
	}

	return unused, nil
}

type pruneTermsPayload struct {
	KeyringSum  []byte             `json:"keyringSum"`
	Fingerprint string             `json:"fingerprint"`
	KeyType     string             `json:"keyType"`
	Mechanism   string             `json:"mechanism"`
	WrappedRoot []byte             `json:"wrappedRoot"`
	Keyring     []byte             `json:"keyring"`
	Remove      []uint32           `json:"remove"`
	Abandoned   []ReencryptedValue `json:"abandoned"`
}

func (p *pruneTermsPayload) wrap() encryption.RootWrap {
	return encryption.RootWrap{Fingerprint: p.Fingerprint, Type: p.KeyType, Mechanism: p.Mechanism, Wrapped: p.WrappedRoot}
}

func (db *Database) PruneTerms(ctx context.Context, st EncryptionKeys, sealed encryption.Sealed, remove []uint32) (err error) {
	ctx, finish := startDBQuery(ctx, EncryptionTermsTableName, "DELETE")
	defer func() { finish(err) }()

	keys := db.keys()
	if keys == nil || !keys.Unlocked() {
		return encryption.ErrLocked
	}

	left, err := db.leftovers(ctx, keys, st.ActiveTerm)
	if err != nil {
		return err
	}

	p := &pruneTermsPayload{
		KeyringSum: KeyringSum(st.Keyring), Fingerprint: sealed.Wrap.Fingerprint, KeyType: sealed.Wrap.Type,
		Mechanism: sealed.Wrap.Mechanism, WrappedRoot: sealed.Wrap.Wrapped, Keyring: sealed.Keyring, Remove: remove,
	}

	for _, v := range left.abandoned {
		if term, _ := encryption.Term(v.Old); slices.Contains(remove, term) {
			p.Abandoned = append(p.Abandoned, v)
		}
	}

	if len(p.Abandoned) > 0 {
		logger.DBLog.Warn("Secrets that cannot be decrypted lose their data key", zap.Int("values", len(p.Abandoned)),
			zap.Any("terms", remove))
	}

	_, err = opPruneTerms.Invoke(ctx, db, p)

	return err
}

func abandonedCounts(ctx context.Context, q querier, values []ReencryptedValue, remove []uint32) (map[uint32]int, error) {
	counts := map[uint32]int{}
	seen := map[[3]string]bool{}

	for _, v := range values {
		c, ok := replicatedSecretNamed(v.Table, v.Column)
		if !ok {
			return nil, invalidCommand(fmt.Errorf("%s.%s is not a secret", v.Table, v.Column))
		}

		term, err := encryption.Term(v.Old)
		if err != nil || !slices.Contains(remove, term) {
			return nil, invalidCommand(fmt.Errorf("an abandoned %s is not under a removed term", c))
		}

		id := [3]string{v.Table, v.Column, v.Row}
		if seen[id] {
			return nil, invalidCommand(fmt.Errorf("the %s row %q is abandoned twice", c, v.Row))
		}

		seen[id] = true

		var n int

		if key, keyed := c.key(); keyed {
			row, rowErr := key.arg(v.Row)
			if rowErr != nil {
				return nil, invalidCommand(fmt.Errorf("the %s row %q: %w", c, v.Row, rowErr))
			}

			err = q.QueryRowContext(ctx, fmt.Sprintf(abandonedRowSQLFmt, c.Table, c.RowKey, c.Column), row, v.Old).Scan(&n)
		} else {
			err = q.QueryRowContext(ctx, fmt.Sprintf(abandonedSingletonSQLFmt, c.Table, c.Column), v.Old).Scan(&n)
		}

		if err != nil {
			return nil, fmt.Errorf("read the %s: %w", c, err)
		}

		counts[term] += n
	}

	return counts, nil
}

func (db *Database) applyPruneTerms(ctx context.Context, p *pruneTermsPayload) (any, error) {
	wrap := p.wrap()

	switch err := validWrap(wrap); {
	case err != nil:
		return nil, invalidCommand(err)
	case len(p.Keyring) == 0 || len(p.Keyring) > maxKeyMaterialSize:
		return nil, invalidCommand(fmt.Errorf("the sealed keyring is %d bytes", len(p.Keyring)))
	case len(p.Remove) == 0 || len(p.Remove) > maxPrunedTerms:
		return nil, invalidCommand(fmt.Errorf("%d terms to remove", len(p.Remove)))
	case len(p.Abandoned) > maxReencryptValues:
		return nil, invalidCommand(fmt.Errorf("%d abandoned values, want at most %d", len(p.Abandoned), maxReencryptValues))
	}

	q := db.runner(ctx)

	st, err := readEncryptionKeys(ctx, q)
	if err != nil {
		return nil, err
	}

	switch {
	case !st.Initialized() || !bytes.Equal(KeyringSum(st.Keyring), p.KeyringSum):
		return nil, ErrKeysChanged
	case len(st.Wraps) != 1:
		return nil, ErrKeyChange
	case !sameWrapKey(st.Wraps[0], wrap):
		return nil, ErrKeysChanged
	}

	floor, bounded, err := memberTermFloor(ctx, q)
	if err != nil {
		return nil, err
	}

	abandoned, err := abandonedCounts(ctx, q, p.Abandoned, p.Remove)
	if err != nil {
		return nil, err
	}

	for _, term := range p.Remove {
		switch {
		case term == st.ActiveTerm || !slices.Contains(st.Terms, term):
			return nil, fmt.Errorf("%w: the term %d cannot be removed", ErrKeysChanged, term)
		case bounded && term >= floor:
			return nil, fmt.Errorf("%w: a cluster member still uses the term %d for its own secrets", ErrKeysChanged, floor)
		}

		n, err := termUsage(ctx, q, term)
		if err != nil {
			return nil, err
		}

		if n != abandoned[term] {
			return nil, fmt.Errorf("%w: %d values still use the term %d", ErrKeysChanged, n-abandoned[term], term)
		}

		if _, err := q.ExecContext(ctx, deleteTermSQL, term); err != nil {
			return nil, fmt.Errorf("delete the data key term %d: %w", term, err)
		}
	}

	if _, err := q.ExecContext(ctx, updateRootWrapSQL, wrap.Wrapped, wrap.Fingerprint); err != nil {
		return nil, fmt.Errorf("update the root key wrap: %w", err)
	}

	if _, err := q.ExecContext(ctx, updateSealedKeyringSQL, p.Keyring); err != nil {
		return nil, fmt.Errorf("update the keyring: %w", err)
	}

	return nil, nil
}

var (
	opChangeKeys     = registerChangesetOp("ChangeKeys", (*Database).applyChangeKeys, AffectsTopic(TopicEncryption, TopicJWTSecret, TopicOIDC), RequireSchema(encryptionSchema))
	opForgetUpgrades = registerChangesetOp("ForgetUpgrades", (*Database).applyForgetUpgrades, AffectsTopic(TopicEncryption), RequireSchema(encryptionSchema))
	opReencrypt      = registerChangesetOpReturning[reencryptPayload, int]("Reencrypt", (*Database).applyReencrypt, RequireSchema(encryptionSchema))
	opPruneTerms     = registerChangesetOp("PruneTerms", (*Database).applyPruneTerms, AffectsTopic(TopicEncryption), RequireSchema(encryptionSchema))

	opSetMemberLocalTerm = registerChangesetOp("SetMemberLocalTerm", (*Database).applySetMemberLocalTerm, AffectsTopic(TopicClusterMembers), RequireSchema(encryptionSchema))
)
