// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/api/server"
	"github.com/ellanetworks/core/internal/cluster/listener"
	"github.com/ellanetworks/core/internal/cluster/pkiagent"
	"github.com/ellanetworks/core/internal/cluster/pkiissuer"
	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/encryption/keymanager"
	"github.com/ellanetworks/core/internal/pki"
)

type encryptedLeader struct {
	db      *db.Database
	keyPath string
	issuer  *pkiissuer.Service
	addr    string
}

func fileKeyConfig(path string) config.Encryption {
	return config.Encryption{Key: config.EncryptionKey{Type: config.KeyTypeFile, FilePath: path}}
}

func startEncryptedLeader(t *testing.T, ctx context.Context) *encryptedLeader {
	t.Helper()

	const clusterID = "encrypted-cluster"

	keyPath := filepath.Join(t.TempDir(), "encryption.key")
	keys := keymanager.New(fileKeyConfig(keyPath), t.TempDir())

	leaderDB, err := db.NewDatabaseWithoutRaft(ctx, filepath.Join(t.TempDir(), "leader.db"), db.WithClusterKeys(keys))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = leaderDB.Close() })

	keys.Attach(leaderDB, nil)

	if err := keys.Unlock(ctx); err != nil {
		t.Fatalf("the leader does not unlock its new keys: %v", err)
	}

	if keys.UnlockedWith() == "" {
		t.Fatal("the new cluster is not encrypted")
	}

	server.SetClusterKeys(keys)
	t.Cleanup(func() { server.SetClusterKeys(nil) })

	if err := leaderDB.UpdateOperatorClusterID(ctx, clusterID); err != nil {
		t.Fatal(err)
	}

	agent := pkiagent.NewAgent("1", clusterID, t.TempDir(), "")
	if err := agent.GenerateAndPersist(); err != nil {
		t.Fatal(err)
	}

	leaf := agent.Leaf().Leaf
	if err := leaderDB.UpsertClusterNodeCert(ctx, &db.ClusterNodeCert{
		NodeID: "1", Fingerprint: pki.Fingerprint(leaf), CertPEM: string(pki.EncodeCertPEM(leaf)), AddedAt: time.Now().Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	issuer := pkiissuer.New(leaderDB, func() string { return pki.Fingerprint(agent.Leaf().Leaf) })
	if err := issuer.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}

	ln, addr := newE2EListener(t, agent, func(string) listener.PinResult { return listener.PinResult{} })
	server.RegisterBootstrapALPN(ln, issuer)
	ln.Register(listener.ALPNHTTP, func(conn net.Conn) { _ = conn.Close() })

	if err := ln.Start(ctx); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(ln.Stop)

	return &encryptedLeader{db: leaderDB, keyPath: keyPath, issuer: issuer, addr: addr}
}

func newJoiner(t *testing.T, ctx context.Context, nodeID, keyPath string) *pkiagent.Agent {
	t.Helper()

	keys := keymanager.New(fileKeyConfig(keyPath), t.TempDir())

	joinerDB, err := db.NewDatabaseWithoutRaft(ctx, filepath.Join(t.TempDir(), "joiner.db"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = joinerDB.Close() })

	keys.Attach(joinerDB, nil)

	agent := pkiagent.NewAgent(nodeID, "", t.TempDir(), "")
	agent.Keys = keys

	return agent
}

func TestJoinReceivesTheClusterKeyFile(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	leader := startEncryptedLeader(t, ctx)

	token, err := leader.issuer.MintJoinToken(ctx, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	keyPath := filepath.Join(t.TempDir(), "encryption.key")

	if err := newJoiner(t, ctx, "2", keyPath).JoinFlow(ctx, leader.addr, token); err != nil {
		t.Fatalf("join: %v", err)
	}

	received, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("the joiner has no key file: %v", err)
	}

	want, err := os.ReadFile(leader.keyPath)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(received, want) {
		t.Fatal("the joiner's key file is not the cluster's")
	}

	stored, err := leader.db.EncryptionKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}

	k, err := encryption.LoadFileKey(keyPath)
	if err != nil {
		t.Fatal(err)
	}

	defer k.Zeroize()

	keyring, err := encryption.Unlock(k, stored.Wraps, stored.Keyring, stored.KeyringID)
	if err != nil {
		t.Fatalf("the received key does not unlock the cluster's keys: %v", err)
	}

	keyring.Zeroize()
}

func TestJoinRefusesAnotherKeyBeforeRedeemingTheToken(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	leader := startEncryptedLeader(t, ctx)

	token, err := leader.issuer.MintJoinToken(ctx, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	otherPath := filepath.Join(t.TempDir(), "encryption.key")
	if _, err := encryption.GenerateFileKey(otherPath); err != nil {
		t.Fatal(err)
	}

	err = newJoiner(t, ctx, "2", otherPath).JoinFlow(ctx, leader.addr, token)
	if !errors.Is(err, pkiagent.ErrJoinRefused) {
		t.Fatalf("join with another key = %v, want ErrJoinRefused", err)
	}

	if err := os.Remove(otherPath); err != nil {
		t.Fatal(err)
	}

	if err := newJoiner(t, ctx, "2", otherPath).JoinFlow(ctx, leader.addr, token); err != nil {
		t.Fatalf("join after removing the other key: %v", err)
	}
}
