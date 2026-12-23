// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/ellanetworks/core/etsi"
	amfContext "github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/dbwriter"
	"github.com/ellanetworks/core/internal/ipam"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/roaming"
	"github.com/ellanetworks/core/internal/smf"
	"github.com/ellanetworks/core/internal/tracing/attrs"
	"github.com/ellanetworks/core/internal/udm"
	"github.com/ellanetworks/core/internal/upf"
	upfengine "github.com/ellanetworks/core/internal/upf/engine"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

var tracer = otel.Tracer("ella-core/runtime")

const pcscfLookupTimeout = 2 * time.Second

// ---------------------------------------------------------------------------
// smfDBAdapter adapts *db.Database to the smf.SessionStore interface.
// ---------------------------------------------------------------------------

type smfDBAdapter struct {
	db       *db.Database
	resolver pcscfResolver
}

type pcscfResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// smfDNNStore is smf.DNNStore bound to one data-network row. A pool derivation
// error is held per family so an IPv4-only data network still serves IPv4.
type smfDNNStore struct {
	a    *smfDBAdapter
	dnn  string
	dnID string

	pool4    ipam.Pool
	pool4Err error
	pool6    ipam.Pool
	pool6Err error

	dn *db.DataNetwork
}

func (a *smfDBAdapter) ResolveDNN(ctx context.Context, dnn string) (smf.DNNStore, error) {
	ctx, span := tracer.Start(ctx, "smf/resolve_dnn",
		trace.WithAttributes(attrs.DNN(dnn)),
	)
	defer span.End()

	dn, err := a.db.GetDataNetwork(ctx, strings.ToLower(dnn))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "get data network failed")

		if errors.Is(err, db.ErrNotFound) {
			return nil, fmt.Errorf("get data network: %w: %w", smf.ErrDNNNotFound, err)
		}

		return nil, fmt.Errorf("get data network: %w", err)
	}

	s := &smfDNNStore{a: a, dnn: dnn, dnID: dn.ID, dn: dn}
	s.pool4, s.pool4Err = ipam.NewPool(dn.ID, dn.IPv4Pool)

	if dn.IPv6Pool == "" {
		s.pool6Err = fmt.Errorf("data network %q has no IPv6 pool configured", dnn)
	} else {
		s.pool6, s.pool6Err = ipam.NewPool6(dn.ID, dn.IPv6Pool, 64)
	}

	return s, nil
}

func (s *smfDNNStore) pool(ipv6 bool) (ipam.Pool, error) {
	if ipv6 {
		return s.pool6, s.pool6Err
	}

	return s.pool4, s.pool4Err
}

func (s *smfDNNStore) AllocateIP(ctx context.Context, imsi string, pduSessionID uint8) (netip.Addr, error) {
	ctx, span := tracer.Start(ctx, "smf/allocate_ip",
		trace.WithAttributes(
			attrs.SUPIFromIMSI(imsi),
			attrs.DNN(s.dnn),
			attrs.PDUSessionID(pduSessionID),
		),
	)
	defer span.End()

	pool, err := s.pool(false)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "resolve pool failed")

		return netip.Addr{}, fmt.Errorf("resolve pool: %w", err)
	}

	// AllocateIPLease runs the SELECT-then-INSERT atomically in the
	// command's apply, so concurrent allocations from any node serialise
	// in log order.
	addr, err := s.a.db.AllocateIPLease(ctx, pool.ID, pool.IPVersion, imsi, int(pduSessionID), s.a.db.RaftID())
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "allocate failed")

		return netip.Addr{}, err
	}

	span.SetAttributes(attribute.String("ip_lease.ipv4", addr.String()))

	return addr, nil
}

func (s *smfDNNStore) ReleaseIP(ctx context.Context, imsi string, pduSessionID uint8) (netip.Addr, error) {
	ctx, span := tracer.Start(ctx, "smf/release_ip",
		trace.WithAttributes(
			attrs.SUPIFromIMSI(imsi),
			attrs.DNN(s.dnn),
			attrs.PDUSessionID(pduSessionID),
		),
	)
	defer span.End()

	pool, err := s.pool(false)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "resolve pool failed")

		return netip.Addr{}, fmt.Errorf("resolve pool: %w", err)
	}

	addr, err := s.a.db.ReleaseIPLease(ctx, pool.ID, pool.IPVersion, imsi, int(pduSessionID), s.a.db.RaftID())
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "release failed")

		return netip.Addr{}, err
	}

	return addr, nil
}

func (s *smfDNNStore) AllocateIPv6(ctx context.Context, imsi string, pduSessionID uint8) (netip.Addr, error) {
	ctx, span := tracer.Start(ctx, "smf/allocate_ipv6",
		trace.WithAttributes(
			attrs.SUPIFromIMSI(imsi),
			attrs.DNN(s.dnn),
			attrs.PDUSessionID(pduSessionID),
		),
	)
	defer span.End()

	pool, err := s.pool(true)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "resolve IPv6 pool failed")

		return netip.Addr{}, fmt.Errorf("resolve IPv6 pool: %w", err)
	}

	addr, err := s.a.db.AllocateIPv6Lease(ctx, pool.ID, pool.IPVersion, imsi, int(pduSessionID), s.a.db.RaftID())
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "allocate IPv6 failed")

		return netip.Addr{}, err
	}

	span.SetAttributes(attribute.String("ip_lease.ipv6", addr.String()))

	return addr, nil
}

func (s *smfDNNStore) ReleaseIPv6(ctx context.Context, imsi string, pduSessionID uint8) (netip.Addr, error) {
	ctx, span := tracer.Start(ctx, "smf/release_ipv6",
		trace.WithAttributes(
			attrs.SUPIFromIMSI(imsi),
			attrs.DNN(s.dnn),
			attrs.PDUSessionID(pduSessionID),
		),
	)
	defer span.End()

	pool, err := s.pool(true)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "resolve IPv6 pool failed")

		return netip.Addr{}, fmt.Errorf("resolve IPv6 pool: %w", err)
	}

	addr, err := s.a.db.ReleaseIPLease(ctx, pool.ID, pool.IPVersion, imsi, int(pduSessionID), s.a.db.RaftID())
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "release IPv6 failed")

		return netip.Addr{}, err
	}

	return addr, nil
}

func (a *smfDBAdapter) IncrementDailyUsageBatch(ctx context.Context, usages []models.SubscriberUsage) error {
	rows := make([]db.DailyUsage, len(usages))
	for i, usage := range usages {
		rows[i] = db.DailyUsage{
			EpochDay:      usage.EpochDay,
			IMSI:          usage.IMSI,
			BytesUplink:   int64(usage.UplinkVolume),
			BytesDownlink: int64(usage.DownlinkVolume),
		}

		if usage.Roaming() {
			rows[i].Mcc = &usage.HomePLMN.Mcc
			rows[i].Mnc = &usage.HomePLMN.Mnc
		}
	}

	return usageStoreErr(a.db.IncrementDailyUsageBatch(ctx, rows))
}

func usageStoreErr(err error) error {
	if errors.Is(err, db.ErrOutcomeUnknown) {
		return fmt.Errorf("%w: %w", models.ErrUsageOutcomeUnknown, err)
	}

	return err
}

func (a *smfDBAdapter) InsertFlowReports(ctx context.Context, reports []*models.FlowReportRequest) error {
	batch := make([]*dbwriter.FlowReport, len(reports))

	for i, report := range reports {
		batch[i] = &dbwriter.FlowReport{
			SubscriberID:    report.IMSI,
			SourceIP:        report.SourceIP,
			DestinationIP:   report.DestinationIP,
			SourcePort:      report.SourcePort,
			DestinationPort: report.DestinationPort,
			Protocol:        report.Protocol,
			Packets:         report.Packets,
			Bytes:           report.Bytes,
			StartTime:       report.StartTime,
			EndTime:         report.EndTime,
			Direction:       report.Direction.String(),
			Action:          int(report.Action),
		}
	}

	return a.db.InsertFlowReports(ctx, batch)
}

// ---------------------------------------------------------------------------
// smfUPFAdapter adapts the in-process UPF calls to smf.UPFClient.
// ---------------------------------------------------------------------------

type smfUPFAdapter struct {
	engine *upfengine.SessionEngine
	upf    *upf.UPF
}

func (a *smfUPFAdapter) EstablishSession(ctx context.Context, req *models.EstablishRequest) (*models.EstablishResponse, error) {
	return a.engine.EstablishSession(ctx, req)
}

func (a *smfUPFAdapter) ModifySession(ctx context.Context, req *models.ModifyRequest) (*models.ModifyResponse, error) {
	return a.engine.ModifySession(ctx, req)
}

func (a *smfUPFAdapter) QueryUsage(_ context.Context, seid uint64, trigger models.UsageReportTrigger) ([]models.UsageReport, error) {
	session := a.engine.GetSession(seid)
	if session == nil {
		return nil, fmt.Errorf("%w: SEID %d", models.ErrSessionNotFound, seid)
	}

	return a.engine.TakeUsage(session, trigger)
}

func (a *smfUPFAdapter) PeekUsage(_ context.Context, seid uint64) ([]models.UsageReport, error) {
	session := a.engine.GetSession(seid)
	if session == nil {
		return nil, fmt.Errorf("%w: SEID %d", models.ErrSessionNotFound, seid)
	}

	return a.engine.PeekUsage(session)
}

func (a *smfUPFAdapter) DeleteSession(ctx context.Context, seid uint64) ([]models.UsageReport, error) {
	resp, err := a.engine.DeleteSession(ctx, &models.DeleteRequest{SEID: seid})
	if resp == nil {
		return nil, err
	}

	return resp.Usage, err
}

func (a *smfUPFAdapter) SuppressDownlinkDataNotification(ctx context.Context, seid uint64) {
	a.engine.SuppressDownlinkDataNotification(seid)
}

func (a *smfUPFAdapter) ClearDownlinkDataNotification(ctx context.Context, seid uint64) {
	a.engine.ClearDownlinkDataNotification(seid)
}

func (a *smfUPFAdapter) UpdateFilters(ctx context.Context, policyID string, direction models.Direction, rules []models.FilterRule) error {
	return a.engine.UpdateFilters(ctx, policyID, direction, rules)
}

func (a *smfUPFAdapter) RegisterIPv6Session(_ context.Context, reg *models.IPv6SessionRegistration) error {
	if a.upf == nil {
		return nil
	}

	a.upf.RegisterIPv6Session(reg.UplinkTEID, &upf.IPv6SessionContext{
		Prefix: reg.Prefix,
		MTU:    reg.MTU,
	})

	return nil
}

func (a *smfUPFAdapter) UnregisterIPv6Session(_ context.Context, ulTEID uint32) error {
	if a.upf == nil {
		return nil
	}

	a.upf.UnregisterIPv6Session(ulTEID)

	return nil
}

func (a *smfUPFAdapter) InjectUplink(teid uint32, qfi uint8, s1u bool, packet []byte) error {
	if a.upf == nil {
		return errors.New("no UPF")
	}

	return a.upf.InjectUplink(teid, qfi, s1u, packet)
}

// ---------------------------------------------------------------------------
// smfAMFAdapter adapts AMF methods to smf.AMFCallback.
// ---------------------------------------------------------------------------

type smfAMFAdapter struct {
	amf *amfContext.AMF
}

func (a *smfAMFAdapter) TransferN1(ctx context.Context, supi etsi.SUPI, n1Msg []byte, pduSessionID uint8) error {
	return a.amf.TransferN1Msg(ctx, supi, n1Msg, pduSessionID)
}

func (a *smfAMFAdapter) TransferN1N2(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, snssai *models.Snssai, n1Msg, n2Msg []byte) (models.N1N2MessageTransferCause, error) {
	return a.amf.TransferN1N2Message(ctx, supi, models.N1N2MessageTransferRequest{
		N1Class:                 models.N1ClassSM,
		N2Class:                 models.N2ClassSM,
		PduSessionID:            pduSessionID,
		SNssai:                  snssai,
		BinaryDataN1Message:     n1Msg,
		BinaryDataN2Information: n2Msg,
	})
}

func (a *smfAMFAdapter) ModifyN1N2(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, n1Msg, n2Msg []byte) error {
	err := a.amf.ModifyN1N2Message(ctx, supi, pduSessionID, n1Msg, n2Msg)

	switch {
	case errors.Is(err, amfContext.ErrMobilityInProgress):
		return smf.ErrMobilityInProgress
	case errors.Is(err, amfContext.ErrUENotReachable):
		return smf.ErrUENotReachable
	}

	return err
}

func (a *smfAMFAdapter) AssignEPSBearerIdentity(supi etsi.SUPI, pduSessionID uint8, ref string) (uint8, error) {
	return a.amf.AssignEPSBearerIdentity(supi, pduSessionID, ref)
}

func (a *smfAMFAdapter) ReleaseEPSBearerIdentities(supi etsi.SUPI, pduSessionID uint8, ref string, ebis []uint8) {
	a.amf.ReleaseEPSBearerIdentities(supi, pduSessionID, ref, ebis)
}

func (a *smfAMFAdapter) ExtendedNASTimers(supi etsi.SUPI) bool {
	return a.amf.ExtendedNASTimers(supi)
}

func (a *smfAMFAdapter) NBIoT(supi etsi.SUPI) bool {
	return a.amf.NBIoT(supi)
}

func (a *smfAMFAdapter) ControlPlaneOnly(supi etsi.SUPI) bool {
	return a.amf.ControlPlaneOnly(supi)
}

func (a *smfAMFAdapter) PageForControlPlaneData(ctx context.Context, supi etsi.SUPI, pduSessionID uint8) error {
	return a.amf.PageForControlPlaneData(ctx, supi, pduSessionID)
}

func (a *smfAMFAdapter) DeliverDownlinkData(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, packet []byte) error {
	return a.amf.DeliverDownlinkData(ctx, supi, pduSessionID, packet)
}

func (a *smfAMFAdapter) ReleaseSession(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, n1Msg, n2Transfer []byte) error {
	err := a.amf.ReleaseSessionMessage(ctx, supi, pduSessionID, n1Msg, n2Transfer)
	if errors.Is(err, amfContext.ErrUENotReachable) {
		return smf.ErrUENotReachable
	}

	return err
}

func (a *smfAMFAdapter) ReleaseAccessResources(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, n2Transfer []byte) error {
	err := a.amf.ReleaseAccessResources(ctx, supi, pduSessionID, n2Transfer)
	if errors.Is(err, amfContext.ErrUENotReachable) {
		return smf.ErrUENotReachable
	}

	return err
}

func (a *smfAMFAdapter) N2TransferOrPage(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, snssai *models.Snssai, n2Msg []byte, arp *models.Arp) (models.N1N2MessageTransferCause, error) {
	return a.amf.N2MessageTransferOrPage(ctx, supi, models.N1N2MessageTransferRequest{
		N2Class:                 models.N2ClassSM,
		PduSessionID:            pduSessionID,
		SNssai:                  snssai,
		BinaryDataN2Information: n2Msg,
		Arp:                     arp,
	})
}

func (a *smfAMFAdapter) SMContextStatusNotifyRelease(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, ref string, n2Transfer []byte) {
	a.amf.SMContextStatusNotifyRelease(ctx, supi, pduSessionID, ref, n2Transfer)
}

type smfMMEAdapter struct {
	*mme.MME
}

func (a *smfMMEAdapter) ModifyEPSBearer(ctx context.Context, imsi string, ebi uint8, mod models.EPSBearerModification) error {
	return mmeReachability(a.MME.ModifyEPSBearer(ctx, imsi, ebi, mod))
}

func (a *smfMMEAdapter) ReactivateEPSBearer(ctx context.Context, imsi string, ebi uint8, reason models.SessionReleaseReason) error {
	return mmeReachability(a.MME.ReactivateEPSBearer(ctx, imsi, ebi, reason))
}

func (a *smfMMEAdapter) ActivateDedicatedBearer(ctx context.Context, imsi string, req models.DedicatedBearerRequest) error {
	return mmeReachability(a.MME.ActivateDedicatedBearer(ctx, imsi, req))
}

func (a *smfMMEAdapter) ModifyDedicatedBearer(ctx context.Context, imsi string, ebi uint8, mod models.DedicatedBearerModification) error {
	return mmeReachability(a.MME.ModifyDedicatedBearer(ctx, imsi, ebi, mod))
}

func (a *smfMMEAdapter) DeactivateDedicatedBearer(ctx context.Context, imsi string, ebi uint8, sgwTEID uint32) error {
	return mmeReachability(a.MME.DeactivateDedicatedBearer(ctx, imsi, ebi, sgwTEID))
}

func (a *smfMMEAdapter) DeliverDownlinkData(ctx context.Context, imsi string, ebi uint8, packet []byte) error {
	return a.MME.DeliverDownlinkData(ctx, imsi, ebi, packet)
}

func mmeReachability(err error) error {
	if errors.Is(err, mme.ErrMobilityInProgress) {
		return fmt.Errorf("%w: %v", smf.ErrMobilityInProgress, err)
	}

	if errors.Is(err, mme.ErrUENotReachable) || errors.Is(err, mme.ErrBearerBusy) {
		return fmt.Errorf("%w: %v", smf.ErrUENotReachable, err)
	}

	return err
}

type sessionSubscriptionAdapter struct {
	smf *smfDBAdapter
}

func (a *sessionSubscriptionAdapter) dnnStore(ctx context.Context, dnn string) (*smfDNNStore, error) {
	dn, err := a.smf.ResolveDNN(ctx, dnn)
	if err != nil {
		return nil, err
	}

	return dn.(*smfDNNStore), nil
}

func (s *smfDNNStore) Config(ctx context.Context, snssai models.Snssai) (smf.DataNetworkConfig, error) {
	pcscf, err := s.a.pcscfAddresses(ctx, s.dn)
	if err != nil {
		return smf.DataNetworkConfig{}, err
	}

	forwarding, err := s.a.sliceDataNetworkForwarding(ctx, snssai, s.dn.ID)
	if err != nil {
		return smf.DataNetworkConfig{}, err
	}

	return smf.DataNetworkConfig{
		DNS:              net.ParseIP(s.dn.DNS),
		MTU:              uint16(s.dn.MTU),
		IPv4Pool:         s.dn.IPv4Pool,
		IPv6Pool:         s.dn.IPv6Pool,
		IMS:              s.dn.ServesIMS(),
		Emergency:        s.dn.Emergency,
		NAT:              forwarding.NAT,
		LocalSwitch:      forwarding.LocalSwitch,
		SliceDataNetwork: forwarding.Key(),
		NetworkInstance:  forwarding.NetworkInstance,
		PCSCF:            pcscf,
	}, nil
}

func (a *smfDBAdapter) sliceDataNetworkForwarding(ctx context.Context, snssai models.Snssai, dataNetworkID string) (*db.SliceDataNetworkForwarding, error) {
	slices, err := a.db.ListAllNetworkSlices(ctx)
	if err != nil {
		return nil, fmt.Errorf("list slices: %w", err)
	}

	for _, slice := range slices {
		sd := ""
		if slice.Sd != nil {
			sd = *slice.Sd
		}

		if slice.Sst != snssai.Sst || models.NormalizeSD(sd) != models.NormalizeSD(snssai.Sd) {
			continue
		}

		forwarding, err := a.db.GetSliceDataNetworkForwarding(ctx, slice.ID, dataNetworkID)
		if errors.Is(err, db.ErrNotFound) {
			return nil, fmt.Errorf("%w: slice %s does not serve the data network", smf.ErrDNNNotInSlice, slice.Name)
		}

		return forwarding, err
	}

	return nil, fmt.Errorf("%w: no slice sst=%d sd=%q", smf.ErrDNNNotInSlice, snssai.Sst, snssai.Sd)
}

func (a *smfDBAdapter) pcscfAddresses(ctx context.Context, dn *db.DataNetwork) ([]netip.Addr, error) {
	if !dn.ServesIMS() {
		return nil, nil
	}

	entries, err := a.db.ListPCSCFAddresses(ctx)
	if err != nil {
		return nil, fmt.Errorf("list P-CSCF addresses: %w", err)
	}

	resolver := a.resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}

	return resolvePCSCFAddresses(ctx, resolver, entries), nil
}

func resolvePCSCFAddresses(ctx context.Context, resolver pcscfResolver, entries []string) []netip.Addr {
	ctx, cancel := context.WithTimeout(ctx, pcscfLookupTimeout)
	defer cancel()

	var (
		out        []netip.Addr
		ipv4, ipv6 int
	)

	add := func(addr netip.Addr) {
		addr = addr.Unmap()

		if !db.IsPCSCFUnicast(addr) || slices.Contains(out, addr) {
			return
		}

		if addr.Is4() {
			if ipv4 == db.MaxPCSCFAddressesPerFamily {
				return
			}

			ipv4++
		} else {
			if ipv6 == db.MaxPCSCFAddressesPerFamily {
				return
			}

			ipv6++
		}

		out = append(out, addr)
	}

	for _, entry := range entries {
		if addr, err := netip.ParseAddr(entry); err == nil {
			add(addr)
			continue
		}

		addrs, err := resolver.LookupNetIP(ctx, "ip", entry)
		if err != nil {
			logger.SmfLog.Warn("Could not resolve a P-CSCF host name; leaving it out", zap.String("pcscf", entry), zap.Error(err))
			continue
		}

		for _, addr := range addrs {
			add(addr)
		}
	}

	return out
}

// FramedRoutes returns the subscriber's framed-route prefixes on the data
// network (TS 23.501 §5.6.14). Prefixes are stored normalized, so parsing is
// total.
func (a *sessionSubscriptionAdapter) FramedRoutes(ctx context.Context, imsi, dnn string) ([]netip.Prefix, error) {
	s, err := a.dnnStore(ctx, dnn)
	if err != nil {
		return nil, err
	}

	rows, err := s.a.db.ListFramedRoutesBySubscriberDataNetwork(ctx, imsi, s.dnID)
	if err != nil {
		return nil, fmt.Errorf("list framed routes: %w", err)
	}

	prefixes := make([]netip.Prefix, 0, len(rows))

	for i := range rows {
		p, err := netip.ParsePrefix(rows[i].Prefix)
		if err != nil {
			return nil, fmt.Errorf("parse framed route %q: %w", rows[i].Prefix, err)
		}

		prefixes = append(prefixes, p)
	}

	return prefixes, nil
}

// StaticIP returns the reserved static address for the family, and
// whether one exists (a missing reservation is not an error).
func (a *sessionSubscriptionAdapter) StaticIP(ctx context.Context, imsi, dnn string, ipv6 bool) (netip.Addr, bool, error) {
	s, err := a.dnnStore(ctx, dnn)
	if err != nil {
		return netip.Addr{}, false, err
	}

	pool, err := s.pool(ipv6)
	if err != nil {
		return netip.Addr{}, false, fmt.Errorf("resolve pool: %w", err)
	}

	lease, err := s.a.db.GetStaticLease(ctx, pool.ID, pool.IPVersion, imsi)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return netip.Addr{}, false, nil
		}

		return netip.Addr{}, false, fmt.Errorf("get static lease: %w", err)
	}

	return lease.Address(), true, nil
}

type smfSubscriptions struct {
	*udm.Subscriptions
	n26 *roaming.N26
}

func (s smfSubscriptions) N26Allowed(ctx context.Context, imsi string) (bool, error) {
	return s.n26.Allowed(ctx, imsi)
}

type smfOwnedLeases struct {
	db *db.Database
}

func (a *smfOwnedLeases) ListOwnedLeases(ctx context.Context) ([]smf.OwnedLease, error) {
	leases, err := a.db.ListActiveLeasesByNode(ctx, a.db.RaftID())
	if err != nil {
		return nil, err
	}

	owned := make([]smf.OwnedLease, 0, len(leases))

	for _, l := range leases {
		owned = append(owned, smf.OwnedLease{PoolID: l.PoolID, PoolType: l.PoolType, IMSI: l.IMSI, SessionID: *l.SessionID})
	}

	return owned, nil
}

func (a *smfOwnedLeases) ReleaseOwnedLease(ctx context.Context, lease smf.OwnedLease) (netip.Addr, error) {
	addr, err := a.db.ReleaseIPLease(ctx, lease.PoolID, lease.PoolType, lease.IMSI, lease.SessionID, a.db.RaftID())
	if db.IsUnavailable(err) {
		return netip.Addr{}, fmt.Errorf("%w: %w", smf.ErrLeaseStoreUnavailable, err)
	}

	return addr, err
}
