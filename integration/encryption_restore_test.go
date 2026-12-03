// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/integration/suites"
)

const backupKeyPath = "/data/encryption-backup.key"

func startEncryptionStandalone(t *testing.T, ctx context.Context, dc *DockerClient) (*client.Client, string) {
	t.Helper()

	if err := writeStandaloneNodeConfig(encryptionComposeDir); err != nil {
		t.Fatalf("write standalone config: %v", err)
	}

	if err := dc.ComposeUpServicesWithFile(ctx, encryptionComposeDir, ComposeFile(), nodeService(1)); err != nil {
		t.Fatalf("start the standalone node: %v", err)
	}

	c, err := newInsecureClient(APIAddressForCluster(1))
	if err != nil {
		t.Fatalf("client: %v", err)
	}

	token, err := initializeAndGetAdminToken(ctx, c)
	if err != nil {
		t.Fatalf("initialize the standalone node: %v", err)
	}

	c.SetToken(token)

	return c, nodeContainer(t, ctx, dc, encryptionComposeDir, 1)
}

func restartStandaloneNode(t *testing.T, ctx context.Context, dc *DockerClient, c *client.Client) {
	t.Helper()

	restartNode(t, ctx, dc, encryptionComposeDir, 1)

	if err := waitForNodeReady(ctx, c); err != nil {
		t.Fatalf("the standalone node did not come back: %v", err)
	}

	waitForEncryptionCheck(t, ctx, 1, true, 2*time.Minute)
}

func backUp(t *testing.T, ctx context.Context, c *client.Client, name string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)

	if err := c.CreateBackup(ctx, &client.CreateBackupParams{Path: path}); err != nil {
		t.Fatalf("back up: %v", err)
	}

	return path
}

func restoreBackup(t *testing.T, ctx context.Context, c *client.Client, path string) {
	t.Helper()

	if err := c.RestoreBackup(ctx, &client.RestoreBackupParams{Path: path}); err != nil {
		t.Fatalf("restore %s: %v", filepath.Base(path), err)
	}

	if err := waitForNodeReady(ctx, c); err != nil {
		t.Fatalf("node not ready after the restore: %v", err)
	}
}

func assertRestoreRefused(t *testing.T, ctx context.Context, c *client.Client, path string) {
	t.Helper()

	err := c.RestoreBackup(ctx, &client.RestoreBackupParams{Path: path})
	if err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("restoring %s without its key returned %v, want 409", filepath.Base(path), err)
	}

	HALogf(t, "restore refused without the backup's key: %v", err)
}

func restoreUnderAnotherKey(t *testing.T, ctx context.Context, dc *DockerClient, c *client.Client, container string, backupKey []byte, backup string) {
	t.Helper()

	writeNodeFile(t, ctx, dc, container, "/data/backup.key", backupKey)
	mustNodeShell(t, ctx, container, "install -m 0600 /data/backup.key "+backupKeyPath+" && rm /data/backup.key")
	setNodeEncryptionConfig(t, 1, previousKeyFileBlock(backupKeyPath))
	restartStandaloneNode(t, ctx, dc, c)

	restoreBackup(t, ctx, c, backup)

	setNodeEncryptionConfig(t, 1, "")
	restartStandaloneNode(t, ctx, dc, c)
	mustNodeShell(t, ctx, container, "rm "+backupKeyPath)
}

func assertSubscriberAbsent(t *testing.T, ctx context.Context, c *client.Client, imsi, when string) {
	t.Helper()

	if _, err := c.GetSubscriber(ctx, &client.GetSubscriberOptions{ID: imsi}); err == nil {
		t.Fatalf("subscriber %s is present %s", imsi, when)
	}
}

func TestIntegrationEncryptionRestore(t *testing.T) {
	suites.Require(t, suites.HAEncryption)

	beginHATest(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	dc, err := NewDockerClient()
	if err != nil {
		t.Fatalf("docker client: %v", err)
	}

	t.Cleanup(func() { _ = dc.Close() })

	dc.ComposeCleanup(ctx)

	t.Cleanup(func() {
		captureClusterLogs(t, dc, encryptionComposeDir, haNodeServices[:1], false)
		dc.ComposeDownWithFile(context.Background(), encryptionComposeDir, ComposeFile())
	})

	HALog(t, "=== restore on the same instance ===")

	node, container := startEncryptionStandalone(t, ctx, dc)

	first := newEncryptionSecrets(t, "001019756350001")
	createSecretSubscriber(t, ctx, node, first.imsi, first.key, first.opc)

	keyA := mustReadNodeFile(t, ctx, container, encryptionKeyPath)
	backupA := backUp(t, ctx, node, "instance-a.tar.gz")

	if hits := backupSecretHits(t, backupA, first.needles()); len(hits) > 0 {
		t.Fatalf("the backup holds secrets in plaintext: %+v", hits)
	}

	tokenA := node.GetToken()

	later := newEncryptionSecrets(t, "001019756350002")
	createSecretSubscriber(t, ctx, node, later.imsi, later.key, later.opc)

	if err := node.DeleteSubscriber(ctx, &client.DeleteSubscriberOptions{ID: first.imsi}); err != nil {
		t.Fatalf("delete subscriber: %v", err)
	}

	restoreBackup(t, ctx, node, backupA)
	assertCredentials(t, ctx, node, first.imsi, first.key, first.opc, "after restoring on the same instance")
	assertSubscriberAbsent(t, ctx, node, later.imsi, "after restoring on the same instance")

	HALog(t, "=== restore on another instance, with the backup's key as the previous key ===")

	dc.ComposeDownWithFile(ctx, encryptionComposeDir, ComposeFile())

	node, container = startEncryptionStandalone(t, ctx, dc)

	keyB := mustReadNodeFile(t, ctx, container, encryptionKeyPath)
	if bytes.Equal(keyA, keyB) {
		t.Fatal("the second instance holds the first instance's key")
	}

	assertRestoreRefused(t, ctx, node, backupA)

	restoreUnderAnotherKey(t, ctx, dc, node, container, keyA, backupA)
	node.SetToken(tokenA)

	waitForAudit(t, ctx, []*client.Client{node}, "restore_foreign_backup", 1, time.Minute)

	assertCredentials(t, ctx, node, first.imsi, first.key, first.opc, "after restoring another instance's backup")

	if !bytes.Equal(mustReadNodeFile(t, ctx, container, encryptionKeyPath), keyB) {
		t.Fatal("the restore changed the instance's key file")
	}

	HALog(t, "=== restore a backup taken before a key change ===")

	backupB := backUp(t, ctx, node, "before-key-change.tar.gz")
	keyC := newFileKey(t)

	writeNodeFile(t, ctx, dc, container, "/data/encryption-new.key", keyC)
	mustNodeShell(t, ctx, container, "mv /data/encryption.key /data/encryption-previous.key && "+
		"install -m 0600 /data/encryption-new.key /data/encryption.key && rm /data/encryption-new.key")
	setNodeEncryptionConfig(t, 1, previousKeyFileBlock("/data/encryption-previous.key"))
	restartStandaloneNode(t, ctx, dc, node)
	waitForAudit(t, ctx, []*client.Client{node}, "retire_cluster_key", 1, 2*time.Minute)

	setNodeEncryptionConfig(t, 1, "")
	restartStandaloneNode(t, ctx, dc, node)

	if !bytes.Equal(mustReadNodeFile(t, ctx, container, "/data/encryption-previous.key"), keyB) {
		t.Fatal("encryption-previous.key is not the key before the change")
	}

	mustNodeShell(t, ctx, container, "rm /data/encryption-previous.key")

	afterChange := newEncryptionSecrets(t, "001019756350003")
	createSecretSubscriber(t, ctx, node, afterChange.imsi, afterChange.key, afterChange.opc)

	assertRestoreRefused(t, ctx, node, backupB)

	restoreUnderAnotherKey(t, ctx, dc, node, container, keyB, backupB)

	assertCredentials(t, ctx, node, first.imsi, first.key, first.opc, "after restoring a backup taken before the key change")
	assertSubscriberAbsent(t, ctx, node, afterChange.imsi, "after restoring a backup taken before the key change")

	if !bytes.Equal(mustReadNodeFile(t, ctx, container, encryptionKeyPath), keyC) {
		t.Fatal("the restore changed the instance's key file")
	}

	if hits := nodeSecretHits(t, ctx, container, first.needles()); len(hits) > 0 {
		t.Fatalf("the restored node stores secrets in plaintext: %+v", hits)
	}
}
