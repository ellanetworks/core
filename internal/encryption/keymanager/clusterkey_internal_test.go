// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/encryption/softhsmtest"
)

type followerStore struct {
	*db.Database
	id string
}

func (s followerStore) RaftID() string { return s.id }

func (followerStore) IsLeader() bool { return false }

func rsaKey(t *testing.T, label string) config.EncryptionKey {
	t.Helper()

	tok := softhsmtest.Open(t)
	tok.RSA(t, label, 3072)

	return config.EncryptionKey{Type: config.KeyTypePKCS11, PKCS11: &encryption.PKCS11Config{
		Library: tok.Library, TokenLabel: tok.Label, PINFile: tok.PINFile, KeyLabel: label,
		Mechanism: encryption.MechanismRSAOAEP,
	}}
}

func restart(m *Manager, cfg config.Encryption) {
	m.cfg = cfg
	m.lockKeys()
	m.installed = [sha256.Size]byte{}
	m.set(Status{}, nil)
	m.setConfigured(false)
}

func changing(from, to config.EncryptionKey) config.Encryption {
	return config.Encryption{Key: to, PreviousKey: &from}
}

func newKeyChangeCluster(t *testing.T, from config.EncryptionKey, ids ...string) (*leaderNode, map[string]*Manager) {
	t.Helper()

	l := newLeader(t, from)
	ctx := t.Context()

	for _, id := range append([]string{"1"}, ids...) {
		if err := l.db.UpsertClusterMember(ctx, &db.ClusterMember{NodeID: id, APIAddress: "https://10.0.0." + id + ":5002"}); err != nil {
			t.Fatal(err)
		}
	}

	l.m.Attach(memberStore{Database: l.db, id: "1"}, nil)

	if err := l.m.record(ctx); err != nil {
		t.Fatal(err)
	}

	followers := map[string]*Manager{}

	for _, id := range ids {
		f := newManager(t, followerStore{Database: l.db, id: id}, config.Encryption{Key: from})
		unlockAndRecord(t, f)

		followers[id] = f
	}

	return l, followers
}

func unlockAndRecord(t *testing.T, m *Manager) {
	t.Helper()

	if err := m.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := m.record(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func step(t *testing.T, m *Manager, lead bool) {
	t.Helper()

	if _, err := m.changeKey(t.Context(), lead); err != nil {
		t.Fatal(err)
	}

	unlockAndRecord(t, m)
}

func wrapFingerprints(t *testing.T, l *leaderNode) []string {
	t.Helper()

	return fingerprints(l.keys(t))
}

func TestKeyChange(t *testing.T) {
	changes := []struct {
		name     string
		from, to func(*testing.T, string) config.EncryptionKey
	}{
		{"file to file", fileKey, fileKey},
		{"file to pkcs11", fileKey, hsmKey},
		{"pkcs11 aes-gcm to rsa-oaep", hsmKey, rsaKey},
	}

	for i, c := range changes {
		t.Run(c.name, func(t *testing.T) {
			from, to := c.from(t, fmt.Sprintf("change-from-%d", i)), c.to(t, fmt.Sprintf("change-to-%d", i))
			oldFP, newFP := fingerprint(t, from), fingerprint(t, to)
			l, followers := newKeyChangeCluster(t, from, "2")
			f := followers["2"]
			ctx := t.Context()

			l.createSubscriber(t, "001010000000001")

			restart(l.m, changing(from, to))
			unlockAndRecord(t, l.m)

			if s := l.m.Status(); s.Fingerprint != oldFP || l.m.isConfigured() {
				t.Fatalf("the restarted leader runs on %s (configured %v), want the previous key %s", s.Fingerprint, l.m.isConfigured(), oldFP)
			}

			step(t, l.m, true)

			if got := wrapFingerprints(t, l); !slices.Contains(got, oldFP) || !slices.Contains(got, newFP) || len(got) != 2 {
				t.Fatalf("wraps after the leader restarts = %v, want %s and %s", got, oldFP, newFP)
			}

			if s := l.m.Status(); s.Fingerprint != newFP || !l.m.isConfigured() || s.ActiveTerm != 1 {
				t.Fatalf("the leader after adding its key = %+v, want %s", s, newFP)
			}

			step(t, l.m, true)

			if got := wrapFingerprints(t, l); len(got) != 2 {
				t.Fatalf("the previous key retired while member 2 uses it: %v", got)
			}

			restart(f, changing(from, to))
			unlockAndRecord(t, f)

			if s := f.Status(); s.Fingerprint != newFP || s.Locked {
				t.Fatalf("member 2 after its restart = %+v, want %s", s, newFP)
			}

			keys, err := l.db.ClusterMemberEncryptionKeys(ctx)
			if err != nil || keys["1"] != newFP || keys["2"] != newFP {
				t.Fatalf("member keys = %v, %v; want %s for both", keys, err, newFP)
			}

			step(t, l.m, true)

			st := l.keys(t)
			if got := fingerprints(st); !slices.Equal(got, []string{newFP}) || st.ActiveTerm != 2 {
				t.Fatalf("keys after the retirement = %v, term %d; want only %s, term 2", got, st.ActiveTerm, newFP)
			}

			if len(st.Upgrades) != 0 {
				t.Fatalf("the retirement left an upgrade entry: %v", st.Upgrades)
			}

			if s := l.m.Status(); s.Locked || s.ActiveTerm != 2 || s.Fingerprint != newFP {
				t.Fatalf("the leader after the retirement = %+v", s)
			}

			if hw := readHighWater(t, l.m); hw.ActiveTerm != 2 {
				t.Fatalf("the leader's high water is term %d, want 2", hw.ActiveTerm)
			}

			unlockAndRecord(t, f)

			if s := f.Status(); s.Locked || s.ActiveTerm != 2 || s.Fingerprint != newFP {
				t.Fatalf("member 2 after the retirement = %+v", s)
			}

			l.checkSubscriber(t, "001010000000001")
			f.reencryptLocal(ctx)

			if err := l.m.tidyKeys(ctx); err != nil {
				t.Fatal(err)
			}

			if st := l.keys(t); !slices.Equal(st.Terms, []uint32{2}) {
				t.Fatalf("terms after the re-encryption = %v, want [2]", st.Terms)
			}

			l.checkSubscriber(t, "001010000000001")

			restart(l.m, config.Encryption{Key: to})
			unlockAndRecord(t, l.m)

			if s := l.m.Status(); s.Locked || s.Fingerprint != newFP || s.ActiveTerm != 2 {
				t.Fatalf("the leader without its previous key = %+v", s)
			}

			stale := newManager(t, followerStore{Database: l.db, id: "2"}, config.Encryption{Key: from})
			if err := stale.Unlock(ctx); !errors.Is(err, encryption.ErrNoMatchingWrap) {
				t.Fatalf("a node with only the retired key = %v, want %v", err, encryption.ErrNoMatchingWrap)
			}

			assertLocked(t, stale)
		})
	}
}

func TestAMemberThatStaysDownBlocksTheRetirement(t *testing.T) {
	from, to := fileKey(t, "down-from"), fileKey(t, "down-to")
	newFP := fingerprint(t, to)
	l, _ := newKeyChangeCluster(t, from, "2")
	ctx := t.Context()

	restart(l.m, changing(from, to))
	unlockAndRecord(t, l.m)
	step(t, l.m, true)
	step(t, l.m, true)

	if got := wrapFingerprints(t, l); len(got) != 2 {
		t.Fatalf("the previous key retired while member 2 is down: %v", got)
	}

	if err := l.db.DeleteClusterMember(ctx, "2"); err != nil {
		t.Fatal(err)
	}

	step(t, l.m, true)

	if got := wrapFingerprints(t, l); !slices.Equal(got, []string{newFP}) {
		t.Fatalf("wraps after removing member 2 = %v, want only %s", got, newFP)
	}
}

func TestAThirdKeyWaitsForTheKeyChange(t *testing.T) {
	from, to, third := fileKey(t, "third-from"), fileKey(t, "third-to"), fileKey(t, "third")
	l, followers := newKeyChangeCluster(t, from, "2", "3")
	ctx := t.Context()

	restart(l.m, changing(from, to))
	unlockAndRecord(t, l.m)
	step(t, l.m, true)

	before := wrapFingerprints(t, l)

	f := followers["3"]
	restart(f, changing(to, third))
	unlockAndRecord(t, f)

	if s := f.Status(); s.Locked || s.Fingerprint != fingerprint(t, to) {
		t.Fatalf("member 3 with the new key as its previous = %+v", s)
	}

	step(t, f, false)

	if got := wrapFingerprints(t, l); !slices.Equal(got, before) {
		t.Fatalf("a third key changed the wraps from %v to %v", before, got)
	}

	ck, err := load(third)
	if err != nil {
		t.Fatal(err)
	}

	defer ck.Zeroize()

	from3, err := load(to)
	if err != nil {
		t.Fatal(err)
	}

	defer from3.Zeroize()

	st := l.keys(t)

	w, err := encryption.Rewrap(ck, st.Wraps, st.Keyring, st.KeyringID, from3)
	if err != nil {
		t.Fatal(err)
	}

	if err := l.db.AddRootWrap(ctx, st, w); !errors.Is(err, db.ErrKeyChange) {
		t.Fatalf("adding a third key = %v, want %v", err, db.ErrKeyChange)
	}

	if _, err := l.m.RotateKeys(ctx); !errors.Is(err, db.ErrKeyChange) {
		t.Fatalf("a rotation during the key change = %v, want %v", err, db.ErrKeyChange)
	}

	neither := newManager(t, followerStore{Database: l.db, id: "2"}, changing(third, fileKey(t, "fourth")))
	if err := neither.Unlock(ctx); !errors.Is(err, encryption.ErrNoMatchingWrap) {
		t.Fatalf("a node with neither key = %v, want %v", err, encryption.ErrNoMatchingWrap)
	}

	assertLocked(t, neither)
}

func TestAKeyChangeResumesAfterARestart(t *testing.T) {
	from, to := fileKey(t, "resume-from"), fileKey(t, "resume-to")
	newFP := fingerprint(t, to)
	l, followers := newKeyChangeCluster(t, from, "2")
	f := followers["2"]

	restart(l.m, changing(from, to))
	unlockAndRecord(t, l.m)
	step(t, l.m, true)

	restart(l.m, changing(from, to))
	unlockAndRecord(t, l.m)

	if s := l.m.Status(); s.Fingerprint != newFP || !l.m.isConfigured() {
		t.Fatalf("the leader restarted mid-change = %+v, want %s", s, newFP)
	}

	restart(f, changing(from, to))
	unlockAndRecord(t, f)

	other := newManager(t, followerStore{Database: l.db, id: "2"}, changing(from, to))
	unlockAndRecord(t, other)

	if pending, err := other.changeKey(t.Context(), true); err != nil || !pending {
		t.Fatalf("a follower's key change step = %v, %v; want pending", pending, err)
	}

	if got := wrapFingerprints(t, l); len(got) != 2 {
		t.Fatalf("a follower retired the previous key: %v", got)
	}

	step(t, l.m, true)

	if got := wrapFingerprints(t, l); !slices.Equal(got, []string{newFP}) {
		t.Fatalf("wraps after the change resumes = %v, want only %s", got, newFP)
	}
}

func TestALockedLeaderDoesNotRetireTheKey(t *testing.T) {
	from, to := fileKey(t, "locked-from"), fileKey(t, "locked-to")
	l, _ := newKeyChangeCluster(t, from)

	restart(l.m, changing(from, to))
	unlockAndRecord(t, l.m)

	if _, err := l.m.changeKey(t.Context(), false); err != nil {
		t.Fatal(err)
	}

	unlockAndRecord(t, l.m)
	l.m.keys.Lock()

	done, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()

	l.m.Tidy()
	l.m.Maintain(done)

	if got := wrapFingerprints(t, l); len(got) != 2 {
		t.Fatalf("a locked leader retired the previous key: %v", got)
	}
}

func TestRunAndMaintainChangeTheKey(t *testing.T) {
	from, to := fileKey(t, "run-from"), fileKey(t, "run-to")
	newFP := fingerprint(t, to)
	l, _ := newKeyChangeCluster(t, from)

	l.createSubscriber(t, "001010000000001")

	wakeup, stop := l.db.Changefeed().Wakeup(db.TopicEncryption, db.TopicClusterMembers)
	defer stop()

	restart(l.m, changing(from, to))
	l.m.Attach(memberStore{Database: l.db, id: "1"}, wakeup)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	go l.m.Run(ctx)
	go l.m.Maintain(ctx)

	eventually(t, "the previous key retired", func() error {
		st := l.keys(t)
		if got := fingerprints(st); !slices.Equal(got, []string{newFP}) || !slices.Equal(st.Terms, []uint32{2}) {
			return fmt.Errorf("wraps %v, terms %v", got, st.Terms)
		}

		if s := l.m.Status(); s.ActiveTerm != 2 || s.Fingerprint != newFP {
			return fmt.Errorf("status %+v", s)
		}

		return nil
	})

	l.checkSubscriber(t, "001010000000001")
}

func TestALeaderOnThePreviousKeyDoesNotUndoAFollowersKey(t *testing.T) {
	from, to := fileKey(t, "follower-first-from"), fileKey(t, "follower-first-to")
	oldFP, newFP := fingerprint(t, from), fingerprint(t, to)
	l, followers := newKeyChangeCluster(t, from, "2")
	f := followers["2"]
	ctx := t.Context()

	restart(f, changing(from, to))

	if err := f.Unlock(ctx); err != nil {
		t.Fatal(err)
	}

	if _, err := f.changeKey(ctx, false); err != nil {
		t.Fatal(err)
	}

	step(t, l.m, true)

	if got := wrapFingerprints(t, l); !slices.Equal(got, sortedFingerprints(oldFP, newFP)) {
		t.Fatalf("wraps after the leader ran on the previous key = %v, want %s and %s", got, oldFP, newFP)
	}

	if err := f.record(ctx); err != nil {
		t.Fatal(err)
	}

	step(t, l.m, true)

	if got := wrapFingerprints(t, l); !slices.Equal(got, sortedFingerprints(oldFP, newFP)) {
		t.Fatalf("wraps after member 2 recorded its key = %v, want %s and %s", got, oldFP, newFP)
	}

	if s := f.Status(); s.Fingerprint != newFP || !f.isConfigured() {
		t.Fatalf("member 2 after adding its key = %+v, want %s", s, newFP)
	}

	restart(l.m, changing(from, to))
	unlockAndRecord(t, l.m)
	step(t, l.m, true)

	if got := wrapFingerprints(t, l); !slices.Equal(got, []string{newFP}) {
		t.Fatalf("wraps after every member switched = %v, want only %s", got, newFP)
	}
}

func sortedFingerprints(fps ...string) []string {
	out := slices.Clone(fps)
	slices.Sort(out)

	return out
}

func TestTheRetireWaitsForAMemberThatJoinedOnThePreviousKey(t *testing.T) {
	from, to := fileKey(t, "retire-race-from"), fileKey(t, "retire-race-to")
	l, _ := newKeyChangeCluster(t, from)
	ctx := t.Context()

	restart(l.m, changing(from, to))
	unlockAndRecord(t, l.m)
	step(t, l.m, true)

	c, err := l.m.planKeyChange(ctx, true)
	if err != nil || c == nil || c.retire == nil {
		t.Fatalf("plan = %+v, %v, want a retire", c, err)
	}

	if err := l.db.UpsertClusterMember(ctx, &db.ClusterMember{NodeID: "3", APIAddress: "https://10.0.0.3:5002"}); err != nil {
		t.Fatal(err)
	}

	joiner := newManager(t, followerStore{Database: l.db, id: "3"}, config.Encryption{Key: from})
	unlockAndRecord(t, joiner)

	if err := l.db.ChangeKeys(ctx, *c.retire); !errors.Is(err, db.ErrKeysChanged) {
		t.Fatalf("retire while member 3 uses the previous key = %v, want %v", err, db.ErrKeysChanged)
	}

	if err := joiner.Unlock(ctx); err != nil || joiner.Status().Locked {
		t.Fatalf("member 3 after the refused retire: %v, %+v", err, joiner.Status())
	}
}
