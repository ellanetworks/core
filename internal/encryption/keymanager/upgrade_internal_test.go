// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	ellaraft "github.com/ellanetworks/core/internal/raft"
)

const upgradeBGPPassword = "bgp-secret-before-the-upgrade"

func plaintextInstall(t *testing.T, imsis ...string) string {
	t.Helper()

	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ella.db")

	before, err := db.NewDatabaseWithoutRaft(ctx, path)
	if err != nil {
		t.Fatal(err)
	}

	profile, err := before.GetProfile(ctx, db.InitialProfileName)
	if err != nil {
		t.Fatal(err)
	}

	for _, imsi := range imsis {
		if err := before.CreateSubscriber(ctx, &db.Subscriber{Imsi: imsi, SequenceNumber: "000000000020", PermanentKey: testKi, Opc: testOPc, ProfileID: profile.ID}); err != nil {
			t.Fatal(err)
		}
	}

	if err := before.CreateBGPPeer(ctx, &db.BGPPeer{Address: "192.0.2.1", RemoteAS: 65001, HoldTime: 90, Password: upgradeBGPPassword}); err != nil {
		t.Fatal(err)
	}

	if err := before.Close(); err != nil {
		t.Fatal(err)
	}

	return path
}

func openUpgraded(t *testing.T, path string, cfg config.Encryption) *leaderNode {
	t.Helper()

	m := New(cfg, t.TempDir())

	database, err := db.NewDatabaseWithoutRaft(t.Context(), path, db.WithClusterKeys(m))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = database.Close() })

	m.Attach(database, nil)

	return &leaderNode{m: m, db: database, cfg: cfg}
}

func (l *leaderNode) state(t *testing.T) db.KeyringState {
	t.Helper()

	state, err := l.db.EncryptionState(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	return state
}

func (l *leaderNode) checkUpgraded(t *testing.T, imsis ...string) {
	t.Helper()

	if state := l.state(t); state != db.KeyringEnabled {
		t.Fatalf("encryption state = %v, want enabled", state)
	}

	if n, err := l.db.PlaintextValues(t.Context()); err != nil || n != 0 {
		t.Fatalf("plaintext values = %d, %v", n, err)
	}

	for _, imsi := range imsis {
		l.checkSubscriber(t, imsi)
	}

	peers, err := l.db.ListAllBGPPeers(t.Context())
	if err != nil || len(peers) != 1 || peers[0].Password != upgradeBGPPassword {
		t.Fatalf("BGP peers = %+v, %v", peers, err)
	}
}

func TestAnUpgradedClusterEncryptsItsSecrets(t *testing.T) {
	ctx := t.Context()
	key := absentFileKey(t)
	l := openUpgraded(t, plaintextInstall(t, "001010000000001", "001010000000002"), config.Encryption{Key: key})

	if state := l.state(t); state != db.KeyringAbsent {
		t.Fatalf("encryption state before the upgrade = %v", state)
	}

	if err := l.m.upgradeStep(ctx); err != nil {
		t.Fatal(err)
	}

	if state := l.state(t); state != db.KeyringMigrating {
		t.Fatalf("encryption state after the upgrade starts = %v, want migrating", state)
	}

	if _, err := os.Stat(key.FilePath); err != nil {
		t.Fatalf("the leader did not generate the key file: %v", err)
	}

	if s := l.m.Status(); s.Locked || !l.m.Keys().Unlocked() || s.Fingerprint != fingerprint(t, key) {
		t.Fatalf("status after the upgrade starts = %+v", s)
	}

	l.checkSubscriber(t, "001010000000001")

	l.m.reencryptLocal(ctx)

	if err := l.m.migrate(ctx); err != nil {
		t.Fatal(err)
	}

	l.checkUpgraded(t, "001010000000001", "001010000000002")

	if remaining, failures := l.m.remaining.Load(), l.m.migration.failures.Load(); remaining != 0 || failures != 0 {
		t.Fatalf("remaining %d, failures %d, want 0 and 0", remaining, failures)
	}

	if err := l.m.upgradeStep(ctx); err != nil {
		t.Fatal(err)
	}

	if st := l.keys(t); len(st.Wraps) != 1 || st.ActiveTerm != 1 {
		t.Fatalf("encryption keys after the upgrade = %+v", st)
	}
}

func TestALeaderChangeResumesTheUpgrade(t *testing.T) {
	ctx := t.Context()
	imsis := []string{"001010000000001", "001010000000002", "001010000000003", "001010000000004", "001010000000005"}
	path := plaintextInstall(t, imsis...)
	cfg := config.Encryption{Key: absentFileKey(t)}

	first := openUpgraded(t, path, cfg)

	if err := first.m.upgradeStep(ctx); err != nil {
		t.Fatal(err)
	}

	if selected, encrypted, err := first.db.EncryptPlaintext(ctx, 3); err != nil || selected != 3 || encrypted != 3 {
		t.Fatalf("the first leader's batch = %d, %d, %v", selected, encrypted, err)
	}

	left, err := first.db.PlaintextValues(ctx)
	if err != nil || left == 0 {
		t.Fatalf("plaintext values after one batch = %d, %v", left, err)
	}

	if err := first.db.Close(); err != nil {
		t.Fatal(err)
	}

	second := openUpgraded(t, path, cfg)

	if err := second.m.Unlock(ctx); err != nil {
		t.Fatal(err)
	}

	second.m.reencryptLocal(ctx)

	if err := second.m.migrate(ctx); err != nil {
		t.Fatal(err)
	}

	second.checkUpgraded(t, imsis...)
}

type upgradeMember struct {
	*db.Database
	id     string
	leader *Manager
}

func (s upgradeMember) RaftID() string { return s.id }

func (upgradeMember) IsLeader() bool { return false }

func (s upgradeMember) DoLeaderRequest(ctx context.Context, method, path string, _ []byte, _ string) (*ellaraft.LeaderResponse, error) {
	return routeToLeader(s.leader)(ctx, method, path)
}

func TestAMemberFetchesTheKeyDuringTheUpgrade(t *testing.T) {
	ctx := t.Context()
	key := absentFileKey(t)
	l := openUpgraded(t, plaintextInstall(t, "001010000000001"), config.Encryption{Key: key})

	if err := l.db.UpsertClusterMember(ctx, &db.ClusterMember{NodeID: "2", APIAddress: "https://10.0.0.2:5002"}); err != nil {
		t.Fatal(err)
	}

	if err := l.m.upgradeStep(ctx); err != nil {
		t.Fatal(err)
	}

	l.m.reencryptLocal(ctx)

	if err := l.m.migrate(ctx); err != nil {
		t.Fatal(err)
	}

	if state := l.state(t); state != db.KeyringMigrating || !l.m.migration.awaiting.Load() {
		t.Fatalf("encryption state before member 2 encrypts its secrets = %v, awaiting %v", state, l.m.migration.awaiting.Load())
	}

	t.Run("a member with its own key locks", func(t *testing.T) {
		own := fileKey(t, "own")
		member := New(config.Encryption{Key: own}, t.TempDir())
		member.Attach(upgradeMember{Database: l.db, id: "2", leader: l.m}, nil)

		err := member.Unlock(ctx)
		if !errors.Is(err, encryption.ErrNoMatchingWrap) || !strings.Contains(err.Error(), "delete the file") {
			t.Fatalf("unlock with another key = %v, want %v with the remedy", err, encryption.ErrNoMatchingWrap)
		}

		if s := member.Status(); !s.Locked {
			t.Fatalf("status = %+v, want locked", s)
		}
	})

	memberKey := absentFileKey(t)
	member := New(config.Encryption{Key: memberKey}, t.TempDir())
	member.Attach(upgradeMember{Database: l.db, id: "2", leader: l.m}, nil)

	if err := member.Unlock(ctx); err != nil {
		t.Fatalf("the member did not unlock with the leader's key: %v", err)
	}

	if !bytes.Equal(readFile(t, memberKey.FilePath), readFile(t, key.FilePath)) {
		t.Fatal("the member did not install the leader's key file")
	}

	member.reencryptLocal(ctx)

	if err := l.m.upgradeStep(ctx); err != nil {
		t.Fatal(err)
	}

	if l.m.migration.awaiting.Load() {
		t.Fatal("the leader still waits for the members")
	}

	select {
	case <-l.m.tidying:
	default:
		t.Fatal("the leader did not resume the migration once every member encrypted its secrets")
	}

	if err := l.m.migrate(ctx); err != nil {
		t.Fatal(err)
	}

	l.checkUpgraded(t, "001010000000001")
}

func TestAFailedVerificationKeepsTheMigration(t *testing.T) {
	ctx := t.Context()
	l := openUpgraded(t, plaintextInstall(t, "001010000000001", "001010000000002"), config.Encryption{Key: absentFileKey(t)})

	if err := l.m.upgradeStep(ctx); err != nil {
		t.Fatal(err)
	}

	garbage := append([]byte{0xE1, 0x01, 0, 0, 0, 1}, bytes.Repeat([]byte{0x5a}, encryption.Overhead)...)
	if _, err := l.db.PlainDB().ExecContext(ctx, "UPDATE subscribers SET opc = ? WHERE imsi = '001010000000002'", garbage); err != nil {
		t.Fatal(err)
	}

	l.m.reencryptLocal(ctx)

	if err := l.m.migrate(ctx); err != nil {
		t.Fatal(err)
	}

	if state := l.state(t); state != db.KeyringMigrating {
		t.Fatalf("encryption state after a failed verification = %v, want migrating", state)
	}

	if failures := l.m.migration.failures.Load(); failures != 1 {
		t.Fatalf("verification failures = %d, want 1", failures)
	}

	if err := l.db.DeleteSubscriber(ctx, "001010000000002"); err != nil {
		t.Fatal(err)
	}

	if err := l.m.migrate(ctx); err != nil {
		t.Fatal(err)
	}

	if failures := l.m.migration.failures.Load(); failures != 0 {
		t.Fatalf("verification failures after the fix = %d, want 0", failures)
	}

	l.checkUpgraded(t, "001010000000001")
}

func TestEveryNodePurgesOnceTheUpgradeCompletes(t *testing.T) {
	ctx := t.Context()
	l := openUpgraded(t, plaintextInstall(t, "001010000000001"), config.Encryption{Key: absentFileKey(t)})

	wakeup, stop := l.db.Changefeed().Wakeup(db.TopicEncryption, db.TopicEncryptionKeys)
	defer stop()

	done, cancel := context.WithCancel(ctx)
	defer cancel()

	go l.m.Purge(done, wakeup)

	if err := l.m.upgradeStep(ctx); err != nil {
		t.Fatal(err)
	}

	if purged, err := l.db.PlaintextPurged(ctx); err != nil || purged {
		t.Fatalf("purged during the migration = %v, %v", purged, err)
	}

	l.m.reencryptLocal(ctx)

	if err := l.m.migrate(ctx); err != nil {
		t.Fatal(err)
	}

	eventually(t, "the node purges its plaintext copies", func() error {
		purged, err := l.db.PlaintextPurged(ctx)
		if err == nil && !purged {
			err = errors.New("not yet")
		}

		return err
	})
}
