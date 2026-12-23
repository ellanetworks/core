// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package engine

import (
	"context"
	"net/netip"
	"sync"
	"testing"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/upf/ebpf"
)

func filterIndex(eng *SessionEngine, policyID string, direction models.Direction) uint32 {
	eng.filterMu.RLock()
	defer eng.filterMu.RUnlock()

	return eng.resolveFilterIndexLocked(policyID, direction)
}

func newTestEngine() *SessionEngine {
	return &SessionEngine{
		sessions:          make(map[uint64]*Session),
		policyToSEIDs:     make(map[string]map[uint64]struct{}),
		SdfIndexAllocator: NewSdfIndexAllocator(ebpf.MaxSdfFilters),
		filtersByKey:      make(map[string]uint32),
	}
}

func addSessionWithPDRs(t *testing.T, eng *SessionEngine, seid uint64, policyID string) *Session {
	t.Helper()

	sess := NewSession(seid)
	sess.SetPolicyID(policyID)

	sess.PutPDR(1, SPDRInfo{
		PdrID: 1,
		TeID:  uint32(seid),
		PdrInfo: ebpf.PdrInfo{
			SEID:           seid,
			PdrID:          1,
			FilterMapIndex: ebpf.NoFilterIndex,
		},
	})

	sess.PutPDR(2, SPDRInfo{
		PdrID: 2,
		UEIP:  netip.MustParseAddr("10.0.0.1"),
		PdrInfo: ebpf.PdrInfo{
			SEID:           seid,
			PdrID:          2,
			FilterMapIndex: ebpf.NoFilterIndex,
		},
	})

	eng.mu.Lock()
	eng.sessions[seid] = sess
	eng.registerPolicy(policyID, seid)
	eng.mu.Unlock()

	return sess
}

func TestUpdateFilters_NewRulesPropagatesToPDRs(t *testing.T) {
	eng := newTestEngine()
	sess := addSessionWithPDRs(t, eng, 100, "42")

	err := eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, []models.FilterRule{
		{Protocol: 6, PortLow: 80, PortHigh: 80, Action: models.Allow},
	})
	if err != nil {
		t.Fatalf("UpdateFilters uplink: %v", err)
	}

	uplinkPDR := sess.GetPDR(1)
	if uplinkPDR.PdrInfo.FilterMapIndex == ebpf.NoFilterIndex {
		t.Error("uplink PDR FilterMapIndex was not updated")
	}

	downlinkPDR := sess.GetPDR(2)
	if downlinkPDR.PdrInfo.FilterMapIndex != ebpf.NoFilterIndex {
		t.Errorf("downlink PDR FilterMapIndex was changed unexpectedly: got %d", downlinkPDR.PdrInfo.FilterMapIndex)
	}

	err = eng.UpdateFilters(context.Background(), "42", models.DirectionDownlink, []models.FilterRule{
		{Protocol: 6, PortLow: 443, PortHigh: 443, Action: models.Allow},
	})
	if err != nil {
		t.Fatalf("UpdateFilters downlink: %v", err)
	}

	downlinkPDR = sess.GetPDR(2)
	if downlinkPDR.PdrInfo.FilterMapIndex == ebpf.NoFilterIndex {
		t.Error("downlink PDR FilterMapIndex was not updated")
	}
}

func TestUpdateFilters_InPlaceUpdateKeepsSameSlot(t *testing.T) {
	eng := newTestEngine()

	err := eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, []models.FilterRule{
		{Protocol: 6, PortLow: 80, PortHigh: 80, Action: models.Allow},
	})
	if err != nil {
		t.Fatalf("initial UpdateFilters: %v", err)
	}

	idx := filterIndex(eng, "42", models.DirectionUplink)
	if idx == ebpf.NoFilterIndex {
		t.Fatal("filter index not found after initial UpdateFilters")
	}

	sess := addSessionWithPDRs(t, eng, 200, "42")

	spdr := sess.GetPDR(1)
	spdr.PdrInfo.FilterMapIndex = idx
	sess.PutPDR(1, spdr)

	err = eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, []models.FilterRule{
		{Protocol: 17, PortLow: 53, PortHigh: 53, Action: models.Deny},
	})
	if err != nil {
		t.Fatalf("second UpdateFilters: %v", err)
	}

	uplinkPDR := sess.GetPDR(1)
	if uplinkPDR.PdrInfo.FilterMapIndex != idx {
		t.Errorf("filter index changed unexpectedly: got %d, want %d", uplinkPDR.PdrInfo.FilterMapIndex, idx)
	}

	if filterIndex(eng, "42", models.DirectionUplink) != idx {
		t.Error("resolveFilterIndex returned different index after in-place update")
	}
}

func TestUpdateFilters_MultipleSessionsSamePolicy(t *testing.T) {
	eng := newTestEngine()

	for _, seid := range []uint64{300, 301} {
		addSessionWithPDRs(t, eng, seid, "10")
	}

	err := eng.UpdateFilters(context.Background(), "10", models.DirectionUplink, []models.FilterRule{
		{Protocol: 6, PortLow: 80, PortHigh: 80, Action: models.Allow},
	})
	if err != nil {
		t.Fatalf("UpdateFilters: %v", err)
	}

	for _, seid := range []uint64{300, 301} {
		sess := eng.GetSession(seid)
		pdr := sess.GetPDR(1)

		if pdr.PdrInfo.FilterMapIndex == ebpf.NoFilterIndex {
			t.Errorf("session %d: uplink PDR FilterMapIndex was not updated", seid)
		}
	}
}

func TestUpdateFilters_EmptyRulesClearsFilter(t *testing.T) {
	eng := newTestEngine()
	sess := addSessionWithPDRs(t, eng, 500, "42")

	err := eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, []models.FilterRule{
		{Protocol: 6, PortLow: 80, PortHigh: 80, Action: models.Deny},
	})
	if err != nil {
		t.Fatalf("UpdateFilters with rules: %v", err)
	}

	pdr := sess.GetPDR(1)
	if pdr.PdrInfo.FilterMapIndex == ebpf.NoFilterIndex {
		t.Fatal("expected filter index to be set after UpdateFilters")
	}

	err = eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, nil)
	if err != nil {
		t.Fatalf("UpdateFilters with empty rules: %v", err)
	}

	pdr = sess.GetPDR(1)
	if pdr.PdrInfo.FilterMapIndex != ebpf.NoFilterIndex {
		t.Errorf("expected FilterMapIndex to be reset to NoFilterIndex, got %d", pdr.PdrInfo.FilterMapIndex)
	}

	if filterIndex(eng, "42", models.DirectionUplink) != ebpf.NoFilterIndex {
		t.Error("expected resolveFilterIndex to return NoFilterIndex after clearing")
	}
}

func TestUpdateFilters_EmptyRulesWhenNoSlotIsNoop(t *testing.T) {
	eng := newTestEngine()
	addSessionWithPDRs(t, eng, 600, "42")

	err := eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, nil)
	if err != nil {
		t.Fatalf("UpdateFilters with empty rules (no existing slot): %v", err)
	}

	sess := eng.GetSession(600)
	pdr := sess.GetPDR(1)

	if pdr.PdrInfo.FilterMapIndex != ebpf.NoFilterIndex {
		t.Errorf("expected FilterMapIndex to remain NoFilterIndex, got %d", pdr.PdrInfo.FilterMapIndex)
	}
}

func TestUpdateFilters_ClearThenReaddAllocatesNewSlot(t *testing.T) {
	eng := newTestEngine()
	sess := addSessionWithPDRs(t, eng, 700, "42")

	err := eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, []models.FilterRule{
		{Protocol: 6, PortLow: 80, PortHigh: 80, Action: models.Allow},
	})
	if err != nil {
		t.Fatalf("initial UpdateFilters: %v", err)
	}

	firstIdx := filterIndex(eng, "42", models.DirectionUplink)

	err = eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, nil)
	if err != nil {
		t.Fatalf("clear UpdateFilters: %v", err)
	}

	err = eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, []models.FilterRule{
		{Protocol: 17, PortLow: 53, PortHigh: 53, Action: models.Deny},
	})
	if err != nil {
		t.Fatalf("re-add UpdateFilters: %v", err)
	}

	newIdx := filterIndex(eng, "42", models.DirectionUplink)
	if newIdx == ebpf.NoFilterIndex {
		t.Fatal("expected a valid filter index after re-adding rules")
	}

	pdr := sess.GetPDR(1)
	if pdr.PdrInfo.FilterMapIndex != newIdx {
		t.Errorf("PDR FilterMapIndex = %d, want %d", pdr.PdrInfo.FilterMapIndex, newIdx)
	}

	_ = firstIdx
}

func TestUpdateFilters_OnlyAffectsMatchingDirection(t *testing.T) {
	eng := newTestEngine()
	sess := addSessionWithPDRs(t, eng, 800, "42")

	err := eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, []models.FilterRule{
		{Protocol: 6, PortLow: 80, PortHigh: 80, Action: models.Deny},
	})
	if err != nil {
		t.Fatalf("UpdateFilters uplink: %v", err)
	}

	err = eng.UpdateFilters(context.Background(), "42", models.DirectionDownlink, []models.FilterRule{
		{Protocol: 6, PortLow: 443, PortHigh: 443, Action: models.Deny},
	})
	if err != nil {
		t.Fatalf("UpdateFilters downlink: %v", err)
	}

	uplinkIdx := sess.GetPDR(1).PdrInfo.FilterMapIndex
	downlinkIdx := sess.GetPDR(2).PdrInfo.FilterMapIndex

	if uplinkIdx == ebpf.NoFilterIndex || downlinkIdx == ebpf.NoFilterIndex {
		t.Fatal("both directions should have filter indices")
	}

	err = eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, nil)
	if err != nil {
		t.Fatalf("clear uplink: %v", err)
	}

	if sess.GetPDR(1).PdrInfo.FilterMapIndex != ebpf.NoFilterIndex {
		t.Error("uplink PDR should have been cleared")
	}

	if sess.GetPDR(2).PdrInfo.FilterMapIndex != downlinkIdx {
		t.Error("downlink PDR should not have been affected")
	}
}

func TestUpdateFilters_NoSessionsForPolicy(t *testing.T) {
	eng := newTestEngine()

	err := eng.UpdateFilters(context.Background(), "99", models.DirectionUplink, []models.FilterRule{
		{Protocol: 6, PortLow: 80, PortHigh: 80, Action: models.Allow},
	})
	if err != nil {
		t.Fatalf("UpdateFilters with no sessions: %v", err)
	}

	if filterIndex(eng, "99", models.DirectionUplink) == ebpf.NoFilterIndex {
		t.Error("expected filter index to be allocated even with no sessions")
	}
}

func TestUpdateFiltersRule_IPv6Prefix(t *testing.T) {
	rule := models.FilterRule{
		RemotePrefix: "2001:db8::/32",
		Protocol:     6,
		PortLow:      80,
		PortHigh:     80,
		Action:       models.Deny,
	}

	sdfRule := updateFiltersRule(rule)

	wantIP := [16]byte{0x20, 0x01, 0x0d, 0xb8}
	if sdfRule.RemoteIP != wantIP {
		t.Errorf("RemoteIP = %v, want %v", sdfRule.RemoteIP, wantIP)
	}

	if sdfRule.PrefixLen != 32 {
		t.Errorf("PrefixLen = %d, want 32", sdfRule.PrefixLen)
	}

	if sdfRule.Protocol != 6 {
		t.Errorf("Protocol = %d, want 6", sdfRule.Protocol)
	}

	if sdfRule.Action != ebpf.SdfActionDeny {
		t.Errorf("Action = %d, want deny", sdfRule.Action)
	}
}

func TestUpdateFiltersRule_IPv4Prefix(t *testing.T) {
	rule := models.FilterRule{
		RemotePrefix: "10.0.0.0/8",
		Protocol:     17,
		PortLow:      53,
		PortHigh:     53,
		Action:       models.Allow,
	}

	sdfRule := updateFiltersRule(rule)

	wantIP := [16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 10, 0, 0, 0}
	if sdfRule.RemoteIP != wantIP {
		t.Errorf("RemoteIP = %v, want %v", sdfRule.RemoteIP, wantIP)
	}

	if sdfRule.PrefixLen != 8 {
		t.Errorf("PrefixLen = %d, want 8", sdfRule.PrefixLen)
	}
}

func TestUpdateFiltersRule_NoPrefix(t *testing.T) {
	rule := models.FilterRule{
		Protocol: 1,
		Action:   models.Allow,
	}

	sdfRule := updateFiltersRule(rule)

	var zeroIP [16]byte
	if sdfRule.RemoteIP != zeroIP {
		t.Errorf("RemoteIP = %v, want all zeros", sdfRule.RemoteIP)
	}

	if sdfRule.PrefixLen != 0 {
		t.Errorf("PrefixLen = %d, want 0", sdfRule.PrefixLen)
	}
}

func TestDeleteSession_DeregistersFromPolicyIndex(t *testing.T) {
	eng := newTestEngine()

	sess := NewSession(400)
	sess.SetPolicyID("50")

	eng.mu.Lock()
	eng.sessions[400] = sess
	eng.registerPolicy("50", 400)
	eng.mu.Unlock()

	eng.mu.Lock()
	seids := eng.policyToSEIDs["50"]
	eng.mu.Unlock()

	if len(seids) != 1 {
		t.Fatalf("expected 1 SEID in reverse index, got %d", len(seids))
	}

	policyID := sess.PolicyID()

	eng.mu.Lock()
	delete(eng.sessions, 400)
	eng.deregisterPolicy(policyID, 400)
	eng.mu.Unlock()

	eng.mu.Lock()

	_, exists := eng.policyToSEIDs["50"]

	eng.mu.Unlock()

	if exists {
		t.Error("reverse index entry not cleaned up after session deletion")
	}
}

func TestUpdateFilters_InPlaceUpdatePropagates(t *testing.T) {
	eng := newTestEngine()
	first := addSessionWithPDRs(t, eng, 100, "42")

	if err := eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, []models.FilterRule{
		{Protocol: 6, PortLow: 80, PortHigh: 80, Action: models.Allow},
	}); err != nil {
		t.Fatalf("initial UpdateFilters: %v", err)
	}

	idx := filterIndex(eng, "42", models.DirectionUplink)
	if idx == ebpf.NoFilterIndex {
		t.Fatal("no filter index allocated")
	}

	second := addSessionWithPDRs(t, eng, 101, "42")

	if got := second.GetPDR(1).PdrInfo.FilterMapIndex; got != ebpf.NoFilterIndex {
		t.Fatalf("second session started at index %d, want none", got)
	}

	if err := eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, []models.FilterRule{
		{Protocol: 6, PortLow: 443, PortHigh: 443, Action: models.Allow},
	}); err != nil {
		t.Fatalf("in-place UpdateFilters: %v", err)
	}

	if got := filterIndex(eng, "42", models.DirectionUplink); got != idx {
		t.Errorf("slot changed on an in-place update: got %d, want %d", got, idx)
	}

	if got := second.GetPDR(1).PdrInfo.FilterMapIndex; got != idx {
		t.Errorf("session that joined after allocation: uplink PDR index = %d, want %d", got, idx)
	}

	if got := first.GetPDR(1).PdrInfo.FilterMapIndex; got != idx {
		t.Errorf("session present at allocation: uplink PDR index = %d, want %d", got, idx)
	}
}

func TestUpdateFilters_ReleasedSlotIsClearedBeforeReuse(t *testing.T) {
	eng := newTestEngine()
	sess := addSessionWithPDRs(t, eng, 100, "42")

	if err := eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, []models.FilterRule{
		{Protocol: 6, PortLow: 80, PortHigh: 80, Action: models.Deny},
	}); err != nil {
		t.Fatalf("install: %v", err)
	}

	idx := filterIndex(eng, "42", models.DirectionUplink)
	if idx == ebpf.NoFilterIndex {
		t.Fatal("no filter index allocated")
	}

	if err := eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, nil); err != nil {
		t.Fatalf("release: %v", err)
	}

	if got := sess.GetPDR(1).PdrInfo.FilterMapIndex; got != ebpf.NoFilterIndex {
		t.Fatalf("uplink PDR index after release = %d, want none", got)
	}

	other := addSessionWithPDRs(t, eng, 200, "43")

	if err := eng.UpdateFilters(context.Background(), "43", models.DirectionUplink, []models.FilterRule{
		{Protocol: 17, PortLow: 53, PortHigh: 53, Action: models.Allow},
	}); err != nil {
		t.Fatalf("install for the second policy: %v", err)
	}

	if got := filterIndex(eng, "43", models.DirectionUplink); got != idx {
		t.Logf("second policy took slot %d rather than the freed %d", got, idx)
	}

	if got := sess.GetPDR(1).PdrInfo.FilterMapIndex; got != ebpf.NoFilterIndex {
		t.Errorf("the released policy's PDR is at index %d, so it now enforces the policy that took the slot", got)
	}

	if got := other.GetPDR(1).PdrInfo.FilterMapIndex; got == ebpf.NoFilterIndex {
		t.Error("the policy that took the slot did not reach its own PDR")
	}
}

func TestUpdateFilters_ReleaseIsRepeatable(t *testing.T) {
	eng := newTestEngine()
	addSessionWithPDRs(t, eng, 100, "42")

	if err := eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, []models.FilterRule{
		{Protocol: 6, PortLow: 80, PortHigh: 80, Action: models.Allow},
	}); err != nil {
		t.Fatalf("install: %v", err)
	}

	for i := range 2 {
		if err := eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, nil); err != nil {
			t.Fatalf("release %d: %v", i, err)
		}
	}

	eng.SdfIndexAllocator.mu.Lock()
	free := len(eng.SdfIndexAllocator.free)
	eng.SdfIndexAllocator.mu.Unlock()

	if want := int(ebpf.MaxSdfFilters - 1); free != want {
		t.Errorf("free list holds %d indices after two releases, want %d", free, want)
	}
}

func TestUpdateFilters_ConcurrentAcrossPolicies(t *testing.T) {
	eng := newTestEngine()

	policies := []string{"p0", "p1", "p2", "p3"}
	for i, policyID := range policies {
		addSessionWithPDRs(t, eng, uint64(100+i), policyID)
	}

	rules := []models.FilterRule{{Protocol: 6, PortLow: 80, PortHigh: 80, Action: models.Allow}}

	ctx := context.Background()

	var writers sync.WaitGroup

	for _, policyID := range policies {
		writers.Add(1)

		go func() {
			defer writers.Done()

			for range 200 {
				if err := eng.UpdateFilters(ctx, policyID, models.DirectionUplink, rules); err != nil {
					t.Errorf("policy %s install: %v", policyID, err)
					return
				}

				if err := eng.UpdateFilters(ctx, policyID, models.DirectionUplink, nil); err != nil {
					t.Errorf("policy %s release: %v", policyID, err)
					return
				}
			}
		}()
	}

	done := make(chan struct{})

	var reader sync.WaitGroup

	reader.Add(1)

	go func() {
		defer reader.Done()

		for {
			select {
			case <-done:
				return
			default:
			}

			for seid, sess := range eng.ListSessions() {
				policyID := sess.PolicyID()

				eng.filterMu.RLock()
				want := eng.resolveFilterIndexLocked(policyID, models.DirectionUplink)
				got := sess.GetPDR(1).PdrInfo.FilterMapIndex

				eng.filterMu.RUnlock()

				if got != ebpf.NoFilterIndex && got != want {
					t.Errorf("SEID %d (policy %s) points at filter slot %d, but the policy's slot is %d", seid, policyID, got, want)
					return
				}
			}
		}
	}()

	writers.Wait()
	close(done)
	reader.Wait()
}

func TestUpdateFilters_RefusesMoreRulesThanTheDatapathHolds(t *testing.T) {
	eng := newTestEngine()

	rules := make([]models.FilterRule, ebpf.MaxRulesPerFilter+1)
	if err := eng.UpdateFilters(context.Background(), "42", models.DirectionUplink, rules); err == nil {
		t.Fatal("UpdateFilters accepted more rules than a filter holds")
	}
}

func TestUpdateFilters_EmergencyMediaSkipsTheIsolationFilter(t *testing.T) {
	for _, tc := range []struct {
		policyID string
		want     bool
	}{
		{models.EmergencyPolicyID, false},
		{"42", true},
	} {
		eng := newTestEngine()
		sess := addSessionWithPDRs(t, eng, 100, tc.policyID)

		sess.PutPDR(3, SPDRInfo{
			PdrID: 3,
			TeID:  100,
			SDF:   []models.SDFFilter{{Protocol: 17}},
			PdrInfo: ebpf.PdrInfo{
				SEID:           100,
				PdrID:          3,
				FilterMapIndex: ebpf.NoFilterIndex,
			},
		})

		if err := eng.UpdateFilters(context.Background(), tc.policyID, models.DirectionUplink, []models.FilterRule{{Action: models.Deny}}); err != nil {
			t.Fatalf("UpdateFilters: %v", err)
		}

		if sess.GetPDR(1).PdrInfo.FilterMapIndex == ebpf.NoFilterIndex {
			t.Errorf("policy %s: default uplink PDR has no filter", tc.policyID)
		}

		if filtered := sess.GetPDR(3).PdrInfo.FilterMapIndex != ebpf.NoFilterIndex; filtered != tc.want {
			t.Errorf("policy %s: media PDR filtered = %t, want %t", tc.policyID, filtered, tc.want)
		}
	}
}
