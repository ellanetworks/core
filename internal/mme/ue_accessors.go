// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/epskeys"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
)

// Chokepoint accessors for the EPS NAS security/identity state. The secret keys
// (kasme, knasInt, knasEnc) are never returned; the operations that use them are
// methods so the keys stay inside the UeContext (TS 33.401).

// Writers hold MME.mu (to keep the uesByTmsi index in step) and ue.mu; callers
// outside the registry lock read here, callers holding ue.mu read the field.
func (ue *UeContext) Tmsi() etsi.TMSI {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.tmsi
}

// OldTmsi returns the M-TMSI being replaced during a GUTI reallocation (0 = none).
func (ue *UeContext) OldTmsi() etsi.TMSI {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.oldTmsi
}

func (ue *UeContext) Supi() etsi.SUPI {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.supi
}

func (ue *UeContext) SetSupi(supi etsi.SUPI) {
	ue.mu.Lock()
	ue.supi = supi
	ue.eventKnown = supi.IsIMSI()
	ue.mu.Unlock()

	ue.active.Load().bindSupi(supi)
}

// IMSI returns the UE's IMSI, or "" when the identity is unset.
func (ue *UeContext) IMSI() string {
	if ue == nil {
		return ""
	}

	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.imsiOrEmpty()
}

// The lock-free counterpart of IMSI(), for callers already holding ue.mu.
func (ue *UeContext) imsiOrEmpty() string {
	return ue.supi.IMSI()
}

func (ue *UeContext) supiOrEmpty() string {
	return ue.supi.String()
}

// AmbrRates returns the UE-AMBR uplink/downlink rates, both zero when the
// UE-AMBR has not been set.
func (ue *UeContext) AmbrRates() (uplink, downlink models.BitRate) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	if ue.Ambr == nil {
		return models.BitRate{}, models.BitRate{}
	}

	return ue.Ambr.Uplink, ue.Ambr.Downlink
}

func (ue *UeContext) SetSubscribedUEAMBR(subscribed models.Ambr) models.Ambr {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.Ambr = &subscribed

	return ue.ranUEAMBRLocked(0, nil)
}

func (ue *UeContext) RANUEAMBR() models.Ambr {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.ranUEAMBRLocked(0, nil)
}

func (ue *UeContext) RANUEAMBRWithout(ebi uint8) models.Ambr {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.ranUEAMBRLocked(ebi, nil)
}

func (ue *UeContext) RANUEAMBRWithAPNAMBR(ebi uint8, apnAMBR models.Ambr) models.Ambr {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.ranUEAMBRLocked(ebi, &apnAMBR)
}

func (ue *UeContext) ranUEAMBRLocked(ebi uint8, apnAMBR *models.Ambr) models.Ambr {
	if ue.Ambr == nil {
		return models.Ambr{}
	}

	var (
		downlink, uplink uint64
		active           bool
	)

	for _, p := range ue.Pdns {
		if p.SessionRef == "" {
			continue
		}

		if ebi != 0 && p.Ebi == ebi {
			if apnAMBR == nil {
				continue
			}

			active = true
			downlink += apnAMBR.Downlink.Bps()
			uplink += apnAMBR.Uplink.Bps()

			continue
		}

		active = true
		downlink += p.SessAmbrDLBps
		uplink += p.SessAmbrULBps
	}

	ambr := *ue.Ambr

	if !active {
		return ambr
	}

	if downlink < ambr.Downlink.Bps() {
		ambr.Downlink = models.BitRateFromBps(downlink)
	}

	if uplink < ambr.Uplink.Bps() {
		ambr.Uplink = models.BitRateFromBps(uplink)
	}

	return ambr
}

// HasKASME reports whether K_ASME is present (the UE has authenticated).
func (ue *UeContext) HasKASME() bool {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return len(ue.kasme) > 0
}

// SetKASME installs K_ASME derived from the EPS authentication vector (TS 33.401).
func (ue *UeContext) SetKASME(kasme []byte, eksi nas.KeySetIdentifier) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.kasme = kasme
	ue.eksi = eksi
}

// EIA returns the selected NAS integrity algorithm.
func (ue *UeContext) EIA() nas.IntegrityAlgorithm {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.integrityAlg
}

// EEA returns the selected NAS ciphering algorithm.
func (ue *UeContext) EEA() nas.CipheringAlgorithm {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.cipheringAlg
}

// ULCount returns the NAS COUNT the next uplink message must carry.
func (ue *UeContext) ULCount() uint32 {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.ulCount.NextExpected().Value()
}

// Secured reports whether the NAS security context is established.
func (ue *UeContext) Secured() bool {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.secured
}

// TryUnprotectUplink verifies and deciphers a protected uplink NAS message
// against the UE's security context, returning the plain message and the full
// NAS COUNT it estimated. It does not mutate the UE, so a caller resolving a UE
// by S-TMSI can authenticate the message before binding the context. The keys
// never leave the kernel (TS 33.401).
func (ue *UeContext) TryUnprotectUplink(pdu []byte) (plain []byte, count uint32, err error) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	p, estimated, err := ue.unprotectUplinkLocked(pdu, eps.SHTIntegrityProtected, eps.SHTIntegrityProtectedCiphered, eps.SHTIntegrityProtectedPartiallyCiphered)
	if err != nil {
		return nil, 0, err
	}

	return p, estimated.Value(), nil
}

func (ue *UeContext) AcceptUplink(pdu []byte, check func(plain []byte) error, permitted ...eps.SecurityHeaderType) ([]byte, error) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	p, estimated, err := ue.unprotectUplinkLocked(pdu, permitted...)
	if err != nil {
		return nil, err
	}

	if mt, _ := eps.PeekMessageType(p); mt == eps.MsgControlPlaneServiceRequest {
		sht, _ := eps.PeekSecurityHeaderType(pdu)

		if p, err = decipherControlPlaneServiceRequest(p, sht, estimated, ue.sc); err != nil {
			return nil, err
		}
	}

	if check != nil {
		if err := check(p); err != nil {
			return nil, err
		}
	}

	if err := ue.ulCount.Commit(estimated); err != nil {
		return nil, err
	}

	return p, nil
}

func (ue *UeContext) unprotectUplinkLocked(pdu []byte, permitted ...eps.SecurityHeaderType) ([]byte, nas.Count, error) {
	spm, err := eps.ParseSecurityProtectedMessage(pdu)
	if err != nil {
		return nil, 0, err
	}

	// A UE with no installed security context cannot have sent a protected
	// message this MME can verify; attempting one would rest on whatever the
	// algorithm fields happen to hold (TS 33.401 §5.1.4).
	if ue.sc == nil {
		return nil, 0, nas.ErrNoSecurityContext
	}

	// An exhausted uplink count accepts nothing further under this security
	// context: wrapping would verify a replay of an already-accepted message
	// (TS 33.401 §6.5). The UE has to re-authenticate.
	estimated, err := ue.ulCount.Estimate(spm.SequenceNumber)
	if err != nil {
		return nil, 0, err
	}

	p, _, err := eps.Unprotect(pdu, estimated, nas.DirectionUplink, ue.sc, permitted...)
	if err != nil {
		return nil, 0, err
	}

	return p, estimated, nil
}

// downlink returns the UE's downlink NAS sender, which takes a downlink NAS COUNT
// and writes the message that carries it in one step, so two senders cannot write
// in an order other than the one they took their COUNTs in (TS 24.301 §4.4.3.1).
func (ue *UeContext) downlink() *nas.DownlinkSender {
	ue.dlOnce.Do(func() { ue.dl = nas.NewDownlinkSender(protectEPSDownlink) })

	return ue.dl
}

func protectEPSDownlink(plain []byte, sht uint8, count nas.Count, sc *nas.SecurityContext) ([]byte, error) {
	return eps.Protect(plain, eps.SecurityHeaderType(sht), count, nas.DirectionDownlink, sc)
}

// InstallNASSecurityContext derives the NAS keys from K_ASME for the negotiated
// algorithms and installs the EPS NAS security context (TS 33.401). The
// AuthProof witnesses that EPS-AKA authentication has succeeded.
func (ue *UeContext) InstallNASSecurityContext(eea nas.CipheringAlgorithm, eia nas.IntegrityAlgorithm, _ AuthProof) error {
	sc, err := ue.deriveNASKeys(eea, eia, resetNASCounts)
	if err != nil {
		ue.downlink().Clear()

		return err
	}

	ue.downlink().Install(sc, nas.DownlinkCounter{})

	return nil
}

func (ue *UeContext) RekeyNASSecurityContext(eea nas.CipheringAlgorithm, eia nas.IntegrityAlgorithm, _ AuthProof) error {
	sc, err := ue.deriveNASKeys(eea, eia, keepNASCounts)
	if err != nil {
		ue.downlink().Clear()

		return err
	}

	ue.downlink().Rekey(sc)

	return nil
}

type nasCountHandling uint8

const (
	resetNASCounts nasCountHandling = iota
	keepNASCounts
)

func (ue *UeContext) deriveNASKeys(eea nas.CipheringAlgorithm, eia nas.IntegrityAlgorithm, counts nasCountHandling) (*nas.SecurityContext, error) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	knasEnc, err := epskeys.DeriveKNASEnc(ue.kasme, eea)
	if err != nil {
		return nil, err
	}

	knasInt, err := epskeys.DeriveKNASInt(ue.kasme, eia)
	if err != nil {
		return nil, err
	}

	ue.cipheringAlg, ue.integrityAlg = eea, eia
	ue.knasEnc, ue.knasInt = knasEnc, knasInt

	sc, err := ue.installSecurityContextLocked()
	if err != nil {
		return nil, err
	}

	if counts == resetNASCounts {
		ue.ulCount.Reset()
		ue.kenbCount = 0
	}

	return sc, nil
}

// AllocateRegistrationArea assigns the UE's registered tracking area. Ella Core is a
// single registration area, so every UE is registered in the network's served TAIs.
func (ue *UeContext) AllocateRegistrationArea(servedTais []models.Tai) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.registrationArea = append(ue.registrationArea[:0:0], servedTais...)
}

// RegistrationArea returns a copy of the UE's registered tracking area.
func (ue *UeContext) RegistrationArea() []models.Tai {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return append([]models.Tai(nil), ue.registrationArea...)
}

func (ue *UeContext) StoredEksi() uint8 {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	if len(ue.kasme) == 0 {
		return nas.NoKeyAvailable
	}

	return ue.eksi.Value
}

func (ue *UeContext) Eksi() nas.KeySetIdentifier {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.eksi
}

// SetUESecurityCapability stores the UE and MS network capabilities. The AuthProof
// keeps every write on one audited path so a downgrade cannot enter (TS 24.301 §5.4.3.2).
func (ue *UeContext) SetUESecurityCapability(ueNetCap eps.UENetworkCapability, msNetCap *eps.MSNetworkCapability, _ AuthProof) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.ueNetCap = ueNetCap
	ue.msNetCap = msNetCap
}

// UeNetCap returns the stored UE network capability.
func (ue *UeContext) UeNetCap() eps.UENetworkCapability {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.ueNetCap
}

// MsNetCap returns the stored MS network capability, nil when the UE sent none.
func (ue *UeContext) MsNetCap() *eps.MSNetworkCapability {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.msNetCap
}

// VerifyServiceRequest checks a SERVICE REQUEST's short MAC against the UE's
// security context, using the NAS COUNT estimated from the 5 sequence number bits
// the message carries, and records that count as accepted (TS 24.301 §4.4.3.1,
// §4.4.3.3, §5.6.1).
func (ue *UeContext) VerifyServiceRequest(sr *eps.ServiceRequest) (expSeq uint8, ul uint32, err error) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	if ue.sc == nil {
		return 0, 0, nas.ErrNoSecurityContext
	}

	expSeq = ue.ulCount.NextExpected().SQN() & 0x1F

	estimated, err := ue.ulCount.EstimateShort(sr.SeqShort)
	if err != nil {
		return expSeq, 0, err
	}

	ul = estimated.Value()

	if err := eps.VerifyServiceRequestShortMAC(sr, estimated, ue.sc); err != nil {
		return expSeq, ul, err
	}

	if err := ue.ulCount.Commit(estimated); err != nil {
		return expSeq, ul, err
	}

	return expSeq, ul, nil
}

// Reading the count at Initial Context Setup instead would pick up any message
// that arrived in between, which the UE does not count (TS 33.401 §7.2.6.2).
func (ue *UeContext) PinKeNBFreshness() {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.kenbCount = ue.ulCount.LastAccepted().Value()
}

func (ue *UeContext) DeriveInitialKeNB() (kenb [32]byte, kenbCount uint32, err error) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	kenbCount = ue.kenbCount

	kenb, err = epskeys.DeriveKeNB(ue.kasme, kenbCount)
	if err != nil {
		return [32]byte{}, kenbCount, err
	}

	nh, err := epskeys.DeriveNH(ue.kasme, kenb[:])
	if err != nil {
		return [32]byte{}, kenbCount, err
	}

	ue.nh = nh
	ue.ncc = 1

	return kenb, kenbCount, nil
}

func (c *UeConn) RadioID() string {
	if c == nil || c.m == nil {
		return ""
	}

	return c.m.radioIDByConn(c.Conn())
}

func (c *UeConn) Conn() S1APWriter {
	if c == nil {
		return nil
	}

	w := c.conn.Load()
	if w == nil {
		return nil
	}

	return *w
}

// Boxing the interface is what makes the publish a single word-sized store.
func (c *UeConn) setConn(w S1APWriter) {
	c.conn.Store(&w)
}

// SetPDNEnbFTEID records the eNB S1-U endpoint on a PDN connection under the UE lock.
func (m *MME) SetPDNEnbFTEID(ue *UeContext, p *PdnConnection, f models.FTEID) {
	ue.mu.Lock()
	p.EnbFTEID = f
	ue.mu.Unlock()
}

// installSecurityContextLocked builds the NAS security context from the
// algorithms and keys currently held and returns it, for the caller to hand to
// the downlink sender once it has released ue.mu. Caller holds ue.mu.
func (ue *UeContext) installSecurityContextLocked() (*nas.SecurityContext, error) {
	sc, err := nas.NewSecurityContext(nas.SecurityContextOptions{
		Integrity:    ue.integrityAlg,
		Ciphering:    ue.cipheringAlg,
		IntegrityKey: ue.knasInt,
		CipherKey:    ue.knasEnc,
		// The operator may select EIA0, which the API and UI expose deliberately.
		AllowNullIntegrity: ue.integrityAlg == nas.IntegrityNull,
	})
	if err != nil {
		// Leave no usable context behind: a security context that cannot be built
		// must not fall back to the previous one.
		ue.sc = nil

		return nil, err
	}

	ue.sc = sc

	return sc, nil
}
