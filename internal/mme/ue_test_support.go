// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"
	"time"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/epskeys"
	"github.com/ellanetworks/core/internal/mme/procedure"
	"github.com/ellanetworks/core/internal/roaming"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/s1ap"
)

// Test-support accessors for the unexported EPS security/identity state. They let
// external test packages (mme/nas) construct and inspect a UE in a given security
// state without exporting the fields themselves; production code mutates this
// state only through the chokepoint methods.

func (ue *UeContext) reinstallSecurityContextForTest() {
	sc, err := ue.installSecurityContextLocked()
	if err != nil {
		ue.downlink().Clear()

		return
	}

	ue.downlink().Install(sc, nas.NewDownlinkCounter(ue.downlink().Next()))
}

func (ue *UeContext) ForwardingReleaseArmedForTest() bool {
	return ue.forwardingRelease.Active()
}

func (ue *UeContext) SetKnasIntForTest(k [16]byte) {
	ue.knasInt = k
	ue.reinstallSecurityContextForTest()
}

func (ue *UeContext) SetKnasEncForTest(k [16]byte) {
	ue.knasEnc = k
	ue.reinstallSecurityContextForTest()
}

func (ue *UeContext) SetKASMEForTest(k []byte) { ue.kasme = k }

// SetULCountForTest seeds the uplink counter to expect c as the NAS COUNT of the
// next uplink message.
func (ue *UeContext) SetULCountForTest(c uint32) {
	ue.ulCount.Reset()

	if c > 0 {
		_ = ue.ulCount.Commit(nas.Count(c - 1))
	}
}

func (ue *UeContext) ULCountForTest() nas.UplinkCounter { return ue.ulCount }

func (ue *UeContext) SetDLCountForTest(c uint32) {
	ue.downlink().Install(ue.sc, nas.NewDownlinkCounter(nas.Count(c)))
}
func (ue *UeContext) DLCountForTest() uint32 { return ue.downlink().Next().Value() }

func (ue *UeContext) SetIntegrityAlgForTest(a nas.IntegrityAlgorithm) {
	ue.integrityAlg = a
	ue.reinstallSecurityContextForTest()
}

func (ue *UeContext) SetCipheringAlgForTest(a nas.CipheringAlgorithm) {
	ue.cipheringAlg = a
	ue.reinstallSecurityContextForTest()
}

func (ue *UeContext) SetNHForTest(nh [32]byte) { ue.nh = nh }
func (ue *UeContext) NHForTest() [32]byte      { return ue.nh }
func (ue *UeContext) SetNCCForTest(n uint8)    { ue.ncc = n }
func (ue *UeContext) NCCForTest() uint8        { return ue.ncc }

func (ue *UeContext) SetTmsiForTest(m uint32) { ue.tmsi, _ = etsi.NewTMSI(m) }
func (ue *UeContext) TmsiForTest() uint32     { return ue.tmsi.Uint32() }

func (ue *UeContext) SetOldTmsiForTest(m uint32) { ue.oldTmsi, _ = etsi.NewTMSI(m) }
func (ue *UeContext) OldTmsiForTest() uint32     { return ue.oldTmsi.Uint32() }

// OldTmsiUnsetForTest reports whether the UE's old M-TMSI is the "no valid M-TMSI"
// sentinel — i.e. no GUTI reallocation is pending. 0 is a legal M-TMSI, so tests
// must not use it to mean "unset" (TS 23.003 §2.4).
func (ue *UeContext) OldTmsiUnsetForTest() bool { return ue.oldTmsi == etsi.InvalidTMSI }

func (ue *UeContext) SetSecuredForTest(v bool) {
	ue.secured = v

	// A secured UE has a NAS security context in production, so give one to a
	// test that marks it secured without running the security mode procedure.
	if v && ue.sc == nil {
		// The null algorithms, as a UE that has not run the security mode procedure
		// would have: the keys only have to be present, not secret.
		for i := range ue.knasInt {
			ue.knasInt[i], ue.knasEnc[i] = byte(i+1), byte(i+1)
		}

		ue.reinstallSecurityContextForTest()
	}
}
func (ue *UeContext) SecuredForTest() bool { return ue.secured }

func (ue *UeContext) SetNBIoTForTest(v bool) { ue.nbIoT.Store(v) }

func (c *UeConn) SetSecureExchangeEstablishedForTest(v bool) { c.secureExchangeEstablished.Store(v) }

func (ue *UeContext) KnasIntForTest() [16]byte { return ue.knasInt }
func (ue *UeContext) KnasEncForTest() [16]byte { return ue.knasEnc }

// SetSecurityContextForTest installs a NAS security context (deriving K_NASint/enc
// from kasme) and marks the UE secured, for external test setup.
func (ue *UeContext) SetSecurityContextForTest(kasme []byte, eea nas.CipheringAlgorithm, eia nas.IntegrityAlgorithm) error {
	ke, err := epskeys.DeriveKNASEnc(kasme, eea)
	if err != nil {
		return err
	}

	ki, err := epskeys.DeriveKNASInt(kasme, eia)
	if err != nil {
		return err
	}

	ue.kasme = kasme
	ue.cipheringAlg, ue.integrityAlg = eea, eia
	ue.knasEnc, ue.knasInt = ke, ki

	sc, err := ue.installSecurityContextLocked()
	if err != nil {
		return err
	}

	ue.downlink().Install(sc, nas.DownlinkCounter{})

	ue.secured = true

	return nil
}

// RegisterUEForTest indexes a UE under imsi in the persistent registry, as a
// completed attach would, for external test setup.
func (m *MME) RegisterUEForTest(ue *UeContext, imsi string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ue.supi.IsIMSI() && m.UEs[ue.supi] == ue {
		delete(m.UEs, ue.supi)
	}

	ue.supi, _ = etsi.NewSUPIFromIMSI(imsi)
	m.UEs[ue.supi] = ue
	ue.sms = m.SMS
}

func (ue *UeContext) SetIMSIForTest(imsi string) { ue.supi, _ = etsi.NewSUPIFromIMSI(imsi) }

func (ue *UeContext) KASMEForTest() []byte { return ue.kasme }

func (c *UeConn) ConnForTest() S1APWriter { return c.Conn() }

func (ue *UeContext) ReleasingForTest() bool {
	c := ue.Conn()
	if c == nil {
		return false
	}

	c.m.mu.RLock()
	defer c.m.mu.RUnlock()

	return c.releasing
}

// NASGuardActiveForTest reports whether the UE's EMM common-procedure guard is armed.
func (ue *UeContext) NASGuardActiveForTest() bool {
	conn := ue.Conn()
	if conn == nil {
		return false
	}

	return conn.nasGuard.Active()
}

func (m *MME) ConnCountForTest() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return len(m.conns)
}

func (ue *UeContext) HasHandoverForTest() bool { return ue.handover != nil }

// ActiveProceduresForTest returns the types of the UE's in-flight key-changing
// procedures (the ongoing-procedures view).
func (ue *UeContext) ActiveProceduresForTest() []string {
	if ue.procedures == nil {
		return nil
	}

	return ue.procedures.ActiveTypes()
}

// SetKeyChainBusyForTest simulates a key-changing procedure holding the {NH, NCC}
// chain (v true, as a Path Switch) or releasing it (v false).
func (ue *UeContext) SetKeyChainBusyForTest(v bool) {
	if v {
		ue.BeginKeyChainProc(procedure.PathSwitch)
	} else {
		ue.clearKeyChainProc()
	}
}

// ForceHandoverCommittingForTest sets up the commit/cancel race.
func (ue *UeContext) ForceHandoverCommittingForTest() {
	if ue.handover != nil {
		ue.handover.state = hoCommitting
	}
}

// DeriveNextNHForTest computes the next {NH} from the UE's current kasme and NH,
// so a test can assert the committed key chain (TS 33.401 §7.2.8).
func (ue *UeContext) DeriveNextNHForTest() ([32]byte, error) {
	return epskeys.DeriveNH(ue.kasme, ue.nh[:])
}

func (m *MME) RegisterENBByIDForTest(g s1ap.GlobalENBID, conn S1APWriter) {
	ranID, err := RanNodeID(g)
	if err != nil {
		return
	}

	key, ok := ranID.Ref()
	if !ok {
		return
	}

	m.mu.Lock()
	m.reg.Claim(key, &Radio{Conn: conn, ranID: &ranID})
	m.mu.Unlock()
}

// IndexRadioForTest registers an eNB with the given broadcast TAIs in the paging
// fan-out map. For tests only.
func (m *MME) IndexRadioForTest(conn S1APWriter, supportedTAIs []SupportedTAI) {
	m.mu.Lock()
	m.reg.Track(conn, &Radio{Conn: conn, supportedTAIs: supportedTAIs})
	m.mu.Unlock()
}

func (m *MME) SetHandoverGuardTimeoutForTest(d time.Duration) { m.handoverGuardTimeout = d }

// ESMGuardActiveForTest reports whether the PDN connection's ESM bearer-procedure
// guard (T3485/T3486/T3495) is currently armed.
func (m *MME) ESMGuardActiveForTest(p *PdnConnection) bool { return p.guard.Active() }

// SetESMGuardConfigForTest overrides the ESM bearer-procedure guard's interval and
// retry budget so a test can drive its expiry quickly.
func (m *MME) SetESMGuardConfigForTest(expire time.Duration, maxRetry int32) {
	m.esmGuardCfg.ExpireTime = expire
	m.esmGuardCfg.MaxRetryTimes = maxRetry
}

func (m *MME) SetT3489ConfigForTest(expire time.Duration, maxRetry int32) {
	m.t3489Cfg.ExpireTime = expire
	m.t3489Cfg.MaxRetryTimes = maxRetry
}

func (c *UeConn) T3489ActiveForTest() bool { return c.esmInfoGuard.Active() }

func (m *MME) FireHandoverGuardForTest(ue *UeContext) {
	m.abandonHandover(context.Background(), ue, causeHandoverTS1relocExpiry)
}

func (m *MME) ReclaimUEsOnConnLossForTest(conn S1APWriter) { m.reclaimUEsOnConnLoss(conn) }

func (ue *UeContext) MobileReachableArmedForTest() bool { return ue.mobileReachableTimer.Active() }

// ForceRegStepForTest sets the attach sub-phase directly, for tests that invoke a
// handler without driving the UE through the attach flow.
func (ue *UeContext) ForceRegStepForTest(step RegStep) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.regStep = step
}

// ForceStateForTest sets the EMM state directly, bypassing transition validation,
// for test precondition setup. It resets the coupled registration sub-phase, as a real
// transition does, so a forced state leaves no stale regStep.
func (ue *UeContext) ForceStateForTest(s EMMState) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.setEMMStateLocked(s)
}

func (ue *UeContext) NextDownlinkCountForTest() nas.Count {
	return ue.downlink().Next()
}

func (ue *UeContext) SetPagedBearerForTest(ebi uint8) {
	ue.paging.mu.Lock()
	defer ue.paging.mu.Unlock()

	ue.paging.pending = &MTRequest{Ebi: ebi}
	ue.paging.state = PagingAttempting
}

func (ue *UeContext) AnswerSignallingPageForTest() {
	ue.paging.mu.Lock()
	defer ue.paging.mu.Unlock()

	ue.paging.pending = &MTRequest{Signalling: true}
	ue.paging.state = PagingDelivering
}

func BindRadioLogForTest(r *Radio, address string) {
	r.address = address
	r.refreshLogLocked()
}

func (ue *UeContext) CommitUplinkCountForTest(count uint32) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	_ = ue.ulCount.Commit(nas.Count(count))
}

func (ue *UeContext) SetVisitorForTest(v roaming.Visitor) {
	ue.setVisitor(&v)
}

func (c *UeConn) SettleForTest() {
	if c != nil {
		c.lane.Settle()
	}
}

func (m *MME) SettleHPLMNForTest() { m.home.Settle() }

func (m *MME) SetMTMSIFreezeTimeForTest(d time.Duration) { m.mtmsiFreezeTime = d }

func (m *MME) MTMSIAllocatedForTest(t etsi.TMSI) bool { return m.tmsi.IsAllocated(t) }

func (ue *UeContext) MarkArrivedByHandoverFrom5GSForTest() {
	ue.arrivedByHandoverFrom5GS.Store(true)
}

func (c *UeConn) BindUeForTest(ue *UeContext) { c.ue.Store(ue) }
