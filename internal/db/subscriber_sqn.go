// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"sync"

	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/sqn"
)

type AdvanceSQNPayload struct {
	IMSI        string `json:"imsi"`
	ResyncAuts  string `json:"resyncAuts,omitempty"`
	ResyncRand  string `json:"resyncRand,omitempty"`
	ResyncSQNms string `json:"resyncSqnMs,omitempty"`
	Domain      string `json:"domain,omitempty"`
}

const SQNDomainIMS = "ims"

type AdvancedCredentials struct {
	PermanentKey   string `json:"permanentKey"`
	Opc            string `json:"opc"`
	SequenceNumber string `json:"sequenceNumber"`
}

type sqnAdvance struct {
	PermanentKey       string `json:"permanentKey"`
	Opc                string `json:"opc"`
	SequenceNumber     string `json:"sequenceNumber"`
	SubscriberID       string `json:"subscriberID,omitempty"`
	SealedPermanentKey []byte `json:"sealedPermanentKey,omitempty"`
	SealedOpc          []byte `json:"sealedOpc,omitempty"`
}

const sqnLockShards = 256

var sqnLocks [sqnLockShards]sync.Mutex

func lockSQN(imsi string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(imsi))

	mu := &sqnLocks[h.Sum32()%sqnLockShards]
	mu.Lock()

	return mu
}

const maxSQNCASAttempts = 16

func (db *Database) applyAdvanceSubscriberSQN(ctx context.Context, payload *AdvanceSQNPayload) (any, error) {
	if _, ok := applyInfoFrom(ctx); ok {
		creds, advanced, err := db.casSubscriberSQN(ctx, payload)
		if err != nil {
			return nil, err
		}

		if !advanced {
			return nil, fmt.Errorf("sequence number for subscriber %s changed during apply", payload.IMSI)
		}

		return creds, nil
	}

	defer lockSQN(payload.IMSI).Unlock()

	for range maxSQNCASAttempts {
		creds, advanced, err := db.casSubscriberSQN(ctx, payload)
		if err != nil {
			return nil, err
		}

		if advanced {
			return creds, nil
		}
	}

	return nil, fmt.Errorf("sequence number for subscriber %s contended beyond %d attempts", payload.IMSI, maxSQNCASAttempts)
}

func (db *Database) casSubscriberSQN(ctx context.Context, payload *AdvanceSQNPayload) (*sqnAdvance, bool, error) {
	row, err := scanSubscriberRow(db.runner(ctx).QueryRowContext(ctx, getSubscriberSQL, payload.IMSI))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, ErrNotFound
		}

		return nil, false, fmt.Errorf("read subscriber %s: %w", payload.IMSI, err)
	}

	if len(row.permanentKey) == 0 || len(row.opc) == 0 {
		return nil, false, invalidCommand(fmt.Errorf("subscriber %s missing key material", payload.IMSI))
	}

	sealedKey, sealedOpc := isSealed(row.permanentKey), isSealed(row.opc)

	if (sealedKey || sealedOpc) && payload.ResyncAuts != "" {
		return nil, false, invalidCommand(fmt.Errorf("subscriber %s: the AUTS of an encrypted subscriber must be resolved before proposing", payload.IMSI))
	}

	plain := row.Subscriber
	if !sealedKey {
		plain.PermanentKey = string(row.permanentKey)
	}

	if !sealedOpc {
		plain.Opc = string(row.opc)
	}

	next, err := nextSQN(plain, payload)
	if err != nil {
		return nil, false, invalidCommand(err)
	}

	res, err := db.runner(ctx).ExecContext(ctx, casSubscriberSeqNumSQL, next, payload.IMSI, row.SequenceNumber)
	if err != nil {
		return nil, false, fmt.Errorf("query failed: %w", err)
	}

	rowsAffected, err := res.RowsAffected()
	if err != nil {
		return nil, false, fmt.Errorf("rows affected: %w", err)
	}

	if rowsAffected != 1 {
		return nil, false, nil
	}

	out := &sqnAdvance{PermanentKey: plain.PermanentKey, Opc: plain.Opc, SequenceNumber: next}

	if sealedKey {
		out.SealedPermanentKey = row.permanentKey
	}

	if sealedOpc {
		out.SealedOpc = row.opc
	}

	if sealedKey || sealedOpc {
		out.SubscriberID = row.ID
	}

	return out, true, nil
}

func isSealed(value []byte) bool {
	_, err := encryption.Term(value)

	return !errors.Is(err, encryption.ErrNotEncrypted)
}

func nextSQN(row Subscriber, payload *AdvanceSQNPayload) (string, error) {
	switch payload.Domain {
	case "":
		if payload.ResyncSQNms != "" {
			return sqn.NextFromResync(payload.ResyncSQNms)
		}

		return sqn.Next(row.SequenceNumber, row.Opc, row.PermanentKey, payload.ResyncAuts, payload.ResyncRand)
	case SQNDomainIMS:
		if payload.ResyncSQNms != "" {
			return sqn.NextIMSFromResync(row.SequenceNumber, payload.ResyncSQNms)
		}

		if payload.ResyncAuts != "" {
			return sqn.NextIMSResync(row.SequenceNumber, row.Opc, row.PermanentKey, payload.ResyncAuts, payload.ResyncRand)
		}

		return sqn.NextIMS(row.SequenceNumber)
	default:
		return "", fmt.Errorf("unknown sequence number domain %q", payload.Domain)
	}
}

func (db *Database) AdvanceSubscriberSQN(ctx context.Context, imsi, resyncAuts, resyncRand string) (*AdvancedCredentials, error) {
	return db.advanceSubscriberSQN(ctx, &AdvanceSQNPayload{IMSI: imsi, ResyncAuts: resyncAuts, ResyncRand: resyncRand})
}

func (db *Database) AdvanceSubscriberIMSSQN(ctx context.Context, imsi, resyncAuts, resyncRand string) (*AdvancedCredentials, error) {
	return db.advanceSubscriberSQN(ctx, &AdvanceSQNPayload{IMSI: imsi, ResyncAuts: resyncAuts, ResyncRand: resyncRand, Domain: SQNDomainIMS})
}

func (db *Database) advanceSubscriberSQN(ctx context.Context, payload *AdvanceSQNPayload) (_ *AdvancedCredentials, err error) {
	ctx, finish := startDBQueryNamed(ctx, "UPDATE "+SubscribersTableName+" (advance sqn)", SubscribersTableName, "UPDATE")
	defer func() { finish(err) }()

	if err := db.requireUnlocked(ctx); err != nil {
		return nil, fmt.Errorf("advance sequence number for subscriber %s: %w", payload.IMSI, err)
	}

	if err := db.verifySQNResync(ctx, payload); err != nil {
		return nil, err
	}

	advanced, err := opAdvanceSubscriberSQN.Invoke(ctx, db, payload)
	if err != nil {
		return nil, err
	}

	if advanced == nil {
		err = fmt.Errorf("advance sequence number for subscriber %s: leader returned no credentials", payload.IMSI)
		return nil, err
	}

	k, err := db.openSecretText(ctx, advanced.PermanentKey, advanced.SealedPermanentKey, permanentKeyColumn.at(advanced.SubscriberID))
	if err != nil {
		return nil, fmt.Errorf("subscriber %s: %w", payload.IMSI, err)
	}

	opc, err := db.openSecretText(ctx, advanced.Opc, advanced.SealedOpc, opcColumn.at(advanced.SubscriberID))
	if err != nil {
		return nil, fmt.Errorf("subscriber %s: %w", payload.IMSI, err)
	}

	return &AdvancedCredentials{PermanentKey: k, Opc: opc, SequenceNumber: advanced.SequenceNumber}, nil
}

func (db *Database) openSecretText(ctx context.Context, plaintext string, sealed []byte, loc encryption.Location) (string, error) {
	if sealed == nil {
		sealed = []byte(plaintext)
	}

	opened, _, err := db.openText(ctx, sealed, loc, requireSecret)

	return opened, err
}

func (db *Database) verifySQNResync(ctx context.Context, payload *AdvanceSQNPayload) error {
	if payload.ResyncAuts == "" {
		return nil
	}

	row, err := scanSubscriberRow(db.reader().QueryRowContext(ctx, getSubscriberSQL, payload.IMSI))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}

		return fmt.Errorf("read subscriber %s: %w", payload.IMSI, err)
	}

	if len(row.permanentKey) == 0 || len(row.opc) == 0 {
		return invalidCommand(fmt.Errorf("subscriber %s missing key material", payload.IMSI))
	}

	k, opc, err := db.openSubscriberKeys(ctx, row)
	if err != nil {
		return err
	}

	sqnMS, err := sqn.ResyncHex(opc, k, payload.ResyncAuts, payload.ResyncRand)
	if err != nil {
		return invalidCommand(err)
	}

	payload.ResyncSQNms = sqnMS
	payload.ResyncAuts = ""
	payload.ResyncRand = ""

	return nil
}
