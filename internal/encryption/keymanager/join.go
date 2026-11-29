// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

const (
	KeyFilePath = "/cluster/encryption/key-file"

	InitializeEncryptionAction = "initialize_encryption"
	SendEncryptionKeyAction    = "send_encryption_key"

	auditActor = "system"
)

var (
	ErrKeyRefused     = errors.New("encryption key refused")
	ErrKeyUnavailable = errors.New("this node cannot send the encryption key file")
)

type JoinOffer struct {
	Key *JoinKey `json:"key,omitempty"`
}

type JoinKey struct {
	Fingerprint string `json:"fingerprint"`
	Type        string `json:"type"`
	Mechanism   string `json:"mechanism"`
	Discardable bool   `json:"discardable,omitempty"`
}

type JoinReply struct {
	KeyMatches bool     `json:"keyMatches,omitempty"`
	KeyFile    []byte   `json:"keyFile,omitempty"`
	Keys       []string `json:"keys,omitempty"`
}

func (k *JoinKey) matches(w encryption.RootWrap) bool {
	return k.Fingerprint == w.Fingerprint && k.Type == w.Type && k.Mechanism == w.Mechanism
}

func (m *Manager) CreateKeys(ctx context.Context) (encryption.Sealed, *encryption.Keyring, error) {
	m.unlockMu.Lock()
	defer m.unlockMu.Unlock()

	if err := m.rejectedErr(); err != nil {
		return encryption.Sealed{}, nil, err
	}

	if m.keys.Unlocked() || m.Status().Locked {
		return encryption.Sealed{}, nil, errors.New("this node holds, or failed to unlock, other encryption keys: it does not initialize encryption")
	}

	ck, err := load(m.cfg.Key)
	if errors.Is(err, fs.ErrNotExist) && m.cfg.Key.Type == config.KeyTypeFile {
		ck, err = generateKeyFile(ctx, m.cfg.Key.FilePath)
	}

	if err != nil {
		if errors.Is(err, encryption.ErrPINRejected) {
			m.mu.Lock()
			m.rejected = fmt.Errorf("%w: fix the PIN and restart Ella Core", err)
			m.mu.Unlock()
		}

		return encryption.Sealed{}, nil, fmt.Errorf("%s: %w", describe(m.cfg.Key), err)
	}

	defer ck.Zeroize()

	return encryption.Initialize(ck)
}

func generateKeyFile(ctx context.Context, path string) (encryption.ClusterKey, error) {
	k, err := encryption.GenerateFileKey(path)
	if err != nil {
		return nil, err
	}

	logger.From(ctx, logger.EllaLog).Info("Generated the encryption key file", zap.String("path", path),
		zap.String("key", k.Fingerprint()))

	return k, nil
}

func (m *Manager) KeysCreated(ctx context.Context, sealed encryption.Sealed, keyring *encryption.Keyring) {
	m.unlockMu.Lock()

	if m.keys.Unlocked() {
		keyring.Zeroize()
	} else {
		m.keys.Install(keyring)
		m.installed = [sha256.Size]byte{}
		m.setConfigured(true)
		m.set(Status{Initialized: true, Fingerprint: sealed.Wrap.Fingerprint, ActiveTerm: keyring.ActiveTerm()}, nil)
	}

	m.unlockMu.Unlock()

	logger.From(ctx, logger.EllaLog).Info("Encryption initialized", zap.String("key", sealed.Wrap.Fingerprint))
	logger.LogAuditEvent(ctx, InitializeEncryptionAction, auditActor, "",
		fmt.Sprintf("Encryption initialized with the %s cluster key %s", sealed.Wrap.Type, sealed.Wrap.Fingerprint))

	m.Poke()
}

func (m *Manager) JoinOffer(ctx context.Context) (*JoinOffer, error) {
	m.unlockMu.Lock()
	defer m.unlockMu.Unlock()

	key, err := m.joiningKey(ctx)
	if err != nil {
		return nil, err
	}

	return &JoinOffer{Key: key}, nil
}

func (m *Manager) joiningKey(ctx context.Context) (*JoinKey, error) {
	k, err := load(m.cfg.Key)
	if errors.Is(err, fs.ErrNotExist) && m.cfg.Key.Type == config.KeyTypeFile {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe(m.cfg.Key), err)
	}

	defer k.Zeroize()

	st, err := m.store.EncryptionKeys(ctx)
	if err != nil {
		return nil, err
	}

	return &JoinKey{
		Fingerprint: k.Fingerprint(), Type: k.Type(), Mechanism: k.Mechanism(),
		Discardable: k.Type() == encryption.TypeFile && st.Initialized() && hasWrap(st, k) && m.store.DiscoveryPending(),
	}, nil
}

func (m *Manager) JoinReply(ctx context.Context, offer *JoinOffer) (*JoinReply, error) {
	if offer == nil {
		return nil, nil
	}

	st, err := m.store.EncryptionKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKeyUnavailable, err)
	}

	if !st.Initialized() {
		return &JoinReply{}, nil
	}

	reply := &JoinReply{Keys: fingerprints(st)}

	if k := offer.Key; k != nil {
		if slices.ContainsFunc(st.Wraps, k.matches) {
			reply.KeyMatches = true
			return reply, nil
		}

		if !k.Discardable || k.Type != encryption.TypeFile {
			return nil, fmt.Errorf("%w: the node's %s encryption key %s is not the cluster's %v: configure the node "+
				"with the cluster's key, or delete its key file so that it receives the cluster's", ErrKeyRefused, k.Type,
				k.Fingerprint, reply.Keys)
		}
	}

	contents, err := m.keyFile()
	if err != nil {
		return nil, err
	}

	reply.KeyFile = contents

	return reply, nil
}

func (m *Manager) KeyFileFor(ctx context.Context) (*JoinReply, error) {
	st, err := m.store.EncryptionKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKeyUnavailable, err)
	}

	if !st.Initialized() {
		return nil, fmt.Errorf("%w: encryption is not initialized", ErrKeyUnavailable)
	}

	contents, err := m.keyFile()
	if err != nil {
		return nil, err
	}

	return &JoinReply{KeyFile: contents, Keys: fingerprints(st)}, nil
}

func (m *Manager) KeyFileSent(ctx context.Context, nodeID string) {
	logger.From(ctx, logger.EllaLog).Info("Sent the encryption key file", zap.String("node", nodeID),
		zap.String("key", m.UnlockedWith()))
	logger.LogAuditEvent(ctx, SendEncryptionKeyAction, auditActor, "", "Encryption key file sent to node "+nodeID)
}

func (m *Manager) keyFile() ([]byte, error) {
	if m.cfg.Key.Type != config.KeyTypeFile {
		return nil, fmt.Errorf("%w: the cluster's encryption key is a %s key, which is never sent: configure the node "+
			"with it", ErrKeyRefused, m.cfg.Key.Type)
	}

	inUse := m.UnlockedWith()
	if inUse == "" {
		return nil, fmt.Errorf("%w: its encryption keys are locked", ErrKeyUnavailable)
	}

	contents, k, err := encryption.ReadFileKey(m.cfg.Key.FilePath)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKeyUnavailable, err)
	}

	fingerprint := k.Fingerprint()
	k.Zeroize()

	if fingerprint != inUse {
		clear(contents)

		return nil, fmt.Errorf("%w: its key file %s is %s, not the key in use %s", ErrKeyUnavailable,
			m.cfg.Key.FilePath, fingerprint, inUse)
	}

	return contents, nil
}

func (m *Manager) TakeJoinReply(ctx context.Context, offer *JoinOffer, reply *JoinReply) error {
	if reply == nil {
		return nil
	}

	defer clear(reply.KeyFile)

	m.unlockMu.Lock()
	defer m.unlockMu.Unlock()

	key, err := m.joiningKey(ctx)
	if err != nil {
		return err
	}

	received := ""

	if len(reply.KeyFile) > 0 {
		k, err := encryption.ParseFileKey(reply.KeyFile)
		if err != nil {
			return fmt.Errorf("the received encryption key file: %w", err)
		}

		received = k.Fingerprint()
		k.Zeroize()

		if !slices.Contains(reply.Keys, received) {
			return fmt.Errorf("the received encryption key %s is none of the cluster's keys %v", received, reply.Keys)
		}
	}

	var offered *JoinKey
	if offer != nil {
		offered = offer.Key
	}

	switch {
	case key == nil:
	case key.Fingerprint == received, reply.KeyMatches && offered != nil && offered.Fingerprint == key.Fingerprint:
		return nil
	case !key.Discardable && len(reply.Keys) == 0:
		return nil
	case !key.Discardable:
		return fmt.Errorf("the %s encryption key %s is not the cluster's %v, and it does not belong to this node's "+
			"replaced data: configure the node with the cluster's key, or delete its key file so that it receives "+
			"the cluster's", key.Type, key.Fingerprint, reply.Keys)
	}

	if key != nil {
		if err := m.moveKeyFileAside(ctx, key); err != nil {
			return err
		}
	}

	if len(reply.KeyFile) == 0 {
		return nil
	}

	return m.installKeyFile(ctx, reply.KeyFile, "Received the encryption key file with the join")
}

func (m *Manager) moveKeyFileAside(ctx context.Context, key *JoinKey) error {
	m.keys.Lock()

	kept := fmt.Sprintf("%s.replaced-%d", m.cfg.Key.FilePath, time.Now().Unix())

	if err := os.Rename(m.cfg.Key.FilePath, kept); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("move this node's own encryption key file aside before taking the cluster's: %w", err)
	}

	logger.From(ctx, logger.EllaLog).Info("Moved this node's own encryption key file aside: its data is replaced by "+
		"the cluster's, and its earlier backups need this key", zap.String("path", kept), zap.String("key", key.Fingerprint))

	return nil
}

func (m *Manager) installKeyFile(ctx context.Context, contents []byte, message string) error {
	k, err := encryption.CreateFileKey(m.cfg.Key.FilePath, contents)
	if err != nil {
		return err
	}

	logger.From(ctx, logger.EllaLog).Info(message, zap.String("path", m.cfg.Key.FilePath),
		zap.String("key", k.Fingerprint()))
	k.Zeroize()

	m.Poke()

	return nil
}

func (m *Manager) fetchAndMatch(ctx context.Context, st db.EncryptionKeys, cause error) (encryption.ClusterKey, int, error) {
	fetched, err := m.fetchKeyFile(ctx, st)
	if err != nil {
		return nil, 0, fmt.Errorf("%w; %w", cause, err)
	}

	if !fetched {
		return nil, 0, cause
	}

	return m.matchingKey(st)
}

func (m *Manager) fetchKeyFile(ctx context.Context, st db.EncryptionKeys) (bool, error) {
	if m.cfg.Key.Type != config.KeyTypeFile || m.store.IsLeader() {
		return false, nil
	}

	id := m.store.RaftID()
	if id == "" {
		return false, nil
	}

	members, err := m.store.ClusterMemberEncryptionKeys(ctx)
	if err != nil {
		return false, err
	}

	if _, ok := members[id]; !ok {
		return false, nil
	}

	resp, err := m.store.DoLeaderRequest(ctx, http.MethodPost, KeyFilePath, nil, "")
	if err != nil {
		return false, fmt.Errorf("fetch the encryption key file from the leader: %w", err)
	}

	defer clear(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("the leader did not send the encryption key file (status %d): %s", resp.StatusCode,
			errorMessage(resp.Body))
	}

	var reply JoinReply
	if err := json.Unmarshal(resp.Body, &reply); err != nil {
		return false, fmt.Errorf("decode the encryption key file from the leader: %w", err)
	}

	defer clear(reply.KeyFile)

	k, err := encryption.ParseFileKey(reply.KeyFile)
	if err != nil {
		return false, fmt.Errorf("the encryption key file from the leader: %w", err)
	}

	matches := hasWrap(st, k)
	fingerprint := k.Fingerprint()
	k.Zeroize()

	if !matches {
		return false, fmt.Errorf("the leader sent the encryption key %s, which is none of the cluster's keys %v",
			fingerprint, fingerprints(st))
	}

	if err := m.installKeyFile(ctx, reply.KeyFile, "Received the encryption key file from the leader"); err != nil {
		return false, err
	}

	return true, nil
}

func errorMessage(body []byte) string {
	var e struct {
		Error string `json:"error"`
	}

	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return e.Error
	}

	return "no error message"
}
