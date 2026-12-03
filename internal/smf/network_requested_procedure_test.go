// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package smf_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/smf"
	"github.com/ellanetworks/core/nas/fgs"
)

const procedureTimerInterval = 20 * time.Millisecond

func buildPDUSessionModificationComplete(pduSessionID, pti uint8) []byte {
	return []byte{uint8(fgs.EPD5GSM), pduSessionID, pti, uint8(fgs.MsgPDUSessionModificationComplete)}
}

func buildPDUSessionModificationCommandReject(pduSessionID, pti uint8) []byte {
	return []byte{uint8(fgs.EPD5GSM), pduSessionID, pti, uint8(fgs.MsgPDUSessionModificationCmdReject), uint8(fgs.GSMCauseRequestRejectedUnspecified)}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}

		time.Sleep(2 * time.Millisecond)
	}

	t.Fatalf("timed out waiting for %s", what)
}

// waitForT3592Abort waits until the T3592 abort of a network-requested release
// (TS 24.501 §6.3.3 abnormal case a) has finished tearing the session down. The
// abort runs on the timer goroutine and takes the session out of the pool before
// the rest of the teardown (release accounting, PCF and HPLMN cleanup) and before
// it tells the AMF the SM context is gone, so the pool alone is not a completion
// signal. The AMF notification is the procedure's last observable effect.
func waitForT3592Abort(t *testing.T, s *smf.SMF, amfCb *fakeAMF, ref string) {
	t.Helper()

	waitFor(t, "AMF notified of the local release after T3592 expiry", func() bool {
		return slices.ContainsFunc(amfCb.dropped(), func(c droppedCall) bool { return c.ref == ref })
	})

	if s.GetSession(ref) != nil {
		t.Fatal("session still pooled after the AMF was notified of its release")
	}
}

func reconcileAmbrChange(t *testing.T, s *smf.SMF, pcf *fakePCF, ref string) {
	t.Helper()

	err := reconcileWithPolicy(context.Background(), s, pcf, ref, &policyChange{
		SessionAmbrUplink:   "500 Mbps",
		SessionAmbrDownlink: "600 Mbps",
		Var5qi:              9,
		Arp:                 1,
	})
	if err != nil {
		t.Fatalf("ReconcileSession failed: %v", err)
	}
}

func releaseCallCount(amfCb *fakeAMF) int {
	amfCb.mu.Lock()
	defer amfCb.mu.Unlock()

	return len(amfCb.releaseCalls)
}

func modifyCallCount(amfCb *fakeAMF) int {
	amfCb.mu.Lock()
	defer amfCb.mu.Unlock()

	return len(amfCb.modifyCalls)
}

func ptiInUse(t *testing.T, smCtx *smf.SMContext, pti uint8) bool {
	t.Helper()

	smCtx.Mutex.Lock()
	defer smCtx.Mutex.Unlock()

	return smCtx.IsPTIInUse(pti)
}

func TestReconcileSendsAnIdleSessionN1Only(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	s := newTestSMF(pcf, store, upf, amfCb)

	smCtx, ref := setupSessionWithTunnel(t, s)

	if err := s.DeactivateSmContext(context.Background(), ref, true); err != nil {
		t.Fatalf("DeactivateSmContext: %v", err)
	}

	upf.mu.Lock()
	upf.modifyCalls = nil
	upf.mu.Unlock()

	reconcileAmbrChange(t, s, pcf, ref)

	upf.mu.Lock()
	upfModifies := len(upf.modifyCalls)
	upf.mu.Unlock()

	if upfModifies != 0 {
		t.Fatalf("the UPF was updated before the UE accepted, got %d modify calls", upfModifies)
	}

	amfCb.mu.Lock()
	calls := slices.Clone(amfCb.modifyCalls)
	amfCb.mu.Unlock()

	if len(calls) != 1 || calls[0].n2Msg != nil {
		t.Fatalf("modify calls = %d, want one N1-only command for a session with no user plane", len(calls))
	}

	smCtx.Mutex.Lock()
	dl := smCtx.PolicyData.Ambr.Downlink
	smCtx.Mutex.Unlock()

	if dl != models.MustParseBitRate("200 Mbps") {
		t.Fatalf("the policy was committed before the UE accepted, got %q", dl)
	}
}

// TestReconcileSkippedWhileProcedureInFlight verifies that a reconcile arriving
// while a network-requested modification is outstanding (T3591 running) is skipped
// rather than re-sending the command and resetting the counter (item 8; mirrors the
// MME guarding on Modifying/Deactivating).
func TestReconcileSkippedWhileProcedureInFlight(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	s := newTestSMF(pcf, store, upf, amfCb) // default (long) T3591: it will not fire during the test

	_, ref := setupSessionWithTunnel(t, s)

	reconcileAmbrChange(t, s, pcf, ref)

	if got := modifyCallCount(amfCb); got != 1 {
		t.Fatalf("expected 1 modify call, got %d", got)
	}

	reconcileAmbrChange(t, s, pcf, ref)

	if got := modifyCallCount(amfCb); got != 1 {
		t.Fatalf("a reconcile during an in-flight modification must be skipped, got %d modify calls", got)
	}
}

// TestModificationRejectKeepsPreviousPolicy verifies that a PDU SESSION MODIFICATION
// COMMAND REJECT discards the uncommitted policy, leaving the previous configuration
// in place (item 8; TS 24.501 §6.3.2.4, §6.3.2.5).
func TestModificationRejectKeepsPreviousPolicy(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	s := newTestSMF(pcf, store, upf, amfCb)

	smCtx, ref := setupSessionWithTunnel(t, s)

	reconcileAmbrChange(t, s, pcf, ref) // new AMBR 500/600 Mbps, held pending

	if _, err := s.UpdateSmContextN1Msg(context.Background(), ref, buildPDUSessionModificationCommandReject(smCtx.PDUSessionID, 0)); err != nil {
		t.Fatalf("modification command reject: %v", err)
	}

	smCtx.Mutex.Lock()
	dl := smCtx.PolicyData.Ambr.Downlink
	smCtx.Mutex.Unlock()

	if dl != models.MustParseBitRate("200 Mbps") {
		t.Fatalf("a rejected modification must keep the previous AMBR (200 Mbps), got %q", dl)
	}

	pcf.mu.Lock()
	failures := pcf.failures
	pcf.mu.Unlock()

	if len(failures) != 1 || failures[0] != ref {
		t.Fatalf("enforcement failures reported = %v, want [%s]", failures, ref)
	}
}

// TestT3592RetransmitsThenReleasesLocally verifies that an unacknowledged release
// command is retransmitted on each of the first four T3592 expiries and that the
// session is released locally on the fifth (TS 24.501 §6.3.3 abnormal case a).
func TestT3592RetransmitsThenReleasesLocally(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	s := newTestSMF(pcf, store, upf, amfCb, smf.WithT3592(procedureTimerInterval))

	smCtx, ref := setupSessionWithTunnel(t, s)

	if _, err := s.UpdateSmContextN1Msg(context.Background(), ref, buildPDUSessionReleaseRequest(smCtx.PDUSessionID, 5)); err != nil {
		t.Fatalf("UpdateSmContextN1Msg failed: %v", err)
	}

	waitForT3592Abort(t, s, amfCb, ref)

	if got := releaseCallCount(amfCb); got != 5 {
		t.Errorf("ReleaseSession calls = %d, want 5 (1 initial + 4 retransmissions)", got)
	}

	if calls := amfCb.dropped(); len(calls) != 1 || calls[0].ref != ref || calls[0].pduSessionID != smCtx.PDUSessionID {
		t.Errorf("AMF release notifications = %+v, want one for %s", calls, ref)
	}

	// The user plane, held through the release window, is torn down on the T3592
	// abort (item 8).
	store.mu.Lock()
	releasedIPs := len(store.releasedIPs)
	store.mu.Unlock()

	if releasedIPs == 0 {
		t.Error("expected IP released on T3592 abort")
	}

	upf.mu.Lock()
	deleteCalls := len(upf.deleteCalls)
	upf.mu.Unlock()

	if deleteCalls == 0 {
		t.Error("expected PFCP session deleted on T3592 abort")
	}
}

// TestDeactivateDoesNotAbandonRelease verifies that a UE going idle
// (DeactivateSmContext) while a network-requested release is outstanding does not
// stop T3592: the release is delivered by paging (the retransmission) and the
// session is still torn down on abort, not leaked (TS 24.501 §6.3.3.5).
func TestDeactivateDoesNotAbandonRelease(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	s := newTestSMF(pcf, store, upf, amfCb, smf.WithT3592(procedureTimerInterval))

	smCtx, ref := setupSessionWithTunnel(t, s)

	if _, err := s.UpdateSmContextN1Msg(context.Background(), ref, buildPDUSessionReleaseRequest(smCtx.PDUSessionID, 5)); err != nil {
		t.Fatalf("release request: %v", err)
	}

	// UE goes idle while the release command is outstanding.
	if err := s.DeactivateSmContext(context.Background(), ref, true); err != nil {
		t.Fatalf("DeactivateSmContext: %v", err)
	}

	waitFor(t, "session released on T3592 abort despite the idle transition", func() bool {
		return s.GetSession(ref) == nil
	})
}

// TestT3592StopsOnReleaseComplete verifies that the PDU Session Release Complete
// stops T3592 and removes the session with no retransmission (TS 24.501 §6.3.3.3).
func TestT3592StopsOnReleaseComplete(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	s := newTestSMF(pcf, store, upf, amfCb, smf.WithT3592(procedureTimerInterval))

	smCtx, ref := setupSessionWithTunnel(t, s)

	const pti = 5

	if _, err := s.UpdateSmContextN1Msg(context.Background(), ref, buildPDUSessionReleaseRequest(smCtx.PDUSessionID, pti)); err != nil {
		t.Fatalf("release request: %v", err)
	}

	if _, err := s.UpdateSmContextN1Msg(context.Background(), ref, buildPDUSessionReleaseComplete(smCtx.PDUSessionID, pti)); err != nil {
		t.Fatalf("release complete: %v", err)
	}

	if err := s.UpdateSmContextN2InfoPduResRelRsp(context.Background(), ref); err != nil {
		t.Fatalf("N2 release response: %v", err)
	}

	if s.GetSession(ref) != nil {
		t.Fatal("expected session removed once both legs have answered")
	}

	time.Sleep(5 * procedureTimerInterval)

	if got := releaseCallCount(amfCb); got != 1 {
		t.Errorf("ReleaseSession calls = %d, want 1 (no retransmission after Release Complete)", got)
	}
}

// TestT3591RetransmitsThenAborts verifies that an unacknowledged modification
// command is retransmitted on each of the first four T3591 expiries and that the
// procedure is aborted on the fifth, leaving the session active (TS 24.501
// §6.3.2.5).
func TestT3591RetransmitsThenAborts(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	s := newTestSMF(pcf, store, upf, amfCb, smf.WithT3591(procedureTimerInterval))

	_, ref := setupSessionWithTunnel(t, s)

	reconcileAmbrChange(t, s, pcf, ref)

	waitFor(t, "T3591 abort clearing the PTI", func() bool {
		sc := s.GetSession(ref)
		return sc != nil && !ptiInUse(t, sc, 0)
	})

	if got := modifyCallCount(amfCb); got != 5 {
		t.Errorf("ModifyN1N2 calls = %d, want 5 (1 initial + 4 retransmissions)", got)
	}

	if s.GetSession(ref) == nil {
		t.Fatal("expected session to remain active after modification abort")
	}
}

// TestT3591StopsOnModificationComplete verifies that the PDU Session Modification
// Complete stops T3591 with no retransmission (TS 24.501 §6.3.2.3).
func TestT3591StopsOnModificationComplete(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	s := newTestSMF(pcf, store, upf, amfCb, smf.WithT3591(procedureTimerInterval))

	smCtx, ref := setupSessionWithTunnel(t, s)

	reconcileAmbrChange(t, s, pcf, ref)

	// A network-requested modification carries PTI 0 (TS 24.501 §7.3.1).
	if _, err := s.UpdateSmContextN1Msg(context.Background(), ref, buildPDUSessionModificationComplete(smCtx.PDUSessionID, 0)); err != nil {
		t.Fatalf("modification complete: %v", err)
	}

	time.Sleep(5 * procedureTimerInterval)

	if got := modifyCallCount(amfCb); got != 1 {
		t.Errorf("ModifyN1N2 calls = %d, want 1 (no retransmission after Modification Complete)", got)
	}

	if s.GetSession(ref) == nil {
		t.Fatal("expected session to remain active after modification complete")
	}

	if ptiInUse(t, smCtx, 0) {
		t.Error("expected PTI 0 cleared after Modification Complete")
	}
}

func TestReleaseRequestIgnoredDuringRelease(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	s := newTestSMF(pcf, store, upf, amfCb, smf.WithT3592(time.Hour))

	smCtx, ref := setupSessionWithTunnel(t, s)

	const firstPTI, secondPTI = 5, 6

	if _, err := s.UpdateSmContextN1Msg(context.Background(), ref, buildPDUSessionReleaseRequest(smCtx.PDUSessionID, firstPTI)); err != nil {
		t.Fatalf("first release request: %v", err)
	}

	rsp, err := s.UpdateSmContextN1Msg(context.Background(), ref, buildPDUSessionReleaseRequest(smCtx.PDUSessionID, secondPTI))
	if err != nil {
		t.Fatalf("second release request: %v", err)
	}

	if rsp != nil && rsp.N1Msg != nil {
		t.Errorf("the colliding request must be ignored, got a 5GSM answer % x", rsp.N1Msg)
	}

	if got := releaseCallCount(amfCb); got != 1 {
		t.Errorf("ReleaseSession calls = %d, want 1 (TS 24.501 §6.3.3.5 c): the colliding request sends no second command)", got)
	}

	if ptiInUse(t, smCtx, secondPTI) {
		t.Error("an ignored request starts no procedure, so its PTI stays free")
	}

	if !ptiInUse(t, smCtx, firstPTI) {
		t.Error("the outstanding release keeps its PTI in use")
	}

	if s.GetSession(ref) == nil {
		t.Error("the outstanding release must proceed, not be restarted or abandoned")
	}
}

func TestCollidingReleaseRequestDoesNotResetT3592(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	s := newTestSMF(pcf, store, upf, amfCb, smf.WithT3592(procedureTimerInterval))

	smCtx, ref := setupSessionWithTunnel(t, s)

	if _, err := s.UpdateSmContextN1Msg(context.Background(), ref, buildPDUSessionReleaseRequest(smCtx.PDUSessionID, 5)); err != nil {
		t.Fatalf("first release request: %v", err)
	}

	if _, err := s.UpdateSmContextN1Msg(context.Background(), ref, buildPDUSessionReleaseRequest(smCtx.PDUSessionID, 6)); err != nil {
		t.Fatalf("second release request: %v", err)
	}

	waitForT3592Abort(t, s, amfCb, ref)

	if got := releaseCallCount(amfCb); got != 5 {
		t.Errorf("ReleaseSession calls = %d, want 5 (1 initial + 4 retransmissions); the colliding request must not restart the budget", got)
	}
}
