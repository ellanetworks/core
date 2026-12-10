// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestUPFEnrollmentReplicatesAcrossCores(t *testing.T) {
	vc := newVerifyCluster(t)
	d := vc.leader()
	ctx := t.Context()
	digest := bytes.Repeat([]byte{42}, 32)
	key := strings.Repeat("f", 64)

	for i, node := range vc.dbs {
		id := node.RaftID()
		if err := d.UpsertClusterMember(ctx, &ClusterMember{NodeID: id}); err != nil {
			t.Fatal(err)
		}

		if err := d.PublishUPFController(ctx, id, strings.Repeat(string(rune('a'+i)), 64)); err != nil {
			t.Fatal(err)
		}
	}

	if err := d.CreateUPFInvitation(ctx, "shared", digest, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	issuer := d
	if err := issuer.raftManager.LeadershipTransfer(); err != nil {
		t.Fatal(err)
	}

	d = vc.leader()
	if d == issuer {
		t.Fatal("expected a different core to redeem")
	}

	if err := d.RedeemUPFInvitation(ctx, "shared", key, "192.0.2.10:9443", digest); err != nil {
		t.Fatal(err)
	}

	if err := vc.tc.WaitForConvergence(d.RaftAppliedIndex(), 10*time.Second); err != nil {
		t.Fatal(err)
	}

	for _, node := range vc.dbs {
		ok, err := node.UPFKeyEnrolled(ctx, "shared", key)
		if err != nil || !ok {
			t.Fatalf("node %s enrollment: %v %v", node.RaftID(), ok, err)
		}

		if enrolled, err := node.EnrolledUPFs(ctx); err != nil || !slices.Equal(enrolled, []EnrolledUPF{{Name: "shared", Fingerprint: key, Address: "192.0.2.10:9443"}}) {
			t.Fatalf("node %s enrolled workers: %v %v", node.RaftID(), enrolled, err)
		}

		ver, pins, err := node.UPFControllerPins(ctx)
		if err != nil || ver == 0 || len(pins) != 3 {
			t.Fatalf("node %s controller directory: %v %v", node.RaftID(), pins, err)
		}
	}

	if err := d.RedeemUPFInvitation(ctx, "shared", strings.Repeat("1", 64), "192.0.2.11:9443", digest); !errors.Is(err, ErrUPFInvitationInvalid) {
		t.Fatalf("replay: %v", err)
	}

	if err := d.SetUPFAddress(ctx, "shared", strings.Repeat("e", 64), "192.0.2.99:9443"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another key moved the worker: %v", err)
	}

	if err := d.SetUPFAddress(ctx, "shared", key, "[2001:db8::10]:9443"); err != nil {
		t.Fatal(err)
	}

	for _, action := range []string{"drain", "disable-flows"} {
		if err := d.SetSharedUPF(ctx, "shared", action); err != nil {
			t.Fatal(err)
		}
	}

	if err := vc.tc.WaitForConvergence(d.RaftAppliedIndex(), 10*time.Second); err != nil {
		t.Fatal(err)
	}

	for _, node := range vc.dbs {
		drain, flows, err := node.SharedUPFSettings(ctx, "shared", key)
		if err != nil || !drain || flows {
			t.Fatalf("shared settings: drain=%v flows=%v err=%v", drain, flows, err)
		}

		if enrolled, err := node.EnrolledUPFs(ctx); err != nil || len(enrolled) != 1 || enrolled[0].Address != "[2001:db8::10]:9443" {
			t.Fatalf("node %s moved worker: %v %v", node.RaftID(), enrolled, err)
		}
	}

	if err := d.SetSharedUPF(ctx, "shared", "revoke"); err != nil {
		t.Fatal(err)
	}

	if err := d.DeleteClusterMember(ctx, vc.dbs[0].RaftID()); err != nil {
		t.Fatal(err)
	}

	if err := vc.tc.WaitForConvergence(d.RaftAppliedIndex(), 10*time.Second); err != nil {
		t.Fatal(err)
	}

	for _, node := range vc.dbs {
		_, pins, err := node.UPFControllerPins(ctx)
		if err != nil || len(pins) != 2 || slices.Contains(pins, strings.Repeat("a", 64)) {
			t.Fatalf("removed member still trusted: %v %v", pins, err)
		}

		if ok, err := node.UPFKeyEnrolled(ctx, "shared", key); ok || err != nil {
			t.Fatalf("revoked worker still trusted: %v %v", ok, err)
		}

		if enrolled, err := node.EnrolledUPFs(ctx); err != nil || len(enrolled) != 0 {
			t.Fatalf("revoked worker still listed: %v %v", enrolled, err)
		}
	}
}
