// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upflink

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ellanetworks/core/internal/config"
)

const (
	managedServerName   = "enrollment.upf.ella.invalid"
	userPlaneServerName = "user-plane.upf.ella.invalid"
	tokenPrefix         = "ella-upf-v1." // #nosec G101 -- Public token format prefix; the invitation secret is generated with crypto/rand.
	tokenLimit          = 16384
)

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func ValidName(name string) bool { return name != "local" && validName.MatchString(name) }

type Invitation struct {
	Controllers ControllerSet `json:"controllers,omitempty"`
	Name        string        `json:"name"`
	CorePin     string        `json:"core"`
	Secret      []byte        `json:"secret"`
}

func NewToken(name, pin string, controllers ControllerSet) (string, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", err
	}

	data, err := json.Marshal(Invitation{Name: name, CorePin: pin, Secret: secret, Controllers: controllers})
	if err != nil {
		return "", err
	}

	return tokenPrefix + base64.RawURLEncoding.EncodeToString(data), nil
}

func parseToken(token string) (Invitation, error) {
	var i Invitation

	encoded, ok := strings.CutPrefix(token, tokenPrefix)
	if !ok || len(token) > tokenLimit {
		return i, errors.New("invalid UPF enrollment token")
	}

	b, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || json.Unmarshal(b, &i) != nil || len(i.Secret) != 32 || !ValidName(i.Name) {
		return Invitation{}, errors.New("invalid UPF enrollment token")
	}

	pin, err := hex.DecodeString(i.CorePin)
	if err != nil || len(pin) != sha256.Size {
		return Invitation{}, errors.New("invalid core identity in UPF token")
	}

	if len(i.Controllers.Pins) > 0 {
		if err := i.Controllers.validate(); err != nil {
			return Invitation{}, err
		}

		if !slices.Contains(i.Controllers.Pins, i.CorePin) {
			return Invitation{}, errors.New("UPF invitation omits its issuing core")
		}
	}

	return i, nil
}

func TokenDigest(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

func publicKeyPin(cert *x509.Certificate) string {
	return fmt.Sprintf("%x", sha256.Sum256(cert.RawSubjectPublicKeyInfo))
}

type identity struct {
	Controllers ControllerSet `json:"controllers,omitempty"`
	Seed        []byte        `json:"key"`
	Name        string        `json:"name"`
	CorePin     string        `json:"core,omitempty"`
}

func readIdentity(path string) (identity, error) {
	var id identity

	b, err := os.ReadFile(path) // #nosec G304 -- Fixed identity filename under the operator-configured state directory.
	if err != nil {
		return id, err
	}

	if json.Unmarshal(b, &id) != nil || len(id.Seed) != ed25519.SeedSize || id.Name == "" {
		return identity{}, errors.New("invalid stored UPF link identity")
	}

	return id, nil
}

func createIdentity(path, name, pin string, controllers ControllerSet) (identity, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return identity{}, err
	}

	id := identity{Seed: make([]byte, ed25519.SeedSize), Name: name, CorePin: pin, Controllers: controllers}
	if _, err := rand.Read(id.Seed); err != nil {
		return identity{}, err
	}

	f, err := os.CreateTemp(dir, ".identity-*")
	if err != nil {
		return identity{}, err
	}

	defer func() { _ = os.Remove(f.Name()) }()

	err = json.NewEncoder(f).Encode(&id)
	if err == nil {
		err = f.Sync()
	}

	if err = errors.Join(err, f.Close()); err != nil {
		return identity{}, err
	}

	if err := os.Link(f.Name(), path); errors.Is(err, os.ErrExist) {
		return readIdentity(path)
	} else if err != nil {
		return identity{}, err
	}

	d, err := os.Open(dir) // #nosec G304 -- Open the locally configured identity directory to sync the new file entry.
	if err != nil {
		return identity{}, err
	}

	return id, errors.Join(d.Sync(), d.Close())
}

func (id identity) certificate() (tls.Certificate, error) {
	key := ed25519.NewKeyFromSeed(id.Seed)

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}

	now := time.Now()

	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: id.Name}, NotBefore: now.Add(-time.Minute), NotAfter: now.AddDate(10, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	if ip := net.ParseIP(id.Name); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{id.Name}
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return tls.Certificate{}, err
	}

	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, err
	}

	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
}

type CoreIdentity struct {
	Pin  string
	cert tls.Certificate
}

func LoadCore(dir string) (*CoreIdentity, error) {
	path := filepath.Join(dir, "upf-link", "core.json")

	id, err := readIdentity(path)
	if errors.Is(err, os.ErrNotExist) {
		id, err = createIdentity(path, managedServerName, "", ControllerSet{})
	}

	if err != nil {
		return nil, err
	}

	cert, err := id.certificate()
	if err != nil {
		return nil, err
	}

	return &CoreIdentity{Pin: publicKeyPin(cert.Leaf), cert: cert}, nil
}

func (c *CoreIdentity) EnrollmentTLS() *tls.Config {
	managed := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{c.cert}, ClientAuth: tls.RequireAnyClientCert, NextProtos: []string{"h2"}, SessionTicketsDisabled: true}
	managed.GetConfigForClient = func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		if h.ServerName != managedServerName {
			return nil, errors.New("this UPF listener requires token enrollment")
		}

		return managed, nil
	}

	return managed
}

func (c *CoreIdentity) DialTLS(workerPin string) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{c.cert},
		ServerName:         userPlaneServerName,
		InsecureSkipVerify: true, // #nosec G402 -- VerifyConnection checks the worker's enrolled public-key pin.
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) == 0 || publicKeyPin(s.PeerCertificates[0]) != workerPin {
				return errors.New("UPF public key does not match its enrollment")
			}

			return checkLeaf(s.PeerCertificates[0], x509.ExtKeyUsageServerAuth)
		},
	}
}

func readTokenFile(path string) (string, error) {
	var r io.Reader = os.Stdin

	if path != "-" {
		f, err := os.Open(path) // #nosec G304 -- The operator supplies the token file path through the service config or CLI.
		if err != nil {
			return "", err
		}
		defer func() { _ = f.Close() }()

		r = f
	}

	b, err := io.ReadAll(io.LimitReader(r, tokenLimit+1))
	if err != nil {
		return "", err
	}

	if len(b) > tokenLimit {
		return "", errors.New("UPF enrollment token too large")
	}

	return strings.TrimSpace(string(b)), nil
}

type WorkerIdentity struct {
	Name, Token, Pin string
	cert             tls.Certificate
	trust            *ControllerTrust
}

func (w *WorkerIdentity) EnrollmentTLS() *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{w.cert},
		ServerName:         managedServerName,
		InsecureSkipVerify: true, // #nosec G402 -- VerifyConnection checks the core's public-key pin against the worker's trusted controllers.
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) == 0 || !w.trust.Allows(publicKeyPin(s.PeerCertificates[0])) {
				return errors.New("core public key does not match the UPF invitation")
			}

			return checkLeaf(s.PeerCertificates[0], x509.ExtKeyUsageServerAuth)
		},
	}
}

func (w *WorkerIdentity) ServerTLS() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{w.cert}, ClientAuth: tls.RequireAnyClientCert, NextProtos: []string{"h2"}, SessionTicketsDisabled: true, VerifyConnection: func(s tls.ConnectionState) error {
		if len(s.PeerCertificates) == 0 || !w.trust.Allows(publicKeyPin(s.PeerCertificates[0])) {
			return errors.New("core public key is not a trusted controller")
		}

		return checkLeaf(s.PeerCertificates[0], x509.ExtKeyUsageClientAuth)
	}}
}

func LoadWorker(link *config.UPFLink, tokenFile string, trust ...*ControllerTrust) (*WorkerIdentity, error) {
	if tokenFile == "" {
		tokenFile = link.TokenFile
	}

	path := filepath.Join(link.StateDir, "worker.json")
	id, err := readIdentity(path)

	fresh := errors.Is(err, os.ErrNotExist)
	if err != nil && !fresh {
		return nil, err
	}

	var token string
	if tokenFile != "" {
		token, err = readTokenFile(tokenFile)
		if err != nil && (fresh || !errors.Is(err, os.ErrNotExist)) {
			return nil, err
		}
	}

	var inv Invitation
	if token != "" {
		inv, err = parseToken(token)
		if err != nil {
			return nil, err
		}

		if fresh {
			id, err = createIdentity(path, inv.Name, inv.CorePin, inv.Controllers)
			if err != nil {
				return nil, err
			}
		}

		if id.Name != inv.Name {
			return nil, errors.New("token does not match the saved worker identity")
		}
	} else if fresh {
		return nil, errors.New("first worker startup requires a UPF enrollment token (upf-link.token-file or -upf-token-file)")
	}

	if !ValidName(id.Name) || id.CorePin == "" {
		return nil, errors.New("invalid stored UPF worker identity")
	}

	cert, err := id.certificate()
	if err != nil {
		return nil, err
	}

	trusted := new(ControllerTrust)
	if len(trust) > 0 {
		trusted = trust[0]
	}

	if err := trusted.load(link.StateDir, id); err != nil {
		return nil, err
	}

	if token != "" && !trusted.Allows(inv.CorePin) {
		return nil, errors.New("token issuer is not a trusted controller for this worker")
	}

	return &WorkerIdentity{Name: id.Name, Token: token, Pin: publicKeyPin(cert.Leaf), cert: cert, trust: trusted}, nil
}

type ControllerSet struct {
	Version uint64   `json:"version"`
	Pins    []string `json:"pins"`
}
type ControllerTrust struct {
	mu   sync.Mutex
	path string
	set  ControllerSet
}

func (s ControllerSet) validate() error {
	if len(s.Pins) == 0 || len(s.Pins) > 128 {
		return errors.New("invalid UPF controller set size")
	}

	for _, p := range s.Pins {
		b, err := hex.DecodeString(p)
		if err != nil || len(b) != 32 {
			return errors.New("invalid UPF controller pin")
		}
	}

	return nil
}

func (c *ControllerTrust) load(dir string, id identity) error {
	c.path = filepath.Join(dir, "controllers.json")

	c.set = id.Controllers
	if len(c.set.Pins) == 0 {
		c.set.Pins = []string{id.CorePin}
	}

	b, err := os.ReadFile(c.path)
	if err == nil {
		if err := json.Unmarshal(b, &c.set); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return c.set.validate()
}

func TrustControllers(pins ...string) *ControllerTrust {
	return &ControllerTrust{set: ControllerSet{Pins: slices.Clone(pins)}}
}

func (c *ControllerTrust) Allows(pin string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Contains(c.set.Pins, pin)
}

func (c *ControllerTrust) Update(sender string, set ControllerSet) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !slices.Contains(c.set.Pins, sender) {
		return errors.New("controller no longer trusted")
	}

	if err := set.validate(); err != nil {
		return err
	}

	if set.Version < c.set.Version {
		return nil
	}

	if set.Version == c.set.Version && !slices.Equal(set.Pins, c.set.Pins) {
		return errors.New("inconsistent controller set revision")
	}

	if set.Version == c.set.Version {
		return nil
	}

	f, err := os.CreateTemp(filepath.Dir(c.path), ".controllers-*")
	if err != nil {
		return err
	}

	defer func() { _ = os.Remove(f.Name()) }()

	err = json.NewEncoder(f).Encode(set)
	if err == nil {
		err = f.Sync()
	}

	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}

	if err = os.Rename(f.Name(), c.path); err != nil {
		return err
	}

	c.set = set

	dir, err := os.Open(filepath.Dir(c.path))
	if err != nil {
		return err
	}

	return errors.Join(dir.Sync(), dir.Close())
}

func checkLeaf(leaf *x509.Certificate, usage x509.ExtKeyUsage) error {
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	_, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{usage}})

	return err
}
