// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/encryption/softhsmtest"
)

func TestARejectedPINStopsTheProbe(t *testing.T) {
	key := fileKey(t, "cluster")
	m := newManager(t, newStore(initialized(t, key)), config.Encryption{Key: key})

	if err := m.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := m.probeKey(); err != nil {
		t.Fatalf("probe = %v", err)
	}

	m.available.Store(true)

	logins := 0
	probeLoad = func(config.EncryptionKey) (encryption.ClusterKey, error) {
		logins++

		return nil, fmt.Errorf("%w: %w: log in to the token", encryption.ErrPKCS11, encryption.ErrPINRejected)
	}

	t.Cleanup(func() { probeLoad = load })

	for range 3 {
		if err := m.probeKey(); !errors.Is(err, encryption.ErrPINRejected) {
			t.Fatalf("probe = %v, want ErrPINRejected", err)
		}
	}

	if logins != 1 {
		t.Fatalf("the probe logged in %d times after the token rejected the PIN, want 1", logins)
	}

	if m.available.Load() {
		t.Fatal("the key is available after the token rejected the PIN")
	}

	if err := m.Unlock(t.Context()); !errors.Is(err, encryption.ErrPINRejected) {
		t.Fatalf("unlock = %v, want ErrPINRejected", err)
	}

	if logins != 1 {
		t.Fatalf("unlock logged in after the token rejected the PIN: %d logins", logins)
	}

	if !m.Keys().Unlocked() || m.UnlockedWith() == "" {
		t.Fatal("a rejected PIN dropped the keys already loaded")
	}
}

func TestAnUnlockSendsARejectedPINOnce(t *testing.T) {
	tok := softhsmtest.Open(t)
	wrongPIN := tok.WrongPINFile(t)

	key := hsmKey(t, "pin-key")
	previous := hsmKey(t, "pin-previous")
	store := newStore(initialized(t, key))

	key.PKCS11.PINFile = wrongPIN
	previous.PKCS11.PINFile = wrongPIN

	m := newManager(t, store, config.Encryption{Key: key, PreviousKey: &previous})

	err := m.Unlock(t.Context())
	if !errors.Is(err, encryption.ErrPINRejected) {
		t.Fatalf("unlock = %v, want ErrPINRejected", err)
	}

	if !strings.Contains(err.Error(), "already rejected") {
		t.Fatalf("unlock = %v: the previous key logged in with the PIN the token had just rejected", err)
	}
}
