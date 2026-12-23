// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ellanetworks/core/internal/pki"
)

const (
	SEPPCATableName         = "sepp_ca"
	SEPPIdentitiesTableName = "sepp_identities"
)

const (
	SEPPIdentityGenerated = "generated"
	SEPPIdentityImported  = "imported"

	MinSEPPID = 1
	MaxSEPPID = MaxAMFPointer
)

const (
	getSEPPCASQL                 = "SELECT certPEM, keyPEM FROM " + SEPPCATableName + " WHERE singleton=TRUE"
	insertSEPPCAIfAbsentSQL      = "INSERT INTO " + SEPPCATableName + " (singleton, certPEM, keyPEM) VALUES (TRUE, ?, ?) ON CONFLICT(singleton) DO NOTHING"
	upsertSEPPCASQL              = "INSERT INTO " + SEPPCATableName + " (singleton, certPEM, keyPEM) VALUES (TRUE, ?, ?) ON CONFLICT(singleton) DO UPDATE SET certPEM=excluded.certPEM, keyPEM=excluded.keyPEM"
	deleteSEPPCASQL              = "DELETE FROM " + SEPPCATableName
	getSEPPIdentitySQL           = "SELECT seppID, fqdn, source, certChainPEM, keyPEM FROM " + SEPPIdentitiesTableName + " WHERE seppID==?"
	listSEPPIdentitiesSQL        = "SELECT seppID, fqdn, source, certChainPEM, keyPEM FROM " + SEPPIdentitiesTableName + " ORDER BY seppID"
	upsertSEPPIdentitySQL        = "INSERT INTO " + SEPPIdentitiesTableName + " (seppID, fqdn, source, certChainPEM, keyPEM) VALUES (?, ?, ?, ?, ?) ON CONFLICT(seppID) DO UPDATE SET fqdn=excluded.fqdn, source=excluded.source, certChainPEM=excluded.certChainPEM, keyPEM=excluded.keyPEM"
	deleteSEPPIdentitiesSQL      = "DELETE FROM " + SEPPIdentitiesTableName
	deleteGeneratedSEPPIdentsSQL = "DELETE FROM " + SEPPIdentitiesTableName + " WHERE source='" + SEPPIdentityGenerated + "'"
	deleteGeneratedSEPPIdentSQL  = "DELETE FROM " + SEPPIdentitiesTableName + " WHERE seppID==? AND source='" + SEPPIdentityGenerated + "'"
	getSEPPIdentityByFQDNSQL     = "SELECT seppID, fqdn, source, certChainPEM, keyPEM FROM " + SEPPIdentitiesTableName + " WHERE fqdn==?"
	deleteSEPPIdentitySQL        = "DELETE FROM " + SEPPIdentitiesTableName + " WHERE seppID==?"
	upsertGeneratedSEPPIdentSQL  = "INSERT INTO " + SEPPIdentitiesTableName + " (seppID, fqdn, source, certChainPEM, keyPEM) VALUES (?, ?, ?, ?, ?) ON CONFLICT(seppID) DO UPDATE SET fqdn=excluded.fqdn, certChainPEM=excluded.certChainPEM, keyPEM=excluded.keyPEM WHERE source='" + SEPPIdentityGenerated + "'"
)

type SEPPCA struct {
	CertPEM string
	KeyPEM  string
}

type seppCAPayload struct {
	SEPPCA
	SealedKeyPEM []byte `json:"sealedKeyPEM,omitempty"`
}

type seppCARow struct {
	SEPPCA
	key []byte
}

func (c SEPPCA) Validate() error {
	if _, _, err := pki.ValidateSEPPCA([]byte(c.CertPEM), []byte(c.KeyPEM)); err != nil {
		return err
	}

	return nil
}

func (c SEPPCA) Certificate() (*x509.Certificate, error) {
	return pki.ParseCertPEM([]byte(c.CertPEM))
}

type SEPPIdentity struct {
	SEPPID         int
	FQDN           string
	Source         string
	CertChainPEM   string
	KeyPEM         string
	KeyUnavailable bool `json:"-"`
}

type seppIdentityPayload struct {
	SEPPIdentity
	SealedKeyPEM []byte `json:"sealedKeyPEM,omitempty"`
}

type seppIdentityRow struct {
	SEPPIdentity
	key []byte
}

func seppIdentityRowKey(seppID int) string {
	return strconv.Itoa(seppID)
}

func ValidSEPPID(id int) bool {
	return id >= MinSEPPID && id <= MaxSEPPID
}

func (s SEPPIdentity) Validate() error {
	if !ValidSEPPID(s.SEPPID) {
		return fmt.Errorf("SEPP ID must be between %d and %d, got %d", MinSEPPID, MaxSEPPID, s.SEPPID)
	}

	if s.Source != SEPPIdentityGenerated && s.Source != SEPPIdentityImported {
		return fmt.Errorf("SEPP identity source must be %s or %s, got %q", SEPPIdentityGenerated, SEPPIdentityImported, s.Source)
	}

	if strings.TrimSpace(s.CertChainPEM) == "" {
		return errors.New("SEPP certificate chain is required")
	}

	if strings.TrimSpace(s.KeyPEM) == "" {
		return errors.New("SEPP private key is required")
	}

	if s.FQDN == "" || s.FQDN != strings.ToLower(s.FQDN) {
		return fmt.Errorf("SEPP FQDN must be a lowercase name, got %q", s.FQDN)
	}

	if _, err := pki.ValidateSEPPIdentity([]byte(s.CertChainPEM), []byte(s.KeyPEM), s.FQDN); err != nil {
		return fmt.Errorf("SEPP identity: %w", err)
	}

	return nil
}

func (db *Database) ownPLMN(ctx context.Context) (pki.PLMN, error) {
	op, err := getOperator(ctx, db.readQuerier(ctx))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return pki.PLMN{}, fmt.Errorf("query failed: %w", err)
	}

	return pki.PLMN{MCC: op.Mcc, MNC: op.Mnc}, nil
}

func (db *Database) checkSEPPIdentity(ctx context.Context, s *SEPPIdentity) error {
	plmn, err := db.ownPLMN(ctx)
	if err != nil {
		return err
	}

	if !strings.HasSuffix(s.FQDN, "."+plmn.Domain()) {
		return fmt.Errorf("%w: SEPP FQDN %s is not under the home PLMN domain", ErrRoamingConflict, s.FQDN)
	}

	other, err := scanSEPPIdentity(db.runner(ctx).QueryRowContext(ctx, getSEPPIdentityByFQDNSQL, s.FQDN))

	switch {
	case err == nil && other.SEPPID != s.SEPPID:
		return fmt.Errorf("%w: SEPP FQDN %s is already the identity of SEPP %d", ErrRoamingConflict, s.FQDN, other.SEPPID)
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("query failed: %w", err)
	}

	if s.Source != SEPPIdentityGenerated {
		return nil
	}

	if s.FQDN != plmn.SEPPFQDN(s.SEPPID) {
		return fmt.Errorf("%w: a generated SEPP identity must use %s", ErrRoamingConflict, plmn.SEPPFQDN(s.SEPPID))
	}

	ca, err := scanSEPPCA(db.runner(ctx).QueryRowContext(ctx, getSEPPCASQL))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: no SEPP CA", ErrRoamingConflict)
		}

		return fmt.Errorf("query failed: %w", err)
	}

	caCert, err := ca.Certificate()
	if err != nil {
		return invalidCommand(fmt.Errorf("stored SEPP CA: %w", err))
	}

	chain, err := pki.ParseCertChainPEM([]byte(s.CertChainPEM))
	if err != nil {
		return invalidCommand(err)
	}

	if !chain[len(chain)-1].Equal(caCert) {
		return fmt.Errorf("%w: the generated SEPP certificate was not issued by the current SEPP CA", ErrRoamingConflict)
	}

	return nil
}

func (db *Database) GetSEPPCA(ctx context.Context) (_ *SEPPCA, err error) {
	ctx, finish := startDBQuery(ctx, SEPPCATableName, "SELECT")
	defer func() { finish(err) }()

	return db.seppCA(ctx, omitUnavailable)
}

func (db *Database) seppCA(ctx context.Context, mode secretRead) (*SEPPCA, error) {
	row, err := scanSEPPCA(db.reader().QueryRowContext(ctx, getSEPPCASQL))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, fmt.Errorf("query failed: %w", err)
	}

	ca := row.SEPPCA

	if ca.KeyPEM, _, err = db.openText(ctx, row.key, seppCAKeyColumn.at(""), mode); err != nil {
		return nil, fmt.Errorf("SEPP CA: %w", err)
	}

	return &ca, nil
}

func (db *Database) openSEPPIdentity(ctx context.Context, row seppIdentityRow) (SEPPIdentity, error) {
	identity := row.SEPPIdentity

	key, ok, err := db.openText(ctx, row.key, seppIdentityKeyColumn.at(seppIdentityRowKey(row.SEPPID)), omitUnavailable)
	if err != nil {
		return SEPPIdentity{}, fmt.Errorf("SEPP identity %d: %w", row.SEPPID, err)
	}

	identity.KeyPEM, identity.KeyUnavailable = key, !ok

	return identity, nil
}

func (db *Database) GetSEPPIdentity(ctx context.Context, seppID int) (_ *SEPPIdentity, err error) {
	ctx, finish := startDBQuery(ctx, SEPPIdentitiesTableName, "SELECT")
	defer func() { finish(err) }()

	row, err := scanSEPPIdentity(db.reader().QueryRowContext(ctx, getSEPPIdentitySQL, seppID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, fmt.Errorf("query failed: %w", err)
	}

	identity, err := db.openSEPPIdentity(ctx, row)
	if err != nil {
		return nil, err
	}

	return &identity, nil
}

func (db *Database) ListSEPPIdentities(ctx context.Context) (_ []SEPPIdentity, err error) {
	ctx, finish := startDBQuery(ctx, SEPPIdentitiesTableName, "SELECT")
	defer func() { finish(err) }()

	rows, err := queryAll(ctx, db.reader(), listSEPPIdentitiesSQL, scanSEPPIdentity)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	identities := make([]SEPPIdentity, 0, len(rows))

	for _, row := range rows {
		identity, err := db.openSEPPIdentity(ctx, row)
		if err != nil {
			return nil, err
		}

		identities = append(identities, identity)
	}

	return identities, nil
}

func (db *Database) PutSEPPIdentity(ctx context.Context, identity *SEPPIdentity) (err error) {
	if err := identity.Validate(); err != nil {
		return err
	}

	ctx, finish := startDBQuery(ctx, SEPPIdentitiesTableName, "UPSERT")
	defer func() { finish(err) }()

	return db.withSealer(ctx, func(s sealer) error {
		if !s.on {
			_, err := opPutSEPPIdentity.Invoke(ctx, db, identity)
			return err
		}

		p, err := sealSEPPIdentity(s, identity)
		if err != nil {
			return err
		}

		_, err = opPutSEPPIdentityEncrypted.Invoke(ctx, db, p)

		return err
	})
}

func sealSEPPIdentity(s sealer, identity *SEPPIdentity) (*seppIdentityPayload, error) {
	p := &seppIdentityPayload{SEPPIdentity: *identity}

	var err error

	if p.KeyPEM, p.SealedKeyPEM, err = s.sealText(identity.KeyPEM, seppIdentityKeyColumn.at(seppIdentityRowKey(identity.SEPPID))); err != nil {
		return nil, err
	}

	return p, nil
}

func (db *Database) applyPutSEPPIdentity(ctx context.Context, s *SEPPIdentity) (any, error) {
	return db.putSEPPIdentity(ctx, &seppIdentityPayload{SEPPIdentity: *s})
}

func (db *Database) applyPutSEPPIdentityEncrypted(ctx context.Context, p *seppIdentityPayload) (any, error) {
	if err := requireKeyring(ctx, db.runner(ctx)); err != nil {
		return nil, err
	}

	return db.putSEPPIdentity(ctx, p)
}

func (db *Database) putSEPPIdentity(ctx context.Context, p *seppIdentityPayload) (any, error) {
	s := &p.SEPPIdentity

	if err := db.checkSEPPIdentity(ctx, s); err != nil {
		return nil, err
	}

	key, err := storedText(ctx, db.runner(ctx), s.KeyPEM, p.SealedKeyPEM, seppIdentityKeyColumn)
	if err != nil {
		return nil, err
	}

	if _, err := db.runner(ctx).ExecContext(ctx, upsertSEPPIdentitySQL, s.SEPPID, s.FQDN, s.Source, s.CertChainPEM, key); err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return nil, nil
}

func (db *Database) applyPutGeneratedSEPPIdentity(ctx context.Context, s *SEPPIdentity) (any, error) {
	return db.putGeneratedSEPPIdentity(ctx, &seppIdentityPayload{SEPPIdentity: *s})
}

func (db *Database) applyPutGeneratedSEPPIdentityEncrypted(ctx context.Context, p *seppIdentityPayload) (any, error) {
	if err := requireKeyring(ctx, db.runner(ctx)); err != nil {
		return nil, err
	}

	return db.putGeneratedSEPPIdentity(ctx, p)
}

func (db *Database) putGeneratedSEPPIdentity(ctx context.Context, p *seppIdentityPayload) (any, error) {
	s := &p.SEPPIdentity

	if s.Source != SEPPIdentityGenerated {
		return nil, invalidCommand(fmt.Errorf("a generated SEPP identity must have source %q, got %q", SEPPIdentityGenerated, s.Source))
	}

	if err := db.checkSEPPIdentity(ctx, s); err != nil {
		return nil, err
	}

	key, err := storedText(ctx, db.runner(ctx), s.KeyPEM, p.SealedKeyPEM, seppIdentityKeyColumn)
	if err != nil {
		return nil, err
	}

	if _, err := db.runner(ctx).ExecContext(ctx, upsertGeneratedSEPPIdentSQL, s.SEPPID, s.FQDN, s.Source, s.CertChainPEM, key); err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return nil, nil
}

func (db *Database) applyDeleteSEPPIdentity(ctx context.Context, s *SEPPIdentity) (any, error) {
	if _, err := db.runner(ctx).ExecContext(ctx, deleteSEPPIdentitySQL, s.SEPPID); err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return nil, nil
}

func (db *Database) applyInitSEPPCA(ctx context.Context, ca *SEPPCA) (any, error) {
	return db.initSEPPCA(ctx, &seppCAPayload{SEPPCA: *ca})
}

func (db *Database) applyInitSEPPCAEncrypted(ctx context.Context, p *seppCAPayload) (any, error) {
	if err := requireKeyring(ctx, db.runner(ctx)); err != nil {
		return false, err
	}

	return db.initSEPPCA(ctx, p)
}

func (db *Database) initSEPPCA(ctx context.Context, p *seppCAPayload) (any, error) {
	key, err := storedText(ctx, db.runner(ctx), p.KeyPEM, p.SealedKeyPEM, seppCAKeyColumn)
	if err != nil {
		return false, err
	}

	res, err := db.runner(ctx).ExecContext(ctx, insertSEPPCAIfAbsentSQL, p.CertPEM, key)
	if err != nil {
		return false, fmt.Errorf("query failed: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rows affected: %w", err)
	}

	return n == 1, nil
}

func (db *Database) applyReplaceSEPPCA(ctx context.Context, ca *SEPPCA) (any, error) {
	return db.replaceSEPPCA(ctx, &seppCAPayload{SEPPCA: *ca})
}

func (db *Database) applyReplaceSEPPCAEncrypted(ctx context.Context, p *seppCAPayload) (any, error) {
	if err := requireKeyring(ctx, db.runner(ctx)); err != nil {
		return nil, err
	}

	return db.replaceSEPPCA(ctx, p)
}

func (db *Database) replaceSEPPCA(ctx context.Context, p *seppCAPayload) (any, error) {
	key, err := storedText(ctx, db.runner(ctx), p.KeyPEM, p.SealedKeyPEM, seppCAKeyColumn)
	if err != nil {
		return nil, err
	}

	if _, err := db.runner(ctx).ExecContext(ctx, upsertSEPPCASQL, p.CertPEM, key); err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	if _, err := db.runner(ctx).ExecContext(ctx, deleteGeneratedSEPPIdentsSQL); err != nil {
		return nil, fmt.Errorf("delete generated SEPP identities: %w", err)
	}

	return nil, nil
}

func (db *Database) deleteGeneratedSEPPIdentity(ctx context.Context, seppID int) error {
	if _, err := db.runner(ctx).ExecContext(ctx, deleteGeneratedSEPPIdentSQL, seppID); err != nil {
		return fmt.Errorf("delete the generated SEPP identity %d: %w", seppID, err)
	}

	return nil
}

func (db *Database) deleteSEPPIdentities(ctx context.Context) (bool, error) {
	deleted := false

	for _, query := range []string{deleteSEPPIdentitiesSQL, deleteSEPPCASQL} {
		res, err := db.runner(ctx).ExecContext(ctx, query)
		if err != nil {
			return false, fmt.Errorf("query failed: %w", err)
		}

		n, err := res.RowsAffected()
		if err != nil {
			return false, fmt.Errorf("rows affected: %w", err)
		}

		deleted = deleted || n > 0
	}

	return deleted, nil
}

func (db *Database) newSEPPCA(ctx context.Context) (*SEPPCA, error) {
	plmn, err := db.ownPLMN(ctx)
	if err != nil {
		return nil, err
	}

	cert, key, err := pki.GenerateSEPPCA(plmn)
	if err != nil {
		return nil, err
	}

	keyPEM, err := pki.EncodePrivateKeyPEM(key)
	if err != nil {
		return nil, err
	}

	return &SEPPCA{CertPEM: string(pki.EncodeCertPEM(cert)), KeyPEM: string(keyPEM)}, nil
}

func (db *Database) RegenerateSEPPCA(ctx context.Context) (*SEPPCA, error) {
	ca, err := db.newSEPPCA(ctx)
	if err != nil {
		return nil, err
	}

	err = db.withSealer(ctx, func(s sealer) error {
		if !s.on {
			_, err := opReplaceSEPPCA.Invoke(ctx, db, ca)
			return err
		}

		p, err := sealSEPPCA(s, ca)
		if err != nil {
			return err
		}

		_, err = opReplaceSEPPCAEncrypted.Invoke(ctx, db, p)

		return err
	})
	if err != nil {
		return nil, err
	}

	return ca, nil
}

func sealSEPPCA(s sealer, ca *SEPPCA) (*seppCAPayload, error) {
	p := &seppCAPayload{SEPPCA: *ca}

	var err error

	if p.KeyPEM, p.SealedKeyPEM, err = s.sealText(ca.KeyPEM, seppCAKeyColumn.at("")); err != nil {
		return nil, err
	}

	return p, nil
}

func (db *Database) ensureSEPPCA(ctx context.Context) (*SEPPCA, error) {
	ca, err := db.seppCA(ctx, requireSecret)
	if err == nil || !errors.Is(err, ErrNotFound) {
		return ca, err
	}

	fresh, err := db.newSEPPCA(ctx)
	if err != nil {
		return nil, err
	}

	err = db.withSealer(ctx, func(s sealer) error {
		if !s.on {
			_, err := opInitSEPPCA.Invoke(ctx, db, fresh)
			return err
		}

		p, err := sealSEPPCA(s, fresh)
		if err != nil {
			return err
		}

		_, err = opInitSEPPCAEncrypted.Invoke(ctx, db, p)

		return err
	})
	if err != nil {
		return nil, err
	}

	return db.seppCA(ctx, requireSecret)
}

func (db *Database) issueSEPPIdentity(ctx context.Context, seppID int) (*SEPPIdentity, error) {
	if !ValidSEPPID(seppID) {
		return nil, fmt.Errorf("SEPP ID must be between %d and %d, got %d", MinSEPPID, MaxSEPPID, seppID)
	}

	ca, err := db.ensureSEPPCA(ctx)
	if err != nil {
		return nil, fmt.Errorf("SEPP CA: %w", err)
	}

	caCert, caKey, err := pki.ValidateSEPPCA([]byte(ca.CertPEM), []byte(ca.KeyPEM))
	if err != nil {
		return nil, fmt.Errorf("stored SEPP CA: %w", err)
	}

	plmn, err := db.ownPLMN(ctx)
	if err != nil {
		return nil, err
	}

	fqdn := plmn.SEPPFQDN(seppID)

	leaf, key, err := pki.IssueSEPPCert(fqdn, plmn, caCert, caKey)
	if err != nil {
		return nil, err
	}

	keyPEM, err := pki.EncodePrivateKeyPEM(key)
	if err != nil {
		return nil, err
	}

	chain := pki.SEPPCertificate{Chain: []*x509.Certificate{leaf, caCert}, FQDN: fqdn}

	return &SEPPIdentity{SEPPID: seppID, FQDN: fqdn, Source: SEPPIdentityGenerated, CertChainPEM: chain.ChainPEM(), KeyPEM: string(keyPEM)}, nil
}

var (
	opPutGeneratedSEPPIdentity          = registerChangesetOp("PutGeneratedSEPPIdentity", (*Database).applyPutGeneratedSEPPIdentity, AffectsTopic(TopicSEPPIdentity))
	opPutGeneratedSEPPIdentityEncrypted = registerChangesetOp("PutGeneratedSEPPIdentityEncrypted", (*Database).applyPutGeneratedSEPPIdentityEncrypted, AffectsTopic(TopicSEPPIdentity), RequireSchema(encryptionSchema))
	opDeleteSEPPIdentity                = registerChangesetOp("DeleteSEPPIdentity", (*Database).applyDeleteSEPPIdentity, AffectsTopic(TopicSEPPIdentity))
)

func (db *Database) PutGeneratedSEPPIdentity(ctx context.Context, seppID int) error {
	identity, err := db.issueSEPPIdentity(ctx, seppID)
	if err != nil {
		return err
	}

	if err := identity.Validate(); err != nil {
		return err
	}

	return db.withSealer(ctx, func(s sealer) error {
		if !s.on {
			_, err := opPutGeneratedSEPPIdentity.Invoke(ctx, db, identity)
			return err
		}

		p, err := sealSEPPIdentity(s, identity)
		if err != nil {
			return err
		}

		_, err = opPutGeneratedSEPPIdentityEncrypted.Invoke(ctx, db, p)

		return err
	})
}

func (db *Database) DeleteSEPPIdentity(ctx context.Context, seppID int) error {
	if _, err := scanSEPPIdentity(db.reader().QueryRowContext(ctx, getSEPPIdentitySQL, seppID)); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return fmt.Errorf("query failed: %w", err)
	}

	_, err := opDeleteSEPPIdentity.Invoke(ctx, db, &SEPPIdentity{SEPPID: seppID})

	return err
}

func scanSEPPIdentity(row scanner) (seppIdentityRow, error) {
	var v seppIdentityRow

	if err := row.Scan(&v.SEPPID, &v.FQDN, &v.Source, &v.CertChainPEM, &v.key); err != nil {
		return seppIdentityRow{}, err
	}

	return v, nil
}

func scanSEPPCA(row scanner) (seppCARow, error) {
	var v seppCARow

	if err := row.Scan(&v.CertPEM, &v.key); err != nil {
		return seppCARow{}, err
	}

	return v, nil
}
