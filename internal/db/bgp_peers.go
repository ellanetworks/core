// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
)

const BGPPeersTableName = "bgp_peers"

const countBGPPeerSQL = "SELECT COUNT(*) FROM " + BGPPeersTableName + " WHERE id==?"

const (
	listBGPPeersPagedSQL    = "SELECT id, address, remoteAS, holdTime, password, description, NULL, COUNT(*) OVER() FROM " + BGPPeersTableName + " ORDER BY id ASC LIMIT ? OFFSET ?"
	listAllBGPPeersSQL      = "SELECT id, address, remoteAS, holdTime, password, description, NULL FROM " + BGPPeersTableName + " ORDER BY id ASC"
	getBGPPeerSQL           = "SELECT id, address, remoteAS, holdTime, password, description, NULL FROM " + BGPPeersTableName + " WHERE id==?"
	createBGPPeerSQL        = "INSERT INTO " + BGPPeersTableName + " (address, remoteAS, holdTime, password, description) VALUES (?, ?, ?, ?, ?)"
	updateBGPPeerSQL        = "UPDATE " + BGPPeersTableName + " SET address=?, remoteAS=?, holdTime=?, password=?, description=? WHERE id==?"
	listBGPPeersPagedV32SQL = "SELECT id, address, remoteAS, holdTime, password, description, cipherID, COUNT(*) OVER() FROM " + BGPPeersTableName + " ORDER BY id ASC LIMIT ? OFFSET ?"
	listAllBGPPeersV32SQL   = "SELECT id, address, remoteAS, holdTime, password, description, cipherID FROM " + BGPPeersTableName + " ORDER BY id ASC"
	getBGPPeerV32SQL        = "SELECT id, address, remoteAS, holdTime, password, description, cipherID FROM " + BGPPeersTableName + " WHERE id==?"
	createBGPPeerV32SQL     = "INSERT INTO " + BGPPeersTableName + " (address, remoteAS, holdTime, password, description, cipherID) VALUES (?, ?, ?, ?, ?, ?)"
	updateBGPPeerV32SQL     = "UPDATE " + BGPPeersTableName + " SET address=?, remoteAS=?, holdTime=?, password=?, description=?, cipherID=? WHERE id==?"
	deleteBGPPeerSQL        = "DELETE FROM " + BGPPeersTableName + " WHERE id==?"
	countBGPPeersSQL        = "SELECT COUNT(*) FROM " + BGPPeersTableName
)

type BGPPeer struct {
	ID                  int
	Address             string
	RemoteAS            int
	HoldTime            int
	Password            string
	Description         string
	PasswordUnavailable bool
}

type bgpPeerRow struct {
	BGPPeer
	password []byte
	cipherID []byte
}

type bgpPeerWrite struct {
	peer     *BGPPeer
	password any
	cipherID []byte
}

func (db *Database) bgpPeersHaveCipherID() bool {
	return !errors.Is(db.checkOpSchema(encryptionSchema), ErrMigrationPending)
}

func (db *Database) bgpPeerSQL(before, since string) string {
	if db.bgpPeersHaveCipherID() {
		return since
	}

	return before
}

func (db *Database) sealBGPPeer(ctx context.Context, peer *BGPPeer) (*bgpPeerWrite, error) {
	s, err := db.sealer(ctx)
	if err != nil {
		return nil, err
	}

	w := &bgpPeerWrite{peer: peer, password: peer.Password}

	if !s.on || peer.Password == "" {
		return w, nil
	}

	w.cipherID = newCipherID()

	sealed, err := s.seal([]byte(peer.Password), bgpPasswordColumn.at(cipherIDRow(w.cipherID)))
	if err != nil {
		return nil, err
	}

	w.password = sealed

	return w, nil
}

func (db *Database) openBGPPeers(ctx context.Context, rows []bgpPeerRow) ([]BGPPeer, error) {
	if rows == nil {
		return nil, nil
	}

	peers := make([]BGPPeer, 0, len(rows))

	for _, row := range rows {
		peer, err := db.openBGPPeer(ctx, row)
		if err != nil {
			return nil, err
		}

		peers = append(peers, peer)
	}

	return peers, nil
}

func (db *Database) openBGPPeer(ctx context.Context, row bgpPeerRow) (BGPPeer, error) {
	peer := row.BGPPeer

	password, ok, err := db.openText(ctx, row.password, bgpPasswordColumn.at(cipherIDRow(row.cipherID)), omitUnavailable)
	if err != nil {
		return BGPPeer{}, fmt.Errorf("BGP peer %d: %w", row.ID, err)
	}

	peer.Password, peer.PasswordUnavailable = password, !ok

	return peer, nil
}

func (db *Database) ListBGPPeersPage(ctx context.Context, page, perPage int) (_ []BGPPeer, _ int, err error) {
	ctx, finish := startDBQueryNamed(ctx, "SELECT "+BGPPeersTableName+" (paged)", BGPPeersTableName, "SELECT", attribute.Int("ella.db.page", page), attribute.Int("ella.db.page_size", perPage))
	defer func() { finish(err) }()

	rows, count, err := queryPageWithTotal(ctx, db.reader(), db.bgpPeerSQL(listBGPPeersPagedSQL, listBGPPeersPagedV32SQL), scanBGPPeer, perPage, (page-1)*perPage)
	if err != nil {
		return nil, 0, fmt.Errorf("query failed: %w", err)
	}

	peers, err := db.openBGPPeers(ctx, rows)
	if err != nil {
		return nil, 0, err
	}

	if len(peers) == 0 {
		fallbackCount, err := db.CountBGPPeers(ctx)
		if err != nil {
			return nil, 0, fmt.Errorf("count failed: %w", err)
		}

		return nil, fallbackCount, nil
	}

	return peers, count, nil
}

func (db *Database) ListAllBGPPeers(ctx context.Context) (_ []BGPPeer, err error) {
	ctx, finish := startDBQuery(ctx, BGPPeersTableName, "SELECT")
	defer func() { finish(err) }()

	rows, err := queryAll(ctx, db.reader(), db.bgpPeerSQL(listAllBGPPeersSQL, listAllBGPPeersV32SQL), scanBGPPeer)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return db.openBGPPeers(ctx, rows)
}

func (db *Database) GetBGPPeer(ctx context.Context, id int) (_ *BGPPeer, err error) {
	ctx, finish := startDBQuery(ctx, BGPPeersTableName, "SELECT")
	defer func() { finish(err) }()

	row, err := scanBGPPeer(db.reader().QueryRowContext(ctx, db.bgpPeerSQL(getBGPPeerSQL, getBGPPeerV32SQL), id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, fmt.Errorf("query failed: %w", err)
	}

	peer, err := db.openBGPPeer(ctx, row)
	if err != nil {
		return nil, err
	}

	return &peer, nil
}

func (db *Database) CreateBGPPeer(ctx context.Context, peer *BGPPeer) (err error) {
	ctx, finish := startDBQuery(ctx, BGPPeersTableName, "INSERT")
	defer func() { finish(err) }()

	w, err := db.sealBGPPeer(ctx, peer)
	if err != nil {
		return err
	}

	result, err := db.applyCreateBGPPeer(ctx, w)
	if err != nil {
		return err
	}

	peer.ID = result.(int)

	db.publishOpTopics([]Topic{TopicBGPPeers}, 0)

	return nil
}

func (db *Database) UpdateBGPPeer(ctx context.Context, peer *BGPPeer) (err error) {
	ctx, finish := startDBQuery(ctx, BGPPeersTableName, "UPDATE")
	defer func() { finish(err) }()

	w, err := db.sealBGPPeer(ctx, peer)
	if err != nil {
		return err
	}

	_, err = db.applyUpdateBGPPeer(ctx, w)
	if err != nil {
		return err
	}

	db.publishOpTopics([]Topic{TopicBGPPeers}, 0)

	return nil
}

func (db *Database) DeleteBGPPeer(ctx context.Context, id int) (err error) {
	ctx, finish := startDBQuery(ctx, BGPPeersTableName, "DELETE")
	defer func() { finish(err) }()

	_, err = db.applyDeleteBGPPeer(ctx, &intPayload{Value: id})
	if err != nil {
		return err
	}

	db.publishOpTopics([]Topic{TopicBGPPeers}, 0)

	return nil
}

func (db *Database) BGPPeerExists(ctx context.Context, id int) (err error) {
	ctx, finish := startDBQuery(ctx, BGPPeersTableName, "SELECT")
	defer func() { finish(err) }()

	n, err := queryCount(ctx, db.reader(), countBGPPeerSQL, id)
	if err != nil {
		return fmt.Errorf("query failed: %w", err)
	}

	if n == 0 {
		return ErrNotFound
	}

	return nil
}

func (db *Database) CountBGPPeers(ctx context.Context) (_ int, err error) {
	ctx, finish := startDBQuery(ctx, BGPPeersTableName, "SELECT")
	defer func() { finish(err) }()

	count, err := queryCount(ctx, db.reader(), countBGPPeersSQL)
	if err != nil {
		return 0, fmt.Errorf("query failed: %w", err)
	}

	return count, nil
}

func scanBGPPeer(row scanner) (bgpPeerRow, error) {
	var v bgpPeerRow

	if err := row.Scan(&v.ID, &v.Address, &v.RemoteAS, &v.HoldTime, &v.password, &v.Description, &v.cipherID); err != nil {
		return bgpPeerRow{}, err
	}

	return v, nil
}
