// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/internal/encryption"
	_ "github.com/mattn/go-sqlite3"
)

const (
	encryptionComposeDir = "compose/ha-encryption/"
	encryptionDataDir    = "/data"
	encryptionKeyPath    = "/data/encryption.key"
	volumeHelperImage    = "busybox:stable-glibc"

	hsmClusterConf = "/etc/softhsm-cluster.conf"
	hsmOtherConf   = "/etc/softhsm-other.conf"

	adminEmail    = "admin@ellanetworks.com"
	adminPassword = "admin"
)

const hsmKeyYAML = `    type: pkcs11
    pkcs11:
      library: /usr/lib/softhsm/libsofthsm2.so
      token-label: ella
      pin-file: /etc/ella-core/hsm.pin
      key-label: ella-core
      mechanism: aes-gcm
`

type secretNeedle struct {
	name     string
	patterns [][]byte
}

func hexNeedle(name, value string) secretNeedle {
	n := secretNeedle{name: name, patterns: [][]byte{[]byte(strings.ToLower(value)), []byte(strings.ToUpper(value))}}

	if raw, err := hex.DecodeString(value); err == nil {
		n.patterns = append(n.patterns, raw)
	}

	return n
}

func textNeedle(name, value string) secretNeedle {
	return secretNeedle{name: name, patterns: [][]byte{[]byte(value)}}
}

func composeProject(composeDir string) string {
	return filepath.Base(filepath.Clean(composeDir))
}

func nodeService(node int) string {
	return fmt.Sprintf("ella-core-%d", node)
}

func nodeContainer(t *testing.T, ctx context.Context, dc *DockerClient, composeDir string, node int) string {
	t.Helper()

	name, err := dc.ResolveComposeContainer(ctx, composeProject(composeDir), nodeService(node))
	if err != nil {
		t.Fatalf("resolve node %d: %v", node, err)
	}

	return name
}

func nodeShell(ctx context.Context, container, script string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "--volumes-from", container, volumeHelperImage, "sh", "-ec", script)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("run %q against %s: %w: %s", script, container, err, out)
	}

	return string(out), nil
}

func mustNodeShell(t *testing.T, ctx context.Context, container, script string) string {
	t.Helper()

	out, err := nodeShell(ctx, container, script)
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func readNodeFile(ctx context.Context, container, path string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", "cp", container+":"+path, "-")

	var stderr bytes.Buffer

	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("docker cp %s:%s: %w: %s", container, path, err, stderr.String())
	}

	tr := tar.NewReader(bytes.NewReader(out))

	if _, err := tr.Next(); err != nil {
		return nil, fmt.Errorf("read %s:%s: %w", container, path, err)
	}

	return io.ReadAll(tr)
}

func mustReadNodeFile(t *testing.T, ctx context.Context, container, path string) []byte {
	t.Helper()

	data, err := readNodeFile(ctx, container, path)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func nodeFileExists(ctx context.Context, container, path string) bool {
	_, err := nodeShell(ctx, container, "test -e "+path)
	return err == nil
}

func copyNodeData(ctx context.Context, container, dst string) error {
	cmd := exec.CommandContext(ctx, "docker", "cp", container+":"+encryptionDataDir, dst)

	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker cp %s:%s: %w: %s", container, encryptionDataDir, err, out)
	}

	return nil
}

func writeNodeFile(t *testing.T, ctx context.Context, dc *DockerClient, container, path string, data []byte) {
	t.Helper()

	if err := dc.CopyBytesToContainer(ctx, container, data, path, 0o600); err != nil {
		t.Fatalf("write %s:%s: %v", container, path, err)
	}
}

func newFileKey(t *testing.T) []byte {
	t.Helper()

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatalf("generate a key: %v", err)
	}

	return []byte(base64.StdEncoding.EncodeToString(raw) + "\n")
}

func fileKeyFingerprint(t *testing.T, contents []byte) string {
	t.Helper()

	k, err := encryption.ParseFileKey(contents)
	if err != nil {
		t.Fatalf("parse key file: %v", err)
	}

	defer k.Zeroize()

	return k.Fingerprint()
}

func nodeConfigPath(composeDir string, node int) string {
	return filepath.Join(composeDir, "cfg", fmt.Sprintf("node%d", node), "core.yaml")
}

func setNodeEncryptionConfig(t *testing.T, node int, block string) {
	t.Helper()

	path := nodeConfigPath(encryptionComposeDir, node)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read node %d config: %v", node, err)
	}

	body := string(raw)
	if i := strings.Index(body, "\nencryption:\n"); i >= 0 {
		body = body[:i+1]
	}

	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}

	if block != "" {
		body += "encryption:\n" + block
	}

	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write node %d config: %v", node, err)
	}
}

func previousKeyFileBlock(path string) string {
	return fmt.Sprintf("  previous-key:\n    file:\n      path: %s\n", path)
}

func restartNode(t *testing.T, ctx context.Context, dc *DockerClient, composeDir string, node int) {
	t.Helper()

	stopNode(t, ctx, dc, composeDir, node)
	startNode(t, ctx, dc, composeDir, node)
}

func stopNode(t *testing.T, ctx context.Context, dc *DockerClient, composeDir string, node int) {
	t.Helper()

	if err := dc.ComposeStopWithFile(ctx, composeDir, ComposeFile(), nodeService(node)); err != nil {
		t.Fatalf("stop node %d: %v", node, err)
	}
}

func startNode(t *testing.T, ctx context.Context, dc *DockerClient, composeDir string, node int) {
	t.Helper()

	if err := dc.ComposeStartWithFile(ctx, composeDir, ComposeFile(), nodeService(node)); err != nil {
		t.Fatalf("start node %d: %v", node, err)
	}
}

func auditEntries(ctx context.Context, clients []*client.Client, action string) map[string]client.AuditLog {
	out := map[string]client.AuditLog{}

	for _, c := range clients {
		for page := 1; ; page++ {
			resp, err := c.ListAuditLogs(ctx, &client.ListAuditLogsParams{Page: page, PerPage: 100, Action: action})
			if err != nil {
				break
			}

			for _, e := range resp.Items {
				if e.Action == action {
					out[e.ID] = e
				}
			}

			if page*100 >= resp.TotalCount {
				break
			}
		}
	}

	return out
}

func auditCount(ctx context.Context, clients []*client.Client, action string) int {
	return len(auditEntries(ctx, clients, action))
}

func waitForAudit(t *testing.T, ctx context.Context, clients []*client.Client, action string, want int, timeout time.Duration) {
	t.Helper()

	deadline := time.Now().Add(timeout)

	for {
		got := auditCount(ctx, clients, action)
		if got >= want {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("audit action %s recorded %d times within %s, want %d", action, got, timeout, want)
		}

		select {
		case <-ctx.Done():
			t.Fatalf("waiting for audit action %s: %v", action, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

func assertAuditCount(t *testing.T, ctx context.Context, clients []*client.Client, action string, want int) {
	t.Helper()

	if got := auditCount(ctx, clients, action); got != want {
		t.Fatalf("audit action %s recorded %d times, want %d", action, got, want)
	}
}

type readiness struct {
	Ready  bool `json:"ready"`
	Checks []struct {
		Name   string `json:"name"`
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	} `json:"checks"`
}

func (r readiness) check(name string) (bool, string, bool) {
	for _, c := range r.Checks {
		if c.Name == name {
			return c.OK, c.Detail, true
		}
	}

	return false, "", false
}

func readReadiness(ctx context.Context, baseURL string) (readiness, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v1/readyz", nil)
	if err != nil {
		return readiness{}, err
	}

	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return readiness{}, err
	}

	defer func() { _ = resp.Body.Close() }()

	var envelope struct {
		Result readiness `json:"result"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return readiness{}, fmt.Errorf("decode readiness: %w", err)
	}

	return envelope.Result, nil
}

func waitForLockReason(t *testing.T, ctx context.Context, node int, fragment string, timeout time.Duration) {
	t.Helper()

	deadline := time.Now().Add(timeout)

	var last string

	for {
		r, err := readReadiness(ctx, APIAddressForCluster(node))
		if err == nil {
			ok, detail, found := r.check("encryption")
			last = detail

			if found && !ok && strings.Contains(detail, fragment) {
				return
			}
		}

		if time.Now().After(deadline) {
			t.Fatalf("node %d encryption readiness never failed with %q within %s: last detail %q", node, fragment, timeout, last)
		}

		select {
		case <-ctx.Done():
			t.Fatalf("waiting for node %d to lock: %v", node, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

func waitForEncryptionCheck(t *testing.T, ctx context.Context, node int, wantOK bool, timeout time.Duration) readiness {
	t.Helper()

	deadline := time.Now().Add(timeout)

	var (
		last    readiness
		lastErr error
	)

	for {
		r, err := readReadiness(ctx, APIAddressForCluster(node))
		if err == nil {
			last = r

			if ok, _, found := r.check("encryption"); found && ok == wantOK {
				return r
			}
		}

		lastErr = err

		if time.Now().After(deadline) {
			t.Fatalf("node %d encryption readiness check never became ok=%v within %s: %+v (%v)", node, wantOK, timeout, last, lastErr)
		}

		select {
		case <-ctx.Done():
			t.Fatalf("waiting for node %d encryption readiness: %v", node, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

func memberByAddress(members []client.ClusterMember, node int) (client.ClusterMember, bool) {
	addr := ClusterAddressWithPort(node, 7000)
	for _, m := range members {
		if m.RaftAddress == addr {
			return m, true
		}
	}

	return client.ClusterMember{}, false
}

func waitForMember(t *testing.T, ctx context.Context, c *client.Client, node int, what string, cond func(client.ClusterMember) bool, timeout time.Duration) client.ClusterMember {
	t.Helper()

	deadline := time.Now().Add(timeout)

	var (
		last    client.ClusterMember
		lastErr error
	)

	for {
		members, err := c.ListClusterMembers(ctx)
		if err == nil {
			if m, ok := memberByAddress(members, node); ok {
				last = m
				if cond(m) {
					return m
				}
			}
		}

		lastErr = err

		if time.Now().After(deadline) {
			t.Fatalf("node %d member never %s within %s: %+v (%v)", node, what, timeout, last, lastErr)
		}

		select {
		case <-ctx.Done():
			t.Fatalf("waiting for node %d member to be %s: %v", node, what, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

func waitForMembersLocalTerm(t *testing.T, ctx context.Context, c *client.Client, nodes []int, term uint32) {
	t.Helper()

	for _, n := range nodes {
		waitForMember(t, ctx, c, n, fmt.Sprintf("at local term %d", term), func(m client.ClusterMember) bool {
			return m.LocalTerm == term && !m.Locked
		}, 2*time.Minute)
	}
}

func nodeMetric(node int, name string) (float64, bool, error) {
	body, err := scrapeMetrics(APIAddressForCluster(node))
	if err != nil {
		return 0, false, err
	}

	for line := range strings.SplitSeq(string(body), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != name {
			continue
		}

		v, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			return 0, false, err
		}

		return v, true, nil
	}

	return 0, false, nil
}

func waitForNodeMetric(t *testing.T, ctx context.Context, node int, name string, cond func(float64) bool, what string, timeout time.Duration) float64 {
	t.Helper()

	deadline := time.Now().Add(timeout)

	var (
		last    float64
		found   bool
		lastErr error
	)

	for {
		v, ok, err := nodeMetric(node, name)
		if err == nil && ok {
			last, found = v, true
			if cond(v) {
				return v
			}
		}

		lastErr = err

		if time.Now().After(deadline) {
			t.Fatalf("node %d metric %s never %s within %s (last %v, found %v, err %v)", node, name, what, timeout, last, found, lastErr)
		}

		select {
		case <-ctx.Done():
			t.Fatalf("waiting for node %d metric %s: %v", node, name, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

type rawResponse struct {
	status     int
	retryAfter string
	body       string
}

func rawRequest(ctx context.Context, method, url, token string, body []byte) (rawResponse, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return rawResponse{}, err
	}

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return rawResponse{}, err
	}

	defer func() { _ = resp.Body.Close() }()

	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))

	return rawResponse{status: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After"), body: string(b)}, nil
}

func loginClient(t *testing.T, ctx context.Context, baseURL string) *client.Client {
	t.Helper()

	c, err := newInsecureClient(baseURL)
	if err != nil {
		t.Fatalf("client for %s: %v", baseURL, err)
	}

	deadline := time.Now().Add(time.Minute)

	for {
		err := c.Login(ctx, &client.LoginOptions{Email: adminEmail, Password: adminPassword})
		if err == nil {
			return c
		}

		if time.Now().After(deadline) {
			t.Fatalf("log in to %s: %v", baseURL, err)
		}

		time.Sleep(time.Second)
	}
}

func rotateEncryptionKeys(t *testing.T, ctx context.Context, clients []*client.Client, nodes []int) {
	t.Helper()

	deadline := time.Now().Add(2 * time.Minute)

	for {
		node := waitForLeaderAmong(t, ctx, clients, nodes, time.Minute)

		err := loginClient(t, ctx, APIAddressForCluster(node)).RotateEncryptionKeys(ctx)
		if err == nil {
			return
		}

		retryable := strings.Contains(err.Error(), "409") || strings.Contains(err.Error(), "421") || strings.Contains(err.Error(), "503")
		if time.Now().After(deadline) || !retryable {
			t.Fatalf("rotate the encryption keys on node %d: %v", node, err)
		}

		time.Sleep(2 * time.Second)
	}
}

func waitForLeaderAmong(t *testing.T, ctx context.Context, clients []*client.Client, nodes []int, timeout time.Duration) int {
	t.Helper()

	deadline := time.Now().Add(timeout)

	for {
		for _, n := range nodes {
			s, err := clients[n-1].GetStatus(ctx)
			if err == nil && s.Cluster.Enabled && s.Cluster.Role == "Leader" {
				return n
			}
		}

		if time.Now().After(deadline) {
			t.Fatalf("none of nodes %v became the leader within %s", nodes, timeout)
		}

		time.Sleep(time.Second)
	}
}

func waitForDrainState(t *testing.T, ctx context.Context, c *client.Client, node int, state string) {
	t.Helper()

	waitForMember(t, ctx, c, node, "drain state "+state, func(m client.ClusterMember) bool {
		return m.DrainState == state
	}, 2*time.Minute)
}

func drainNode(t *testing.T, ctx context.Context, via *client.Client, node int) {
	t.Helper()

	m := waitForMember(t, ctx, via, node, "listed", func(client.ClusterMember) bool { return true }, time.Minute)

	deadline := time.Now().Add(2 * time.Minute)

	for {
		_, err := via.DrainClusterMember(ctx, m.NodeID)
		if err == nil {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("drain node %d: %v", node, err)
		}

		time.Sleep(2 * time.Second)
	}

	waitForDrainState(t, ctx, via, node, "drained")
}

func resumeNode(t *testing.T, ctx context.Context, via *client.Client, node int) {
	t.Helper()

	m := waitForMember(t, ctx, via, node, "listed", func(client.ClusterMember) bool { return true }, time.Minute)

	deadline := time.Now().Add(2 * time.Minute)

	for {
		err := via.ResumeClusterMember(ctx, m.NodeID)
		if err == nil {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("resume node %d: %v", node, err)
		}

		time.Sleep(2 * time.Second)
	}

	waitForDrainState(t, ctx, via, node, "active")
}

func waitForMemberHealthy(t *testing.T, ctx context.Context, via *client.Client, node int) {
	t.Helper()

	m := waitForMember(t, ctx, via, node, "listed", func(client.ClusterMember) bool { return true }, time.Minute)
	deadline := time.Now().Add(3 * time.Minute)

	for {
		state, err := via.GetAutopilotState(ctx)
		if err == nil {
			for _, s := range state.Servers {
				if s.NodeID == m.NodeID && s.Healthy {
					return
				}
			}
		}

		if time.Now().After(deadline) {
			t.Fatalf("node %d never became healthy: %+v (%v)", node, state, err)
		}

		time.Sleep(2 * time.Second)
	}
}

func createSecretSubscriber(t *testing.T, ctx context.Context, c *client.Client, imsi, key, opc string) {
	t.Helper()

	deadline := time.Now().Add(time.Minute)

	for {
		err := c.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
			Imsi: imsi, Key: key, OPc: opc, SequenceNumber: "000000000022", ProfileName: "default",
		})
		if err == nil {
			return
		}

		if !isTransientWriteError(err) || time.Now().After(deadline) {
			t.Fatalf("create subscriber %s: %v", imsi, err)
		}

		time.Sleep(time.Second)
	}
}

func createBGPPeerWithPassword(t *testing.T, ctx context.Context, c *client.Client, address string, remoteAS int, password string) {
	t.Helper()

	deadline := time.Now().Add(time.Minute)

	for {
		err := c.CreateBGPPeer(ctx, &client.CreateBGPPeerOptions{
			Address: address, RemoteAS: remoteAS, HoldTime: 90, Password: password, Description: "encryption test",
		})
		if err == nil {
			return
		}

		if !isTransientWriteError(err) || time.Now().After(deadline) {
			t.Fatalf("create BGP peer %s: %v", address, err)
		}

		time.Sleep(time.Second)
	}
}

func assertCredentials(t *testing.T, ctx context.Context, c *client.Client, imsi, key, opc, when string) {
	t.Helper()

	deadline := time.Now().Add(time.Minute)

	for {
		creds, err := c.GetSubscriberCredentials(ctx, &client.GetSubscriberCredentialsOptions{ID: imsi})
		if err == nil {
			if !strings.EqualFold(creds.Key, key) || !strings.EqualFold(creds.Opc, opc) {
				t.Fatalf("subscriber %s credentials %s: key=%s opc=%s, want key=%s opc=%s", imsi, when, creds.Key, creds.Opc, key, opc)
			}

			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("read the credentials of %s %s: %v", imsi, when, err)
		}

		time.Sleep(time.Second)
	}
}

func assertBGPPeerPasswordSet(t *testing.T, ctx context.Context, c *client.Client, address, when string) {
	t.Helper()

	peers, err := c.ListBGPPeers(ctx, &client.ListParams{Page: 1, PerPage: 100})
	if err != nil {
		t.Fatalf("list BGP peers %s: %v", when, err)
	}

	for _, p := range peers.Items {
		if p.Address == address {
			if !p.HasPassword {
				t.Fatalf("BGP peer %s lost its password %s", address, when)
			}

			return
		}
	}

	t.Fatalf("BGP peer %s missing %s: %+v", address, when, peers.Items)
}

type secretHit struct {
	file   string
	needle string
}

func scanForSecrets(root string, needles []secretNeedle, include func(rel string) bool) ([]secretHit, error) {
	var hits []secretHit

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			return nil
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}

		if !include(rel) {
			return nil
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		for _, n := range needles {
			for _, p := range n.patterns {
				if bytes.Contains(data, p) {
					hits = append(hits, secretHit{file: rel, needle: n.name})
					break
				}
			}
		}

		return nil
	})

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].file != hits[j].file {
			return hits[i].file < hits[j].file
		}

		return hits[i].needle < hits[j].needle
	})

	return hits, err
}

func storageFile(rel string) bool {
	rel = filepath.ToSlash(rel)

	return strings.HasPrefix(rel, "ella.db") || strings.HasPrefix(rel, "raft/")
}

func waitForPlaintextGone(t *testing.T, ctx context.Context, containers []string, needles []secretNeedle, when string, timeout time.Duration) {
	t.Helper()

	deadline := time.Now().Add(timeout)

	for i, c := range containers {
		for {
			hits := nodeSecretHits(t, ctx, c, needles)
			if len(hits) == 0 {
				break
			}

			if time.Now().After(deadline) {
				t.Fatalf("node %d still stores secrets in plaintext %s: %+v", i+1, when, hits)
			}

			time.Sleep(5 * time.Second)
		}
	}
}

func nodeSecretHits(t *testing.T, ctx context.Context, container string, needles []secretNeedle) []secretHit {
	t.Helper()

	dir := t.TempDir()

	if err := copyNodeData(ctx, container, dir); err != nil {
		t.Fatal(err)
	}

	hits, err := scanForSecrets(filepath.Join(dir, filepath.Base(encryptionDataDir)), needles, storageFile)
	if err != nil {
		t.Fatalf("scan %s: %v", container, err)
	}

	return hits
}

func backupSecretHits(t *testing.T, backupPath string, needles []secretNeedle) []secretHit {
	t.Helper()

	dir := t.TempDir()

	if err := extractTarGz(backupPath, dir); err != nil {
		t.Fatalf("extract %s: %v", backupPath, err)
	}

	hits, err := scanForSecrets(dir, needles, func(string) bool { return true })
	if err != nil {
		t.Fatalf("scan backup %s: %v", backupPath, err)
	}

	return hits
}

func extractTarGz(path, dst string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}

	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}

	tr := tar.NewReader(gz)

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return err
		}

		if hdr.Typeflag != tar.TypeReg {
			continue
		}

		name := filepath.Join(dst, filepath.Base(hdr.Name))

		out, err := os.Create(name)
		if err != nil {
			return err
		}

		if _, err := io.Copy(out, io.LimitReader(tr, 1<<30)); err != nil {
			_ = out.Close()
			return err
		}

		if err := out.Close(); err != nil {
			return err
		}
	}
}

func hitNames(hits []secretHit) map[string]bool {
	out := map[string]bool{}
	for _, h := range hits {
		out[h.needle] = true
	}

	return out
}

func editNodeDatabase(t *testing.T, ctx context.Context, container string, edit func(*sql.DB) error) {
	t.Helper()

	dir := t.TempDir()

	if err := copyNodeData(ctx, container, dir); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, filepath.Base(encryptionDataDir), "ella.db")

	conn, err := sql.Open("sqlite3", "file:"+dbPath+"?_foreign_keys=off")
	if err != nil {
		t.Fatalf("open %s database: %v", container, err)
	}

	if err := edit(conn); err != nil {
		_ = conn.Close()

		t.Fatalf("edit %s database: %v", container, err)
	}

	if _, err := conn.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		_ = conn.Close()

		t.Fatalf("checkpoint %s database: %v", container, err)
	}

	if err := conn.Close(); err != nil {
		t.Fatalf("close %s database: %v", container, err)
	}

	edited, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read the edited database: %v", err)
	}

	mustNodeShell(t, ctx, container, "rm -f /data/ella.db-wal /data/ella.db-shm")

	if err := writeNodeDB(ctx, container, edited); err != nil {
		t.Fatal(err)
	}
}

func writeNodeDB(ctx context.Context, container string, data []byte) error {
	dc, err := NewDockerClient()
	if err != nil {
		return err
	}

	defer func() { _ = dc.Close() }()

	return dc.CopyBytesToContainer(ctx, container, data, "/data/ella.db", 0o600)
}

func readNodeDatabase(t *testing.T, ctx context.Context, container string, read func(*sql.DB) error) {
	t.Helper()

	dir := t.TempDir()

	if err := copyNodeData(ctx, container, dir); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, filepath.Base(encryptionDataDir), "ella.db")

	conn, err := sql.Open("sqlite3", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open %s database: %v", container, err)
	}

	defer func() { _ = conn.Close() }()

	if err := read(conn); err != nil {
		t.Fatalf("read %s database: %v", container, err)
	}
}

func plaintextSubscriberKeys(t *testing.T, ctx context.Context, container string) int {
	t.Helper()

	var n int

	readNodeDatabase(t, ctx, container, func(conn *sql.DB) error {
		return conn.QueryRowContext(ctx, "SELECT count(*) FROM subscribers WHERE typeof(permanentKey) != 'blob'").Scan(&n)
	})

	return n
}
