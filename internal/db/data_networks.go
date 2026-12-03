// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

// SPDX-FileCopyrightText: Ella Networks Inc.

package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
)

const DataNetworksTableName = "data_networks"

const (
	EmergencyOff         = "off"
	EmergencySIMRequired = "sim_required"
	EmergencyAnyPhone    = "any_phone"

	EmergencyARP    = 1
	LowestPolicyARP = 2

	emergencySchema = 32
)

const (
	dataNetworkColumns       = "id, name, ipPool, ipv6Pool, dns, mtu, ims, emergency"
	dataNetworkColumnsV31    = "id, name, ipPool, ipv6Pool, dns, mtu, ims, '" + EmergencyOff + "'"
	listDataNetworksPagedSQL = "SELECT %s, COUNT(*) OVER() from " + DataNetworksTableName + " ORDER BY id LIMIT ? OFFSET ?"
	listAllDataNetworksSQL   = "SELECT %s FROM " + DataNetworksTableName + " ORDER BY id ASC"
	getDataNetworkSQL        = "SELECT %s from " + DataNetworksTableName + " WHERE name==?"
	getDataNetworkByIDSQL    = "SELECT %s FROM " + DataNetworksTableName + " WHERE id==?"
	createDataNetworkSQL     = "INSERT INTO " + DataNetworksTableName + " (id, name, ipPool, ipv6Pool, dns, mtu, ims, emergency) VALUES (?, ?, ?, ?, ?, ?, ?, ?)"
	createDataNetworkV31SQL  = "INSERT INTO " + DataNetworksTableName + " (id, name, ipPool, ipv6Pool, dns, mtu, ims) VALUES (?, ?, ?, ?, ?, ?, ?)"
	editDataNetworkSQL       = "UPDATE " + DataNetworksTableName + " SET ipPool=?, ipv6Pool=?, dns=?, mtu=?, ims=?, emergency=? WHERE name==?"
	editDataNetworkV31SQL    = "UPDATE " + DataNetworksTableName + " SET ipPool=?, ipv6Pool=?, dns=?, mtu=?, ims=? WHERE name==?"
	deleteDataNetworkSQL     = "DELETE FROM " + DataNetworksTableName + " WHERE name==?"
	countDataNetworksSQL     = "SELECT COUNT(*) FROM " + DataNetworksTableName
)

func (db *Database) dataNetworkSQL(query string) string {
	if db.cachedAppliedSchema() < emergencySchema {
		return fmt.Sprintf(query, dataNetworkColumnsV31)
	}

	return fmt.Sprintf(query, dataNetworkColumns)
}

func dataNetworkEmergency(dn *DataNetwork) string {
	if dn.Emergency == "" {
		return EmergencyOff
	}

	return dn.Emergency
}

func isOneEmergencyError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "idx_data_networks_one_emergency")
}

func (db *Database) EmergencySupported() bool {
	return db.cachedAppliedSchema() >= emergencySchema
}

type DataNetwork struct {
	ID        string // UUIDv7
	Name      string
	IPv4Pool  string
	IPv6Pool  string
	DNS       string
	MTU       int32
	IMS       bool
	Emergency string
}

type dataNetworkV31 struct {
	ID       string
	Name     string
	IPv4Pool string
	IPv6Pool string
	DNS      string
	MTU      int32
	IMS      bool
}

func (dn *DataNetwork) v31() *dataNetworkV31 {
	return &dataNetworkV31{ID: dn.ID, Name: dn.Name, IPv4Pool: dn.IPv4Pool, IPv6Pool: dn.IPv6Pool, DNS: dn.DNS, MTU: dn.MTU, IMS: dn.IMS}
}

func (dn DataNetwork) ServesIMS() bool {
	return dn.IMS || dn.EmergencyEnabled()
}

func (dn DataNetwork) EmergencyEnabled() bool {
	return dn.Emergency != "" && dn.Emergency != EmergencyOff
}

func (db *Database) ListDataNetworksPage(ctx context.Context, page, perPage int) (_ []DataNetwork, _ int, err error) {
	ctx, finish := startDBQueryNamed(ctx, "SELECT "+DataNetworksTableName+" (paged)", DataNetworksTableName, "SELECT", attribute.Int("ella.db.page", page), attribute.Int("ella.db.page_size", perPage))
	defer func() { finish(err) }()

	dataNetworks, count, err := queryPageWithTotal(ctx, db.reader(), db.dataNetworkSQL(listDataNetworksPagedSQL), scanDataNetwork, perPage, (page-1)*perPage)
	if err != nil {
		return nil, 0, fmt.Errorf("query failed: %w", err)
	}

	if len(dataNetworks) == 0 {
		fallbackCount, err := db.CountDataNetworks(ctx)
		if err != nil {
			return nil, 0, fmt.Errorf("count failed: %w", err)
		}

		return nil, fallbackCount, nil
	}

	return dataNetworks, count, nil
}

func (db *Database) ListAllDataNetworks(ctx context.Context) (_ []DataNetwork, err error) {
	ctx, finish := startDBQuery(ctx, DataNetworksTableName, "SELECT")
	defer func() { finish(err) }()

	dataNetworks, err := queryAll(ctx, db.reader(), db.dataNetworkSQL(listAllDataNetworksSQL), scanDataNetwork)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return dataNetworks, nil
}

func (db *Database) GetDataNetwork(ctx context.Context, name string) (_ *DataNetwork, err error) {
	ctx, finish := startDBQuery(ctx, DataNetworksTableName, "SELECT")
	defer func() { finish(err) }()

	row, err := scanDataNetwork(db.reader().QueryRowContext(ctx, db.dataNetworkSQL(getDataNetworkSQL), name))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, fmt.Errorf("query failed: %w", err)
	}

	return &row, nil
}

func (db *Database) GetDataNetworkByID(ctx context.Context, id string) (_ *DataNetwork, err error) {
	ctx, finish := startDBQuery(ctx, DataNetworksTableName, "SELECT")
	defer func() { finish(err) }()

	row, err := scanDataNetwork(db.reader().QueryRowContext(ctx, db.dataNetworkSQL(getDataNetworkByIDSQL), id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, fmt.Errorf("query failed: %w", err)
	}

	return &row, nil
}

func (db *Database) CreateDataNetwork(ctx context.Context, dataNetwork *DataNetwork) (err error) {
	ctx, finish := startDBQuery(ctx, DataNetworksTableName, "INSERT")
	defer func() { finish(err) }()

	if dataNetwork.ID == "" {
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("generate data network id: %w", err)
		}

		dataNetwork.ID = id.String()
	}

	if db.EmergencySupported() {
		_, err = opCreateDataNetworkEmergency.Invoke(ctx, db, dataNetwork)
	} else if dataNetwork.EmergencyEnabled() {
		err = ErrMigrationPending
	} else {
		_, err = opCreateDataNetwork.Invoke(ctx, db, dataNetwork.v31())
	}

	if err != nil {
		return err
	}

	return nil
}

func (db *Database) UpdateDataNetwork(ctx context.Context, dataNetwork *DataNetwork) (err error) {
	ctx, finish := startDBQuery(ctx, DataNetworksTableName, "UPDATE")
	defer func() { finish(err) }()

	if db.EmergencySupported() {
		_, err = opUpdateDataNetworkEmergency.Invoke(ctx, db, dataNetwork)
	} else if dataNetwork.EmergencyEnabled() {
		err = ErrMigrationPending
	} else {
		_, err = opUpdateDataNetwork.Invoke(ctx, db, dataNetwork.v31())
	}

	if err != nil {
		return err
	}

	return nil
}

func (db *Database) DeleteDataNetwork(ctx context.Context, name string) (err error) {
	ctx, finish := startDBQuery(ctx, DataNetworksTableName, "DELETE")
	defer func() { finish(err) }()

	_, err = opDeleteDataNetwork.Invoke(ctx, db, &stringPayload{Value: name})
	if err != nil {
		return err
	}

	return nil
}

func (db *Database) CountDataNetworks(ctx context.Context) (_ int, err error) {
	ctx, finish := startDBQuery(ctx, DataNetworksTableName, "SELECT")
	defer func() { finish(err) }()

	count, err := queryCount(ctx, db.reader(), countDataNetworksSQL)
	if err != nil {
		return 0, fmt.Errorf("query failed: %w", err)
	}

	return count, nil
}

func scanDataNetwork(row scanner) (DataNetwork, error) {
	var v DataNetwork

	if err := row.Scan(&v.ID, &v.Name, &v.IPv4Pool, &v.IPv6Pool, &v.DNS, &v.MTU, &v.IMS, &v.Emergency); err != nil {
		return DataNetwork{}, err
	}

	return v, nil
}
