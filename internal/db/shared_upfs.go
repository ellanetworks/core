// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const sharedUPFSchema = 35

var ErrUPFInvitationInvalid = errors.New("invalid, expired or already used UPF invitation")

type sharedUPFRecord struct {
	Name           string
	Digest         []byte
	Expires        int64
	Fingerprint    string
	FlowAccounting bool
	Address        string
}

type upfAddress struct{ Name, Fingerprint, Address string }

type (
	EnrolledUPF   struct{ Name, Fingerprint, Address string }
	controllerPin struct{ NodeID, Pin string }
)

var (
	opInviteUPF     = registerChangesetOp("InviteUPF", (*Database).applyInviteUPF, RequireSchema(sharedUPFSchema))
	opEnrollUPF     = registerChangesetOp("EnrollUPF", (*Database).applyEnrollUPF, RequireSchema(sharedUPFSchema), AffectsTopic(TopicUPFs))
	opSetUPFAddress = registerChangesetOp("SetUPFAddress", (*Database).applySetUPFAddress, RequireSchema(sharedUPFSchema), AffectsTopic(TopicUPFs))
	opPublishUPFPin = registerChangesetOp("PublishUPFController", (*Database).applyPublishUPFPin, RequireSchema(sharedUPFSchema))
	opSetSharedUPF  = registerChangesetOp("SetSharedUPF", (*Database).applySetSharedUPF, RequireSchema(sharedUPFSchema), AffectsTopic(TopicFlowAccountingSettings, TopicUPFs))
)

func (db *Database) applyInviteUPF(ctx context.Context, p *sharedUPFRecord) (any, error) {
	r := db.runner(ctx)

	res, err := r.ExecContext(ctx, `INSERT INTO cluster_upfs(name,digest,expires,fingerprint,flow_accounting) VALUES(?,?,?,'',?)
		ON CONFLICT(name) DO UPDATE SET digest=excluded.digest, expires=excluded.expires, fingerprint='',
		flow_accounting=excluded.flow_accounting, revoked=0, draining=0, address=''
		WHERE cluster_upfs.revoked=1 OR (cluster_upfs.digest IS NOT NULL AND cluster_upfs.expires<=?)`,
		p.Name, p.Digest, p.Expires, p.FlowAccounting, applyTime(ctx).Unix())
	if err != nil {
		return nil, err
	}

	return nil, requireUPFRow(res, ErrAlreadyExists)
}

func (db *Database) applyEnrollUPF(ctx context.Context, p *sharedUPFRecord) (any, error) {
	res, err := db.runner(ctx).ExecContext(ctx, `UPDATE cluster_upfs SET digest=NULL,expires=0,fingerprint=?,address=? WHERE name=? AND digest=? AND expires>?`, p.Fingerprint, p.Address, p.Name, p.Digest, applyTime(ctx).Unix())
	if err != nil {
		return nil, err
	}

	return nil, requireUPFRow(res, ErrUPFInvitationInvalid)
}

func requireUPFRow(result sql.Result, missing error) error {
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return missing
	}

	return err
}

func (db *Database) applyPublishUPFPin(ctx context.Context, p *controllerPin) (any, error) {
	res, err := db.runner(ctx).ExecContext(ctx, `INSERT INTO upf_controllers(nodeID,pin) SELECT nodeID,? FROM cluster_members WHERE nodeID=? ON CONFLICT(nodeID) DO UPDATE SET pin=excluded.pin`, p.Pin, p.NodeID)
	if err != nil {
		return nil, err
	}

	return nil, requireUPFRow(res, ErrNotFound)
}

func (db *Database) PublishUPFController(ctx context.Context, node, pin string) error {
	if err := db.checkOpSchema(sharedUPFSchema); err != nil {
		return err
	}

	var current string

	err := db.reader().QueryRowContext(ctx, `SELECT pin FROM upf_controllers WHERE nodeID=?`, node).Scan(&current)
	if err == nil && current == pin {
		return nil
	}

	if err != nil && err != sql.ErrNoRows {
		return err
	}

	_, err = opPublishUPFPin.Invoke(ctx, db, &controllerPin{node, pin})

	return err
}

func (db *Database) UPFControllerPins(ctx context.Context) (uint64, []string, error) {
	if err := db.checkOpSchema(sharedUPFSchema); err != nil {
		return 0, nil, err
	}

	rows, err := db.reader().QueryContext(ctx, `SELECT lastApplied,pin FROM fsm_state CROSS JOIN upf_controllers ORDER BY pin`)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = rows.Close() }()

	var (
		version uint64
		pins    []string
	)

	for rows.Next() {
		var pin string
		if err := rows.Scan(&version, &pin); err != nil {
			return 0, nil, err
		}

		pins = append(pins, pin)
	}

	return version, pins, rows.Err()
}

func (db *Database) CreateUPFInvitation(ctx context.Context, name string, digest []byte, expires time.Time) error {
	flows, err := db.IsFlowAccountingEnabled(ctx)
	if err != nil {
		return err
	}

	_, err = opInviteUPF.Invoke(ctx, db, &sharedUPFRecord{Name: name, Digest: digest, Expires: expires.Unix(), FlowAccounting: flows})

	return err
}

func (db *Database) RedeemUPFInvitation(ctx context.Context, name, fingerprint, address string, digest []byte) error {
	if len(digest) != 32 {
		return ErrUPFInvitationInvalid
	}

	_, err := opEnrollUPF.Invoke(ctx, db, &sharedUPFRecord{Name: name, Digest: digest, Fingerprint: fingerprint, Address: address})

	return err
}

func (db *Database) applySetUPFAddress(ctx context.Context, p *upfAddress) (any, error) {
	res, err := db.runner(ctx).ExecContext(ctx, `UPDATE cluster_upfs SET address=? WHERE name=? AND fingerprint=? AND digest IS NULL AND revoked=0`, p.Address, p.Name, p.Fingerprint)
	if err != nil {
		return nil, err
	}

	return nil, requireUPFRow(res, ErrNotFound)
}

func (db *Database) SetUPFAddress(ctx context.Context, name, fingerprint, address string) error {
	if err := db.checkOpSchema(sharedUPFSchema); err != nil {
		return err
	}

	var current string

	err := db.reader().QueryRowContext(ctx, `SELECT address FROM cluster_upfs WHERE name=? AND fingerprint=? AND digest IS NULL AND revoked=0`, name, fingerprint).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}

	if err != nil || current == address {
		return err
	}

	_, err = opSetUPFAddress.Invoke(ctx, db, &upfAddress{Name: name, Fingerprint: fingerprint, Address: address})

	return err
}

func (db *Database) EnrolledUPFs(ctx context.Context) ([]EnrolledUPF, error) {
	if db.cachedAppliedSchema() < sharedUPFSchema {
		return nil, nil
	}

	return queryAll(ctx, db.reader(), `SELECT name,fingerprint,address FROM cluster_upfs WHERE digest IS NULL AND revoked=0 ORDER BY name`, func(row scanner) (EnrolledUPF, error) {
		var u EnrolledUPF

		err := row.Scan(&u.Name, &u.Fingerprint, &u.Address)

		return u, err
	})
}

func (db *Database) UPFKeyEnrolled(ctx context.Context, name, fingerprint string) (bool, error) {
	if err := db.checkOpSchema(sharedUPFSchema); err != nil {
		return false, err
	}

	var enrolled bool

	err := db.reader().QueryRowContext(ctx, `SELECT fingerprint=? AND digest IS NULL AND revoked=0 FROM cluster_upfs WHERE name=?`, fingerprint, name).Scan(&enrolled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	return enrolled, err
}

func (db *Database) PendingUPFInvitations(ctx context.Context) ([]string, error) {
	if db.cachedAppliedSchema() < sharedUPFSchema {
		return nil, nil
	}

	return queryAll(ctx, db.reader(), `SELECT name FROM cluster_upfs WHERE digest IS NOT NULL AND expires > ? ORDER BY name`, func(row scanner) (string, error) {
		var name string

		err := row.Scan(&name)

		return name, err
	}, time.Now().Unix())
}

type sharedUPFSetting struct{ Name, Action string }

func (db *Database) applySetSharedUPF(ctx context.Context, p *sharedUPFSetting) (any, error) {
	var query string

	switch p.Action {
	case "revoke":
		res, err := db.runner(ctx).ExecContext(ctx, `UPDATE cluster_upfs SET revoked=1,digest=NULL,fingerprint='',expires=0,address='' WHERE name=?`, p.Name)
		if err != nil {
			return nil, err
		}

		return nil, requireUPFRow(res, ErrNotFound)
	case "drain", "resume":
		query = `UPDATE cluster_upfs SET draining=? WHERE name=? AND digest IS NULL AND revoked=0`
	case "enable-flows", "disable-flows":
		query = `UPDATE cluster_upfs SET flow_accounting=? WHERE name=? AND digest IS NULL AND revoked=0`
	default:
		return nil, ErrInvalidCommand
	}

	res, err := db.runner(ctx).ExecContext(ctx, query, p.Action == "drain" || p.Action == "enable-flows", p.Name)
	if err != nil {
		return nil, err
	}

	return nil, requireUPFRow(res, ErrNotFound)
}

func (db *Database) SetSharedUPF(ctx context.Context, name, action string) error {
	_, err := opSetSharedUPF.Invoke(ctx, db, &sharedUPFSetting{Name: name, Action: action})
	return err
}

func (db *Database) SharedUPFSettings(ctx context.Context, name, fingerprint string) (draining, flows bool, err error) {
	if err := db.checkOpSchema(sharedUPFSchema); err != nil {
		return false, false, err
	}

	err = db.reader().QueryRowContext(ctx, `SELECT draining,flow_accounting FROM cluster_upfs WHERE name=? AND fingerprint=? AND digest IS NULL AND revoked=0`, name, fingerprint).Scan(&draining, &flows)

	return
}

func (db *Database) SharedUPFNames(ctx context.Context) ([]string, error) {
	if db.cachedAppliedSchema() < sharedUPFSchema {
		return nil, nil
	}

	return queryAll(ctx, db.reader(), `SELECT name FROM cluster_upfs WHERE revoked=0 AND (digest IS NULL OR expires>?) ORDER BY name`, func(row scanner) (string, error) {
		var name string

		err := row.Scan(&name)

		return name, err
	}, time.Now().Unix())
}
