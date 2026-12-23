// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/ellanetworks/core/integration/suites"
)

func TestIntegrationEncryptionRestorePreEncryptionBackup(t *testing.T) {
	suites.Require(t, suites.EncryptUpgrade)

	beginHATest(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	if err := ensurePreEncryptionImages(ctx, t); err != nil {
		t.Fatalf("pre-encryption images unavailable: %v", err)
	}

	dc := newStandaloneUpgradeDocker(t, ctx)

	node, _ := startStandaloneOnImage(t, ctx, dc, preEncryptionImage)
	token := node.GetToken()

	secrets := newEncryptionSecrets(t, "001019756370001")
	createSecretSubscriber(t, ctx, node, secrets.imsi, secrets.key, secrets.opc)

	backup := backUp(t, ctx, node, "release.tar.gz")

	if hits := hitNames(backupSecretHits(t, backup, secrets.needles())); !hits["Ki"] || !hits["OPc"] {
		t.Fatalf("the release backup does not hold the Ki and OPc in plaintext (%v): the test would prove nothing", hits)
	}

	later := newEncryptionSecrets(t, "001019756370002")
	createSecretSubscriber(t, ctx, node, later.imsi, later.key, later.opc)

	swapNodeImage(t, ctx, dc, 1, rollingTargetImage)

	if err := waitForNodeReady(ctx, node); err != nil {
		t.Fatalf("node not ready on the target image: %v", err)
	}

	container := nodeContainer(t, ctx, dc, haRollingComposeDir, 1)

	waitForEncryptionCheck(t, ctx, 1, true, 2*time.Minute)
	waitForPlaintextGone(t, ctx, []string{container}, secrets.needles(), "after the migration", 3*time.Minute)

	restoreBackup(t, ctx, node, backup)
	node.SetToken(token)

	assertCredentials(t, ctx, node, secrets.imsi, secrets.key, secrets.opc, "after restoring the release backup")
	assertSubscriberAbsent(t, ctx, node, later.imsi, "after restoring the release backup")

	waitForPlaintextGone(t, ctx, []string{container}, secrets.needles(), "after restoring the release backup", 3*time.Minute)

	after := backUp(t, ctx, node, "after-restore.tar.gz")
	if hits := backupSecretHits(t, after, secrets.needles()); len(hits) > 0 {
		t.Fatalf("a backup of the restored node holds plaintext secrets: %+v", hits)
	}

	restartStandalone(t, ctx, dc, node)
	waitForEncryptionCheck(t, ctx, 1, true, 2*time.Minute)
	assertCredentials(t, ctx, node, secrets.imsi, secrets.key, secrets.opc, "after a restart")
}
