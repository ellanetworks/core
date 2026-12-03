// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package encryption

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ellanetworks/core/internal/encryption/softhsmtest"
	"github.com/miekg/pkcs11"
)

func TestCheckPINFlags(t *testing.T) {
	tests := []struct {
		name   string
		flags  uint
		refuse bool
	}{
		{"initialized", pkcs11.CKF_TOKEN_INITIALIZED | pkcs11.CKF_USER_PIN_INITIALIZED | pkcs11.CKF_LOGIN_REQUIRED, false},
		{"count low", pkcs11.CKF_USER_PIN_INITIALIZED | pkcs11.CKF_USER_PIN_COUNT_LOW, false},
		{"so pin locked", pkcs11.CKF_USER_PIN_INITIALIZED | pkcs11.CKF_SO_PIN_LOCKED, false},
		{"final try", pkcs11.CKF_USER_PIN_INITIALIZED | pkcs11.CKF_USER_PIN_FINAL_TRY, true},
		{"locked", pkcs11.CKF_USER_PIN_INITIALIZED | pkcs11.CKF_USER_PIN_LOCKED, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkPINFlags(tt.flags)

			switch {
			case tt.refuse && !errors.Is(err, ErrPINRejected):
				t.Fatalf("flags %#x: %v, want ErrPINRejected", tt.flags, err)
			case !tt.refuse && err != nil:
				t.Fatalf("flags %#x: %v, want a login", tt.flags, err)
			}
		})
	}
}

func TestPINErrorsAreRejections(t *testing.T) {
	for _, code := range []uint{pkcs11.CKR_PIN_INCORRECT, pkcs11.CKR_PIN_LOCKED, pkcs11.CKR_USER_PIN_NOT_INITIALIZED} {
		if !isRejectedPIN(pkcs11.Error(code)) {
			t.Fatalf("%v is not a rejected PIN", pkcs11.Error(code))
		}
	}

	if isRejectedPIN(pkcs11.Error(pkcs11.CKR_DEVICE_ERROR)) {
		t.Fatal("a device error is a rejected PIN")
	}
}

func TestLoginIDsTellTokensAndPINsApart(t *testing.T) {
	info := pkcs11.TokenInfo{Label: "token", SerialNumber: "1"}
	id := loginID("lib.so", 0, info, []byte("1234"))

	other := info
	other.SerialNumber = "2"

	for name, got := range map[string][32]byte{
		"pin":     loginID("lib.so", 0, info, []byte("4321")),
		"library": loginID("other.so", 0, info, []byte("1234")),
		"slot":    loginID("lib.so", 1, info, []byte("1234")),
		"token":   loginID("lib.so", 0, other, []byte("1234")),
	} {
		if got == id {
			t.Fatalf("another %s has the same login", name)
		}
	}

	if loginID("lib.so", 0, info, []byte("1234")) != id {
		t.Fatal("the same token and PIN have different logins")
	}
}

func TestARejectedPINIsNotSentAgain(t *testing.T) {
	tok := softhsmtest.Open(t)
	tok.AES(t, "pin-once", KeySize)

	cfg := PKCS11Config{
		Library: tok.Library, TokenLabel: tok.Label, PINFile: tok.WrongPINFile(t), KeyLabel: "pin-once",
		Mechanism: MechanismAESGCM,
	}

	if _, err := LoadPKCS11Key(cfg); !errors.Is(err, ErrPINRejected) || !strings.Contains(err.Error(), "log in") {
		t.Fatalf("first load = %v, want a rejected login", err)
	}

	if _, err := LoadPKCS11Key(cfg); !errors.Is(err, ErrPINRejected) || !strings.Contains(err.Error(), "already rejected") {
		t.Fatalf("second load = %v, want a refusal without a login", err)
	}

	cfg.PINFile = tok.PINFile

	k, err := LoadPKCS11Key(cfg)
	if err != nil {
		t.Fatalf("load with the correct PIN = %v", err)
	}

	k.Zeroize()
}

func TestAWrapTheTokenCannotUnwrapIsRefused(t *testing.T) {
	tok := softhsmtest.Open(t)
	tok.RSA(t, "unmatched-public", MinRSAKeyBits)

	k, err := LoadPKCS11Key(PKCS11Config{
		Library: tok.Library, TokenLabel: tok.Label, PINFile: tok.PINFile, KeyLabel: "unmatched-public",
		Mechanism: MechanismRSAOAEP,
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(k.Zeroize)

	other, err := rsa.GenerateKey(rand.Reader, MinRSAKeyBits)
	if err != nil {
		t.Fatal(err)
	}

	k.public = &other.PublicKey

	if _, err := k.Wrap(randomBytes(KeySize)); !errors.Is(err, ErrPKCS11) || !strings.Contains(err.Error(), "cannot unwrap") {
		t.Fatalf("wrap under a public key the token does not hold = %v, want a refusal", err)
	}

	if _, _, err := Initialize(k); err == nil {
		t.Fatal("initialized a keyring whose root key the token cannot unwrap")
	}
}

func TestAnUnavailableTokenIsNotAFailedAuthentication(t *testing.T) {
	for _, code := range []uint{pkcs11.CKR_DEVICE_REMOVED, pkcs11.CKR_SESSION_HANDLE_INVALID, pkcs11.CKR_TOKEN_NOT_PRESENT} {
		if err := unwrapFailure(pkcs11.Error(code)); !errors.Is(err, ErrPKCS11) || errors.Is(err, ErrAuthentication) {
			t.Fatalf("%v = %v, want a PKCS#11 error that is not a failed authentication", pkcs11.Error(code), err)
		}
	}

	for _, code := range []uint{
		pkcs11.CKR_ENCRYPTED_DATA_INVALID, pkcs11.CKR_ENCRYPTED_DATA_LEN_RANGE, pkcs11.CKR_DEVICE_ERROR, pkcs11.CKR_GENERAL_ERROR,
	} {
		if err := unwrapFailure(pkcs11.Error(code)); !errors.Is(err, ErrAuthentication) {
			t.Fatalf("%v = %v, want a failed authentication", pkcs11.Error(code), err)
		}
	}
}

func TestSplitAppendedNonce(t *testing.T) {
	plaintext := bytes.Repeat([]byte{1}, KeySize)
	tag := bytes.Repeat([]byte{2}, tagSize)
	nonce := bytes.Repeat([]byte{3}, maxWrapNonceSize)

	sealed, iv, err := splitAppendedNonce(slices.Concat(plaintext, tag, nonce), KeySize)
	if err != nil || !bytes.Equal(iv, nonce) || !bytes.Equal(sealed, slices.Concat(plaintext, tag)) {
		t.Fatalf("split = %x, %x, %v, want the last %d bytes as the nonce", sealed, iv, err, maxWrapNonceSize)
	}

	for name, appended := range map[string][]byte{
		"zero":      make([]byte, maxWrapNonceSize),
		"none":      nil,
		"too short": bytes.Repeat([]byte{3}, minWrapNonceSize-1),
		"too long":  bytes.Repeat([]byte{3}, maxWrapNonceSize+1),
	} {
		if _, _, err := splitAppendedNonce(slices.Concat(plaintext, tag, appended), KeySize); err == nil {
			t.Fatalf("%s appended nonce accepted", name)
		}
	}
}

func TestSplitGCMWrap(t *testing.T) {
	sealed := bytes.Repeat([]byte{9}, KeySize+tagSize)

	for name, c := range map[string]struct {
		wrap  []byte
		nonce []byte
	}{
		"version 1":           {slices.Concat([]byte{wrapVersion}, bytes.Repeat([]byte{1}, nonceSize), sealed), bytes.Repeat([]byte{1}, nonceSize)},
		"version 2, 16 bytes": {slices.Concat([]byte{wrapVersion2, 16}, bytes.Repeat([]byte{2}, 16), sealed), bytes.Repeat([]byte{2}, 16)},
		"version 2, 12 bytes": {slices.Concat([]byte{wrapVersion2, 12}, bytes.Repeat([]byte{3}, 12), sealed), bytes.Repeat([]byte{3}, 12)},
	} {
		nonce, got, err := splitGCMWrap(c.wrap)
		if err != nil || !bytes.Equal(nonce, c.nonce) || !bytes.Equal(got, sealed) {
			t.Fatalf("%s: split = %x, %x, %v", name, nonce, got, err)
		}
	}

	for name, wrap := range map[string][]byte{
		"empty":              nil,
		"unknown version":    slices.Concat([]byte{0x03, 16}, bytes.Repeat([]byte{2}, 16), sealed),
		"version 2, 11":      slices.Concat([]byte{wrapVersion2, 11}, bytes.Repeat([]byte{2}, 11), sealed),
		"version 2, 17":      slices.Concat([]byte{wrapVersion2, 17}, bytes.Repeat([]byte{2}, 17), sealed),
		"version 2, no tag":  slices.Concat([]byte{wrapVersion2, 16}, bytes.Repeat([]byte{2}, 16)),
		"version 1, no tag":  slices.Concat([]byte{wrapVersion}, bytes.Repeat([]byte{1}, nonceSize)),
		"version 2, no size": {wrapVersion2},
	} {
		if _, _, err := splitGCMWrap(wrap); !errors.Is(err, ErrMalformed) {
			t.Fatalf("%s: %v, want %v", name, err, ErrMalformed)
		}
	}
}

func loadAESKey(t *testing.T, label string) *PKCS11Key {
	t.Helper()

	tok := softhsmtest.Open(t)
	tok.AES(t, label, KeySize)

	k, err := LoadPKCS11Key(PKCS11Config{
		Library: tok.Library, TokenLabel: tok.Label, PINFile: tok.PINFile, KeyLabel: label, Mechanism: MechanismAESGCM,
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(k.Zeroize)

	return k
}

func TestATwelveByteNonceKeepsTheFirstWrapVersion(t *testing.T) {
	k := loadAESKey(t, "wrap-v1")

	wrapped, err := k.Wrap(randomBytes(KeySize))
	if err != nil {
		t.Fatal(err)
	}

	if wrapped[0] != wrapVersion || len(wrapped) != 1+nonceSize+KeySize+tagSize {
		t.Fatalf("wrap = version %#x, %d bytes, want version %#x, %d bytes", wrapped[0], len(wrapped), wrapVersion,
			1+nonceSize+KeySize+tagSize)
	}
}

func TestAWrapWithASixteenByteNonceUnwraps(t *testing.T) {
	k := loadAESKey(t, "wrap-v2")
	root := randomBytes(KeySize)

	sealed, iv, err := k.sealGCM(root, randomBytes(maxWrapNonceSize))
	if err != nil {
		t.Fatal(err)
	}

	got, err := k.Unwrap(slices.Concat([]byte{wrapVersion2, byte(len(iv))}, iv, sealed))
	if err != nil || !bytes.Equal(got, root) {
		t.Fatalf("unwrap a version 2 wrap = %x, %v, want %x", got, err, root)
	}
}

func TestAnAllZeroNonceTheTokenKeptIsRefused(t *testing.T) {
	k := loadAESKey(t, "wrap-zero")

	if _, _, err := k.sealGCM(randomBytes(KeySize), make([]byte, nonceSize)); err == nil || !strings.Contains(err.Error(), "all-zero") {
		t.Fatalf("seal under a zero nonce the token kept = %v, want a refusal", err)
	}
}
