// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package encryption

import (
	"errors"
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
