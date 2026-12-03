// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package encryption

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"slices"
	"sync"

	"github.com/miekg/pkcs11"
)

const (
	TypePKCS11             = "pkcs11"
	MechanismRSAOAEP       = "rsa-oaep"
	MinRSAKeyBits          = 3072
	maxPINFileSize         = 1024
	rsaFingerprintLen      = 8
	wrapVersion2      byte = 0x02
	minWrapNonceSize       = 12
	maxWrapNonceSize       = 16
)

var (
	ErrPKCS11         = errors.New("pkcs11")
	ErrInvalidPINFile = errors.New("invalid PIN file")
	ErrPINRejected    = errors.New("the token rejected the PIN")

	rejectedPIN = []uint{
		pkcs11.CKR_PIN_INCORRECT, pkcs11.CKR_PIN_INVALID, pkcs11.CKR_PIN_LEN_RANGE, pkcs11.CKR_PIN_EXPIRED,
		pkcs11.CKR_PIN_LOCKED, pkcs11.CKR_USER_PIN_NOT_INITIALIZED,
	}

	unavailable = []uint{
		pkcs11.CKR_DEVICE_REMOVED, pkcs11.CKR_TOKEN_NOT_PRESENT, pkcs11.CKR_SESSION_HANDLE_INVALID, pkcs11.CKR_SESSION_CLOSED,
		pkcs11.CKR_USER_NOT_LOGGED_IN,
	}

	rejectedLoginsMu sync.Mutex
	rejectedLogins   = map[[sha256.Size]byte]struct{}{}
	loginSalt        = randomSalt()
)

type PKCS11Config struct {
	Library    string
	TokenLabel string
	Slot       *uint
	PINFile    string
	KeyLabel   string
	Mechanism  string
}

type PKCS11Key struct {
	mu          sync.Mutex
	ctx         *pkcs11.Ctx
	session     pkcs11.SessionHandle
	open        bool
	key         pkcs11.ObjectHandle
	public      *rsa.PublicKey
	mechanism   string
	fingerprint string
}

var (
	librariesMu sync.Mutex
	libraries   = map[string]*pkcs11.Ctx{}
)

func library(path string) (*pkcs11.Ctx, error) {
	librariesMu.Lock()
	defer librariesMu.Unlock()

	if ctx, ok := libraries[path]; ok {
		return ctx, nil
	}

	ctx := pkcs11.New(path)
	if ctx == nil {
		return nil, fmt.Errorf("%w: cannot load the library %s", ErrPKCS11, path)
	}

	if err := ctx.Initialize(); err != nil && !isCode(err, pkcs11.CKR_CRYPTOKI_ALREADY_INITIALIZED) {
		ctx.Destroy()

		return nil, fmt.Errorf("%w: initialize %s: %w", ErrPKCS11, path, err)
	}

	libraries[path] = ctx

	return ctx, nil
}

func isCode(err error, code uint) bool {
	var e pkcs11.Error

	return errors.As(err, &e) && uint(e) == code
}

func LoadPKCS11Key(cfg PKCS11Config) (*PKCS11Key, error) {
	if cfg.Mechanism != MechanismAESGCM && cfg.Mechanism != MechanismRSAOAEP {
		return nil, fmt.Errorf("%w: unsupported mechanism %q", ErrPKCS11, cfg.Mechanism)
	}

	pin, err := ReadPIN(cfg.PINFile)
	if err != nil {
		return nil, err
	}

	defer clear(pin)

	ctx, err := library(cfg.Library)
	if err != nil {
		return nil, err
	}

	slot, err := findSlot(ctx, cfg)
	if err != nil {
		return nil, err
	}

	info, err := ctx.GetTokenInfo(slot)
	if err != nil {
		return nil, fmt.Errorf("%w: read the token information: %w", ErrPKCS11, err)
	}

	login := loginID(cfg.Library, slot, info, pin)
	if loginRejected(login) {
		return nil, fmt.Errorf("%w: %w: the token already rejected this PIN, so Ella Core does not send it again "+
			"until it restarts", ErrPKCS11, ErrPINRejected)
	}

	if err := checkPINFlags(info.Flags); err != nil {
		return nil, err
	}

	session, err := ctx.OpenSession(slot, pkcs11.CKF_SERIAL_SESSION)
	if err != nil {
		return nil, fmt.Errorf("%w: open a session: %w", ErrPKCS11, err)
	}

	k := &PKCS11Key{ctx: ctx, session: session, open: true, mechanism: cfg.Mechanism}

	if err := k.find(cfg, string(pin)); err != nil {
		k.Zeroize()

		if errors.Is(err, ErrPINRejected) {
			rejectLogin(login)
		}

		return nil, err
	}

	return k, nil
}

func isRejectedPIN(err error) bool {
	return slices.ContainsFunc(rejectedPIN, func(code uint) bool { return isCode(err, code) })
}

func checkPINFlags(flags uint) error {
	switch {
	case flags&pkcs11.CKF_USER_PIN_LOCKED != 0:
		return fmt.Errorf("%w: %w: the token has locked the user PIN", ErrPKCS11, ErrPINRejected)
	case flags&pkcs11.CKF_USER_PIN_FINAL_TRY != 0:
		return fmt.Errorf("%w: %w: one more wrong PIN locks the token's user PIN, so Ella Core does not log in: "+
			"log in once with the correct PIN outside Ella Core to reset the counter", ErrPKCS11, ErrPINRejected)
	}

	return nil
}

func randomSalt() []byte {
	salt := make([]byte, sha256.Size)
	_, _ = rand.Read(salt)

	return salt
}

func loginID(library string, slot uint, info pkcs11.TokenInfo, pin []byte) [sha256.Size]byte {
	mac := hmac.New(sha256.New, loginSalt)

	for _, field := range [][]byte{
		[]byte(library), binary.BigEndian.AppendUint64(nil, uint64(slot)), []byte(info.Label),
		[]byte(info.ManufacturerID), []byte(info.Model), []byte(info.SerialNumber), pin,
	} {
		_, _ = mac.Write(binary.BigEndian.AppendUint64(nil, uint64(len(field))))
		_, _ = mac.Write(field)
	}

	var id [sha256.Size]byte

	copy(id[:], mac.Sum(nil))

	return id
}

func loginRejected(id [sha256.Size]byte) bool {
	rejectedLoginsMu.Lock()
	defer rejectedLoginsMu.Unlock()

	_, ok := rejectedLogins[id]

	return ok
}

func rejectLogin(id [sha256.Size]byte) {
	rejectedLoginsMu.Lock()
	defer rejectedLoginsMu.Unlock()

	rejectedLogins[id] = struct{}{}
}

func ReadPIN(path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec: G304 -- the PIN file path comes from the operator's configuration
	if err != nil {
		return nil, fmt.Errorf("open the PIN file: %w", err)
	}

	defer func() { _ = f.Close() }()

	if err := checkFile(f); err != nil {
		return nil, err
	}

	contents, err := io.ReadAll(io.LimitReader(f, maxPINFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("read the PIN file: %w", err)
	}

	defer clear(contents)

	pin := bytes.TrimRight(contents, "\r\n")

	switch {
	case len(contents) > maxPINFileSize:
		return nil, fmt.Errorf("%s: %w: larger than %d bytes", path, ErrInvalidPINFile, maxPINFileSize)
	case len(pin) == 0:
		return nil, fmt.Errorf("%s: %w: empty", path, ErrInvalidPINFile)
	case bytes.ContainsAny(pin, "\r\n"):
		return nil, fmt.Errorf("%s: %w: the PIN must be a single line", path, ErrInvalidPINFile)
	}

	return bytes.Clone(pin), nil
}

func findSlot(ctx *pkcs11.Ctx, cfg PKCS11Config) (uint, error) {
	if cfg.Slot != nil {
		return *cfg.Slot, nil
	}

	slots, err := ctx.GetSlotList(true)
	if err != nil {
		return 0, fmt.Errorf("%w: list the slots: %w", ErrPKCS11, err)
	}

	var found []uint

	for _, slot := range slots {
		info, err := ctx.GetTokenInfo(slot)
		if err != nil {
			continue
		}

		if info.Label == cfg.TokenLabel {
			found = append(found, slot)
		}
	}

	switch len(found) {
	case 0:
		return 0, fmt.Errorf("%w: no token labelled %q", ErrPKCS11, cfg.TokenLabel)
	case 1:
		return found[0], nil
	default:
		return 0, fmt.Errorf("%w: %d tokens labelled %q", ErrPKCS11, len(found), cfg.TokenLabel)
	}
}

func (k *PKCS11Key) find(cfg PKCS11Config, pin string) error {
	if err := k.ctx.Login(k.session, pkcs11.CKU_USER, pin); err != nil &&
		!isCode(err, pkcs11.CKR_USER_ALREADY_LOGGED_IN) {
		if isRejectedPIN(err) {
			return fmt.Errorf("%w: %w: log in to the token: %w", ErrPKCS11, ErrPINRejected, err)
		}

		return fmt.Errorf("%w: log in to the token: %w", ErrPKCS11, err)
	}

	if k.mechanism == MechanismAESGCM {
		return k.findAES(cfg.KeyLabel)
	}

	return k.findRSA(cfg.KeyLabel)
}

func (k *PKCS11Key) findAES(label string) error {
	key, err := k.object(label, pkcs11.CKO_SECRET_KEY, pkcs11.CKK_AES)
	if err != nil {
		return err
	}

	attrs, err := k.ctx.GetAttributeValue(k.session, key, []*pkcs11.Attribute{
		pkcs11.NewAttribute(pkcs11.CKA_VALUE_LEN, nil),
	})
	if err != nil {
		return fmt.Errorf("%w: read the length of the key %q: %w", ErrPKCS11, label, err)
	}

	if n := ulong(attrs[0].Value); n != KeySize {
		return fmt.Errorf("%w: the key %q is AES-%d, want AES-%d", ErrPKCS11, label, 8*n, 8*KeySize)
	}

	check, err := k.ctx.GetAttributeValue(k.session, key, []*pkcs11.Attribute{
		pkcs11.NewAttribute(pkcs11.CKA_CHECK_VALUE, nil),
	})
	if err != nil || len(check[0].Value) == 0 {
		return fmt.Errorf("%w: the AES key %q has no check value, so a replaced key cannot be told apart: use an RSA "+
			"key with rsa-oaep", ErrPKCS11, label)
	}

	k.key = key
	k.fingerprint = label + "/" + hex.EncodeToString(check[0].Value)

	return nil
}

func (k *PKCS11Key) findRSA(label string) error {
	key, err := k.object(label, pkcs11.CKO_PRIVATE_KEY, pkcs11.CKK_RSA)
	if err != nil {
		return err
	}

	pub, err := k.rsaPublic(key)
	if err != nil {
		public, findErr := k.object(label, pkcs11.CKO_PUBLIC_KEY, pkcs11.CKK_RSA)
		if findErr != nil {
			return fmt.Errorf("%w: read the public key of %q: %w", ErrPKCS11, label, err)
		}

		if pub, err = k.rsaPublic(public); err != nil {
			return fmt.Errorf("%w: read the public key of %q: %w", ErrPKCS11, label, err)
		}
	}

	if pub.N.BitLen() < MinRSAKeyBits {
		return fmt.Errorf("%w: the key %q is RSA-%d, want at least RSA-%d", ErrPKCS11, label, pub.N.BitLen(),
			MinRSAKeyBits)
	}

	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return err
	}

	sum := sha256.Sum256(der)

	k.key = key
	k.public = pub
	k.fingerprint = label + "/" + hex.EncodeToString(sum[:rsaFingerprintLen])

	return nil
}

func (k *PKCS11Key) rsaPublic(key pkcs11.ObjectHandle) (*rsa.PublicKey, error) {
	attrs, err := k.ctx.GetAttributeValue(k.session, key, []*pkcs11.Attribute{
		pkcs11.NewAttribute(pkcs11.CKA_MODULUS, nil),
		pkcs11.NewAttribute(pkcs11.CKA_PUBLIC_EXPONENT, nil),
	})
	if err != nil {
		return nil, err
	}

	e := new(big.Int).SetBytes(attrs[1].Value)
	if len(attrs[0].Value) == 0 || !e.IsInt64() || e.Int64() < 3 || e.Int64() > 1<<31-1 {
		return nil, errors.New("invalid RSA public key")
	}

	return &rsa.PublicKey{N: new(big.Int).SetBytes(attrs[0].Value), E: int(e.Int64())}, nil
}

func (k *PKCS11Key) object(label string, class, keyType uint) (pkcs11.ObjectHandle, error) {
	template := []*pkcs11.Attribute{
		pkcs11.NewAttribute(pkcs11.CKA_CLASS, class),
		pkcs11.NewAttribute(pkcs11.CKA_KEY_TYPE, keyType),
		pkcs11.NewAttribute(pkcs11.CKA_LABEL, label),
	}

	if err := k.ctx.FindObjectsInit(k.session, template); err != nil {
		return 0, fmt.Errorf("%w: find the key %q: %w", ErrPKCS11, label, err)
	}

	found, _, err := k.ctx.FindObjects(k.session, 2)
	if finalErr := k.ctx.FindObjectsFinal(k.session); err == nil {
		err = finalErr
	}

	switch {
	case err != nil:
		return 0, fmt.Errorf("%w: find the key %q: %w", ErrPKCS11, label, err)
	case len(found) == 0:
		return 0, fmt.Errorf("%w: no key labelled %q", ErrPKCS11, label)
	case len(found) > 1:
		return 0, fmt.Errorf("%w: more than one key labelled %q", ErrPKCS11, label)
	}

	return found[0], nil
}

func ulong(b []byte) uint64 {
	switch len(b) {
	case 8:
		return binary.NativeEndian.Uint64(b)
	case 4:
		return uint64(binary.NativeEndian.Uint32(b))
	default:
		return 0
	}
}

func (k *PKCS11Key) Type() string {
	return TypePKCS11
}

func (k *PKCS11Key) Mechanism() string {
	return k.mechanism
}

func (k *PKCS11Key) Fingerprint() string {
	return k.fingerprint
}

func (k *PKCS11Key) wrapAAD() []byte {
	return []byte(wrapAADPrefix + TypePKCS11 + "/" + k.mechanism + "/" + k.fingerprint)
}

func (k *PKCS11Key) Wrap(root []byte) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	if !k.open {
		return nil, ErrZeroized
	}

	wrapped, err := k.wrap(root)
	if err != nil {
		return nil, err
	}

	unwrapped, err := k.unwrap(wrapped)
	if err != nil {
		return nil, fmt.Errorf("%w: the token cannot unwrap the root key it wrapped: %w", ErrPKCS11, err)
	}

	defer clear(unwrapped)

	if subtle.ConstantTimeCompare(unwrapped, root) != 1 {
		return nil, fmt.Errorf("%w: the token unwrapped a different root key than it wrapped", ErrPKCS11)
	}

	return wrapped, nil
}

func (k *PKCS11Key) wrap(root []byte) ([]byte, error) {
	if k.mechanism == MechanismRSAOAEP {
		bound := k.bindAAD(root)
		defer clear(bound)

		wrapped, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, k.public, bound, nil)
		if err != nil {
			return nil, err
		}

		return append([]byte{wrapVersion}, wrapped...), nil
	}

	sealed, iv, err := k.sealGCM(root, randomBytes(nonceSize))
	if isCode(err, pkcs11.CKR_MECHANISM_PARAM_INVALID) {
		sealed, iv, err = k.sealGCM(root, make([]byte, nonceSize))
	}

	if isCode(err, pkcs11.CKR_MECHANISM_PARAM_INVALID) {
		sealed, iv, err = k.sealGCM(root, nil)
	}

	if err != nil {
		return nil, fmt.Errorf("%w: wrap the root key: %w", ErrPKCS11, err)
	}

	if len(iv) == nonceSize {
		out := make([]byte, 0, 1+nonceSize+len(sealed))

		return append(append(append(out, wrapVersion), iv...), sealed...), nil
	}

	out := make([]byte, 0, 2+len(iv)+len(sealed))

	return append(append(append(out, wrapVersion2, byte(len(iv))), iv...), sealed...), nil
}

func (k *PKCS11Key) sealGCM(root, nonce []byte) ([]byte, []byte, error) {
	params := pkcs11.NewGCMParams(nonce, k.wrapAAD(), 8*tagSize)
	defer params.Free()

	if err := k.ctx.EncryptInit(k.session, []*pkcs11.Mechanism{pkcs11.NewMechanism(pkcs11.CKM_AES_GCM, params)},
		k.key); err != nil {
		return nil, nil, err
	}

	sealed, err := k.ctx.Encrypt(k.session, root)
	if err != nil {
		return nil, nil, err
	}

	if nonce == nil {
		return splitAppendedNonce(sealed, len(root))
	}

	iv := params.IV()

	switch {
	case len(iv) != len(nonce):
		return nil, nil, fmt.Errorf("the token used a %d-byte GCM nonce, want %d", len(iv), len(nonce))
	case !bytes.Equal(iv, nonce):
	case isZero(iv):
		return nil, nil, errors.New("the token kept an all-zero GCM nonce")
	}

	return sealed, iv, nil
}

func splitAppendedNonce(sealed []byte, plaintext int) ([]byte, []byte, error) {
	n := len(sealed) - plaintext - tagSize
	if n < minWrapNonceSize || n > maxWrapNonceSize {
		return nil, nil, fmt.Errorf("the token appended %d bytes to the GCM ciphertext, want a nonce of %d to %d bytes",
			n, minWrapNonceSize, maxWrapNonceSize)
	}

	iv := bytes.Clone(sealed[len(sealed)-n:])
	if isZero(iv) {
		return nil, nil, errors.New("the token appended an all-zero GCM nonce")
	}

	return sealed[:len(sealed)-n], iv, nil
}

func isZero(b []byte) bool {
	return !slices.ContainsFunc(b, func(c byte) bool { return c != 0 })
}

func (k *PKCS11Key) Unwrap(wrapped []byte) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	if !k.open {
		return nil, ErrZeroized
	}

	return k.unwrap(wrapped)
}

func (k *PKCS11Key) unwrap(wrapped []byte) ([]byte, error) {
	var (
		mechanism  *pkcs11.Mechanism
		ciphertext []byte
	)

	if k.mechanism == MechanismRSAOAEP {
		if len(wrapped) < 1+nonceSize+tagSize || wrapped[0] != wrapVersion {
			return nil, fmt.Errorf("%w: bad root key wrap header", ErrMalformed)
		}

		params := pkcs11.NewOAEPParams(pkcs11.CKM_SHA256, pkcs11.CKG_MGF1_SHA256, pkcs11.CKZ_DATA_SPECIFIED, nil)
		mechanism = pkcs11.NewMechanism(pkcs11.CKM_RSA_PKCS_OAEP, params)
		ciphertext = wrapped[1:]
	} else {
		iv, sealed, err := splitGCMWrap(wrapped)
		if err != nil {
			return nil, err
		}

		params := pkcs11.NewGCMParams(iv, k.wrapAAD(), 8*tagSize)
		defer params.Free()

		mechanism = pkcs11.NewMechanism(pkcs11.CKM_AES_GCM, params)
		ciphertext = sealed
	}

	if err := k.ctx.DecryptInit(k.session, []*pkcs11.Mechanism{mechanism}, k.key); err != nil {
		return nil, fmt.Errorf("%w: unwrap the root key: %w", ErrPKCS11, err)
	}

	root, err := k.ctx.Decrypt(k.session, ciphertext)
	if err != nil {
		return nil, unwrapFailure(err)
	}

	if k.mechanism == MechanismRSAOAEP {
		return k.checkAAD(root)
	}

	return root, nil
}

func splitGCMWrap(wrapped []byte) ([]byte, []byte, error) {
	switch {
	case len(wrapped) >= 1+nonceSize+tagSize && wrapped[0] == wrapVersion:
		return bytes.Clone(wrapped[1 : 1+nonceSize]), wrapped[1+nonceSize:], nil
	case len(wrapped) >= 2 && wrapped[0] == wrapVersion2:
		n := int(wrapped[1])
		if n >= minWrapNonceSize && n <= maxWrapNonceSize && len(wrapped) >= 2+n+tagSize {
			return bytes.Clone(wrapped[2 : 2+n]), wrapped[2+n:], nil
		}
	}

	return nil, nil, fmt.Errorf("%w: bad root key wrap header", ErrMalformed)
}

func unwrapFailure(err error) error {
	if slices.ContainsFunc(unavailable, func(code uint) bool { return isCode(err, code) }) {
		return fmt.Errorf("%w: unwrap the root key: %w", ErrPKCS11, err)
	}

	return fmt.Errorf("%w: root key wrap: %w", ErrAuthentication, err)
}

func (k *PKCS11Key) bindAAD(root []byte) []byte {
	sum := sha256.Sum256(k.wrapAAD())

	return append(bytes.Clone(root), sum[:]...)
}

func (k *PKCS11Key) checkAAD(bound []byte) ([]byte, error) {
	defer clear(bound)

	sum := sha256.Sum256(k.wrapAAD())

	if len(bound) != KeySize+len(sum) || subtle.ConstantTimeCompare(bound[KeySize:], sum[:]) != 1 {
		return nil, fmt.Errorf("%w: root key wrap", ErrAuthentication)
	}

	return bytes.Clone(bound[:KeySize]), nil
}

func (k *PKCS11Key) Zeroize() {
	k.mu.Lock()
	defer k.mu.Unlock()

	if !k.open {
		return
	}

	_ = k.ctx.CloseSession(k.session)
	k.open = false
	k.public = nil
}
