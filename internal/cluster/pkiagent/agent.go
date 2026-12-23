// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

// Package pkiagent runs on every cluster node. It owns the local
// self-signed cluster certificate: generates it at first boot,
// persists it to disk, and POSTs the certificate (plus a join
// token, on a fresh node) to the leader's /cluster/pki/register
// endpoint so the leader replicates the pin to every voter.
package pkiagent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/ellanetworks/core/internal/cluster/listener"
	"github.com/ellanetworks/core/internal/encryption/keymanager"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/pki"
	"go.uber.org/zap"
)

// Filenames under <dataDir>/cluster-tls/.
const (
	leafCertFile = "leaf.crt"
	leafKeyFile  = "leaf.key"
	joinCertFile = "join.crt"
	joinKeyFile  = "join.key"
	peerPinsFile = "peer-pins.json"
)

var ErrJoinRefused = errors.New("the cluster refused this node")

type KeyExchange interface {
	JoinOffer(ctx context.Context) (*keymanager.JoinOffer, error)
	TakeJoinReply(ctx context.Context, offer *keymanager.JoinOffer, reply *keymanager.JoinReply) error
}

// Agent manages the local node's cluster cert.
type Agent struct {
	NodeID      string
	ClusterID   string
	DataDir     string
	BindAddress string
	Keys        KeyExchange

	current atomic.Pointer[tls.Certificate]
}

// NewAgent returns an unloaded agent. Callers must invoke Load,
// JoinFlow, or GenerateAndPersist before Leaf returns a usable
// certificate.
func NewAgent(nodeID string, clusterID, dataDir, bindAddress string) *Agent {
	return &Agent{
		NodeID:      nodeID,
		ClusterID:   clusterID,
		DataDir:     dataDir,
		BindAddress: bindAddress,
	}
}

// Leaf is a listener.Config.Leaf accessor.
func (a *Agent) Leaf() *tls.Certificate {
	return a.current.Load()
}

// HaveLeafOnDisk reports whether leaf.crt and leaf.key both exist and pair.
func (a *Agent) HaveLeafOnDisk() bool {
	certPEM, err := os.ReadFile(a.path(leafCertFile)) // #nosec G304 -- under dataDir
	if err != nil {
		return false
	}

	keyPEM, err := os.ReadFile(a.path(leafKeyFile)) // #nosec G304 -- under dataDir
	if err != nil {
		return false
	}

	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		logger.EllaLog.Warn("on-disk cluster leaf and key do not pair; treating as absent",
			zap.String("path", a.path(leafCertFile)), zap.Error(err))

		return false
	}

	return true
}

// Load reads the on-disk cert and key into memory. Idempotent.
func (a *Agent) Load() error {
	certPEM, err := os.ReadFile(a.path(leafCertFile)) // #nosec G304 -- under dataDir
	if err != nil {
		return fmt.Errorf("read leaf.crt: %w", err)
	}

	keyPEM, err := os.ReadFile(a.path(leafKeyFile)) // #nosec G304
	if err != nil {
		return fmt.Errorf("read leaf.key: %w", err)
	}

	c, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return fmt.Errorf("load leaf+key: %w", err)
	}

	if leaf, err := x509.ParseCertificate(c.Certificate[0]); err == nil {
		c.Leaf = leaf

		if cid, _, err := pki.IdentityFromCert(leaf); err == nil {
			a.ClusterID = cid
		}
	}

	a.current.Store(&c)

	return nil
}

// prepareNewCert generates a fresh keypair and self-signed
// certificate in memory. Nothing is persisted and the agent's live
// cert is unchanged; callers must invoke installCert after the
// new cert's fingerprint has been registered cluster-wide.
func (a *Agent) prepareNewCert() (certPEM, keyPEM []byte, cert *x509.Certificate, err error) {
	if a.ClusterID == "" {
		return nil, nil, nil, fmt.Errorf("cluster id not set")
	}

	cert, key, err := pki.GenerateNodeCert(a.NodeID, a.ClusterID, pki.DefaultNodeCertTTL)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("generate cert: %w", err)
	}

	certPEM = pki.EncodeCertPEM(cert)

	keyPEM, err = pki.EncodePrivateKeyPEM(key)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("encode key: %w", err)
	}

	return certPEM, keyPEM, cert, nil
}

// installCert atomically writes the keypair to disk and swaps the
// live tls.Certificate. Callers must ensure the cert's fingerprint
// is already pinned in cluster_node_certs before installing,
// otherwise peers will refuse subsequent handshakes from this
// node.
func (a *Agent) installCert(certPEM, keyPEM []byte, cert *x509.Certificate) error {
	if err := os.MkdirAll(filepath.Dir(a.path(leafCertFile)), 0o700); err != nil {
		return fmt.Errorf("mkdir cluster-tls: %w", err)
	}

	if err := atomicWrite(a.path(leafKeyFile), keyPEM, 0o600); err != nil {
		return err
	}

	if err := atomicWrite(a.path(leafCertFile), certPEM, 0o644); err != nil {
		return err
	}

	c, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return fmt.Errorf("pair after store: %w", err)
	}

	c.Leaf = cert

	a.current.Store(&c)

	return nil
}

// GenerateAndPersist generates a fresh self-signed cluster cert
// and installs it as the live cert. The first-leader bootstrap
// path uses this; the cert's fingerprint is registered immediately
// afterwards via the in-process issuer (no remote step that can
// fail). Joining and rotating nodes use prepareNewCert + (POST) +
// installCert so that a failed remote register leaves the live
// cert untouched.
func (a *Agent) GenerateAndPersist() error {
	certPEM, keyPEM, cert, err := a.prepareNewCert()
	if err != nil {
		return err
	}

	return a.installCert(certPEM, keyPEM, cert)
}

// RegisterRequest is the wire format posted to /cluster/pki/register.
type RegisterRequest struct {
	CertPEM    string                `json:"certPEM"`
	Token      string                `json:"token,omitempty"`
	NodeID     pki.NodeID            `json:"nodeID"`
	ClusterID  string                `json:"clusterID"`
	Encryption *keymanager.JoinOffer `json:"encryption,omitempty"`
}

// PinRecord is one entry in cluster_node_certs as carried over the
// wire to a joining or rotating node so it can seed its local pin
// map at the next listener startup.
type PinRecord struct {
	NodeID      pki.NodeID `json:"nodeID"`
	Fingerprint string     `json:"fingerprint"`
}

// RegisterResponse is returned on a successful register. Pins is
// the full snapshot of cluster_node_certs at the moment the
// registration committed; the caller persists it so its listener
// can verify peers before Raft replication catches up.
type RegisterResponse struct {
	Fingerprint string                `json:"fingerprint"`
	Pins        []PinRecord           `json:"pins"`
	Encryption  *keymanager.JoinReply `json:"encryption,omitempty"`
}

// JoinFlow runs on a fresh node. It reads the token's claims (without
// HMAC verification) to obtain the leader's cert pin and the cluster
// id, generates a self-signed cert in memory, dials the leader's
// bootstrap ALPN with the leader-cert pin enforced, and POSTs
// (cert, token) to /cluster/pki/register. The new cert is installed
// only after the leader has replicated the pin, so a failed POST
// leaves the agent's state untouched.
func (a *Agent) JoinFlow(ctx context.Context, serverAddr, token string) error {
	claims, err := pki.ExtractClaimsUnverified(token)
	if err != nil {
		return fmt.Errorf("parse join token: %w", err)
	}

	pins := claims.PinSet()
	if len(pins) == 0 {
		return fmt.Errorf("join token has no cluster cert pins")
	}

	if claims.ClusterID == "" {
		return fmt.Errorf("join token has no cluster id")
	}

	if a.ClusterID == "" {
		a.ClusterID = claims.ClusterID
	}

	certPEM, keyPEM, cert, err := a.ensureJoinCert(claims.ClusterID)
	if err != nil {
		return fmt.Errorf("prepare cert: %w", err)
	}

	device, err := listener.ResolveBindDevice(ctx, a.BindAddress)
	if err != nil {
		return fmt.Errorf("resolve cluster bootstrap bind %s: %w", a.BindAddress, err)
	}

	client, err := bootstrapHTTPClient(pins, device)
	if err != nil {
		return err
	}

	defer client.CloseIdleConnections()

	var offer *keymanager.JoinOffer

	if a.Keys != nil {
		if offer, err = a.Keys.JoinOffer(ctx); err != nil {
			return fmt.Errorf("read this node's encryption key: %w", err)
		}
	}

	reply, err := a.postRegister(ctx, client, "https://"+serverAddr+"/cluster/pki/register", token, certPEM, offer)
	if err != nil {
		return err
	}

	if a.Keys != nil {
		if err := a.Keys.TakeJoinReply(ctx, offer, reply.Encryption); err != nil {
			logger.EllaLog.Error("Joined, but could not take the cluster's encryption key file: this node stays locked until it can",
				zap.Error(err))
		}
	}

	if err := a.installCert(certPEM, keyPEM, cert); err != nil {
		return err
	}

	a.discardJoinCert()

	return nil
}

func (a *Agent) ensureJoinCert(clusterID string) (certPEM, keyPEM []byte, cert *x509.Certificate, err error) {
	certPEM, keyPEM, cert = a.loadJoinCert(clusterID)
	if cert != nil {
		return certPEM, keyPEM, cert, nil
	}

	certPEM, keyPEM, cert, err = a.prepareNewCert()
	if err != nil {
		return nil, nil, nil, err
	}

	if err := os.MkdirAll(filepath.Dir(a.path(joinCertFile)), 0o700); err != nil {
		return nil, nil, nil, fmt.Errorf("mkdir cluster-tls: %w", err)
	}

	if err := atomicWrite(a.path(joinKeyFile), keyPEM, 0o600); err != nil {
		return nil, nil, nil, err
	}

	if err := atomicWrite(a.path(joinCertFile), certPEM, 0o644); err != nil {
		return nil, nil, nil, err
	}

	return certPEM, keyPEM, cert, nil
}

func (a *Agent) loadJoinCert(clusterID string) (certPEM, keyPEM []byte, cert *x509.Certificate) {
	certPEM, err := os.ReadFile(a.path(joinCertFile)) // #nosec G304 -- under dataDir
	if err != nil {
		return nil, nil, nil
	}

	keyPEM, err = os.ReadFile(a.path(joinKeyFile)) // #nosec G304 -- under dataDir
	if err != nil {
		return nil, nil, nil
	}

	cert, err = pki.ParseCertPEM(certPEM)
	if err != nil {
		return nil, nil, nil
	}

	certClusterID, certNodeID, err := pki.IdentityFromCert(cert)
	if err != nil || certClusterID != clusterID || certNodeID != a.NodeID {
		logger.EllaLog.Info("discarding pending join cert with a stale identity",
			zap.String("want_cluster", clusterID), zap.String("want_node", a.NodeID),
			zap.String("got_cluster", certClusterID), zap.String("got_node", certNodeID))

		return nil, nil, nil
	}

	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return nil, nil, nil
	}

	return certPEM, keyPEM, cert
}

func (a *Agent) discardJoinCert() {
	for _, f := range []string{joinCertFile, joinKeyFile} {
		if err := os.Remove(a.path(f)); err != nil && !os.IsNotExist(err) {
			logger.EllaLog.Warn("failed to remove pending join cert",
				zap.String("file", f), zap.Error(err))
		}
	}
}

func (a *Agent) postRegister(ctx context.Context, client *http.Client, url, token string, certPEM []byte, offer *keymanager.JoinOffer) (*RegisterResponse, error) {
	body, err := json.Marshal(RegisterRequest{
		CertPEM:    string(certPEM),
		Token:      token,
		NodeID:     pki.NodeID(a.NodeID),
		ClusterID:  a.ClusterID,
		Encryption: offer,
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")

	// #nosec G107 -- the seed address is caller-supplied, so the dial
	// outcome is deliberately not echoed back to the caller below.
	resp, err := client.Do(req)
	if err != nil {
		logger.EllaLog.Warn("cluster PKI register request failed",
			zap.String("url", url), zap.Error(err))

		return nil, errors.New("could not reach the cluster address")
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

		logger.EllaLog.Warn("cluster PKI register request rejected",
			zap.String("url", url), zap.Int("status", resp.StatusCode),
			zap.String("body", string(msg)))

		if resp.StatusCode == http.StatusPreconditionFailed {
			return nil, fmt.Errorf("%w: %s", ErrJoinRefused, refusal(msg))
		}

		return nil, fmt.Errorf("the cluster rejected this node's registration (status %d)", resp.StatusCode)
	}

	var out RegisterResponse

	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode register response: %w", err)
	}

	if len(out.Pins) > 0 {
		if err := a.storePeerPins(out.Pins); err != nil {
			return nil, fmt.Errorf("persist peer pins: %w", err)
		}
	}

	return &out, nil
}

func refusal(body []byte) string {
	var e struct {
		Error string `json:"error"`
	}

	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return e.Error
	}

	return "no reason given"
}

func (a *Agent) path(name string) string {
	return filepath.Join(a.DataDir, "cluster-tls", name)
}

// LoadPeerPins reads the pin snapshot last persisted by JoinFlow
// (or any later register call). Returns an empty map and no error
// when the file is absent — fresh nodes have nothing to seed yet.
func (a *Agent) LoadPeerPins() (map[string]string, error) {
	raw, err := os.ReadFile(a.path(peerPinsFile)) // #nosec G304 -- under dataDir
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}

		return nil, fmt.Errorf("read peer-pins.json: %w", err)
	}

	var records []PinRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, fmt.Errorf("parse peer-pins.json: %w", err)
	}

	out := make(map[string]string, len(records))
	for _, r := range records {
		out[r.Fingerprint] = string(r.NodeID)
	}

	logger.EllaLog.Debug("loaded peer-pins.json",
		zap.Int("count", len(out)),
		zap.String("path", a.path(peerPinsFile)))

	return out, nil
}

func (a *Agent) storePeerPins(records []PinRecord) error {
	if err := os.MkdirAll(filepath.Dir(a.path(peerPinsFile)), 0o700); err != nil {
		return fmt.Errorf("mkdir cluster-tls: %w", err)
	}

	data, err := json.Marshal(records)
	if err != nil {
		return fmt.Errorf("marshal peer pins: %w", err)
	}

	if err := atomicWrite(a.path(peerPinsFile), data, 0o644); err != nil {
		return err
	}

	logger.EllaLog.Debug("persisted peer-pins.json",
		zap.Int("count", len(records)),
		zap.String("path", a.path(peerPinsFile)))

	return nil
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)

	fh, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}

	tmp := fh.Name()

	if err := fh.Chmod(mode); err != nil {
		_ = fh.Close()
		_ = os.Remove(tmp)

		return err
	}

	if _, err := fh.Write(data); err != nil {
		_ = fh.Close()
		_ = os.Remove(tmp)

		return err
	}

	if err := fh.Sync(); err != nil {
		_ = fh.Close()
		_ = os.Remove(tmp)

		return err
	}

	if err := fh.Close(); err != nil {
		_ = os.Remove(tmp)

		return err
	}

	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}

	return syncDir(dir)
}

func syncDir(dir string) error {
	fh, err := os.Open(dir) // #nosec G304 -- under dataDir
	if err != nil {
		return err
	}

	if err := fh.Sync(); err != nil {
		_ = fh.Close()

		return err
	}

	return fh.Close()
}

// bootstrapHTTPClient returns an HTTP client that dials the bootstrap
// ALPN without a client cert and pins the server cert to any
// fingerprint in expectedFingerprints.
func bootstrapHTTPClient(expectedFingerprints []string, device string) (*http.Client, error) {
	raws := make([][]byte, 0, len(expectedFingerprints))

	for _, fp := range expectedFingerprints {
		raw, err := pki.ParseFingerprint(fp)
		if err != nil {
			return nil, err
		}

		raws = append(raws, raw)
	}

	if len(raws) == 0 {
		return nil, fmt.Errorf("no bootstrap pins supplied")
	}

	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		NextProtos:         []string{listener.ALPNPKIBootstrap},
		InsecureSkipVerify: true, // #nosec G402 -- VerifyConnection pins the fingerprint
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return fmt.Errorf("bootstrap: server presented no cert")
			}

			for _, c := range cs.PeerCertificates {
				sum := sha256.Sum256(c.Raw)
				for _, raw := range raws {
					if subtle.ConstantTimeCompare(sum[:], raw) == 1 {
						return nil
					}
				}
			}

			return fmt.Errorf("bootstrap: server cert chain matches none of the %d pinned cluster certs", len(raws))
		},
	}

	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:       tlsCfg,
			DialContext:           listener.DialContextTCPFromDevice(device),
			ForceAttemptHTTP2:     false,
			ResponseHeaderTimeout: 10 * time.Second,
		},
	}, nil
}
