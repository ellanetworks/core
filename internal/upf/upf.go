// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upf

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	bpf "github.com/cilium/ebpf"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/ringbuf"
	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/kernel"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/netutil"
	"github.com/ellanetworks/core/internal/upf/ebpf"
	"github.com/ellanetworks/core/internal/upf/engine"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"golang.org/x/sys/unix"
)

const (
	PfcpAddress         = "0.0.0.0"
	PfcpNodeID          = "0.0.0.0"
	FTEIDPool           = 65535
	ConnTrackTimeout    = 10 * time.Minute
	natGCBatchSize      = 4096
	flowScanBatchSize   = 1024
	InactiveFlowTimeout = 30 * time.Second
	ActiveFlowTimeout   = 30 * time.Minute
	maxInFlightFlows    = 16384
	flowReportTimeout   = 5 * time.Second
)

var bpfObjects *ebpf.BpfObjects

type flowReport struct {
	flow  ebpf.N3N6EntrypointFlow
	stats ebpf.N3N6EntrypointFlowStats
}

type UPF struct {
	n3Link             link.Link
	n6Link             *link.Link
	n3Ifindex          int
	n6Ifindex          int
	mergingWarned      map[int]bool
	instanceLinks      map[int]link.Link
	se                 *engine.SessionEngine
	smf                engine.SMFReportHandler
	notificationReader *ringbuf.Reader
	noNeighReader      *ringbuf.Reader
	errorIndReader     *ringbuf.Reader
	cpDeliveryReader   *ringbuf.Reader
	raResponder        *RAResponder
	bufferResponder    *BufferResponder
	fragResponder      *FragmentationResponder

	ctx context.Context

	// gcMu serialises startGC / stopGC (e.g. from ReloadNAT and Close).
	gcMu     sync.Mutex
	gcCancel context.CancelFunc
	gcDone   chan struct{} // closed when collectCollectionTrackingGarbage exits

	// fcMu serialises concurrent calls to startFlowCollection / stopFlowCollection
	// (e.g. from ReloadFlowAccounting and Close running in different goroutines).
	fcMu       sync.Mutex
	fcCancel   context.CancelFunc
	fcScanDone chan struct{} // closed when collectExpiredFlows exits
	fcDone     chan struct{} // closed when reportFlows exits (all flows reported)

	reaperCancel context.CancelFunc
	reaperDone   chan struct{}

	// Differs from the configured mode when config.DatapathChain falls back.
	// Written once in Start, before this struct is returned.
	attachedMode string

	instanceMu      sync.Mutex
	instances       []*networkInstanceState
	datapathIfindex map[int]bool
	linkWatchCancel context.CancelFunc
	linkWatchDone   chan struct{}
}

// DatapathAttachMode is empty before the UPF is up.
func (u *UPF) DatapathAttachMode() string {
	if u == nil {
		return ""
	}

	return u.attachedMode
}

func Start(ctx context.Context, smfHandler engine.SMFReportHandler, n3Interface config.N3Interface, n3IPv4 netip.Addr, n3IPv6 netip.Addr, advertisedN3IPv4 netip.Addr, advertisedN3IPv6 netip.Addr, n6Interface config.N6Interface, datapath config.Datapath, networkInstances []config.NetworkInstance, masquerade bool, flowact bool) (*UPF, error) {
	var (
		n3Vlan uint32
		n6Vlan uint32
	)

	attachMode := datapath.AttachMode

	if err := ebpf.IncreaseResourceLimits(); err != nil {
		logger.UpfLog.Fatal("Can't increase resource limits", zap.Error(err))
	}

	n3AttachmentInterface := n3Interface.Name
	if n3Interface.VlanConfig != nil {
		n3AttachmentInterface = n3Interface.VlanConfig.MasterInterface
		n3Vlan = uint32(n3Interface.VlanConfig.VlanId)
	}

	n3Iface, err := net.InterfaceByName(n3AttachmentInterface)
	if err != nil {
		logger.UpfLog.Fatal("Lookup network iface", zap.String("iface", n3AttachmentInterface), zap.Error(err))
		return nil, err
	}

	n6AttachmentInterface := n6Interface.Name
	if n6Interface.VlanConfig != nil {
		n6AttachmentInterface = n6Interface.VlanConfig.MasterInterface
		n6Vlan = uint32(n6Interface.VlanConfig.VlanId)
	}

	n6Iface, err := net.InterfaceByName(n6AttachmentInterface)
	if err != nil {
		logger.UpfLog.Fatal("Lookup network iface", zap.String("iface", n6AttachmentInterface), zap.Error(err))
		return nil, err
	}

	n3RoutingIface, err := net.InterfaceByName(n3Interface.Name)
	if err != nil {
		return nil, fmt.Errorf("lookup N3 routing interface %s: %w", n3Interface.Name, err)
	}

	n6RoutingIface, err := net.InterfaceByName(n6Interface.Name)
	if err != nil {
		return nil, fmt.Errorf("lookup N6 routing interface %s: %w", n6Interface.Name, err)
	}

	bpfObjects = ebpf.NewBpfObjects(flowact, masquerade, n3Iface.Index, n6Iface.Index, n3Vlan, n6Vlan)
	bpfObjects.N3RoutingIndex = uint32(n3RoutingIface.Index)
	bpfObjects.N6RoutingIndex = uint32(n6RoutingIface.Index)
	bpfObjects.Sizing = ebpf.NewMapSizing(datapath.MaxSessions)
	bpfObjects.NetworkInstancesEnabled = len(networkInstances) > 0

	if err := loadDatapathObjects(bpfObjects, attachMode); err != nil {
		logger.UpfLog.Fatal("Loading bpf objects failed", zap.Error(err))
		return nil, err
	}

	instances, extraAttach, err := resolveNetworkInstances(networkInstances, n3Iface.Index, n6Iface.Index)
	if err != nil {
		return nil, err
	}

	n3Attach := datapathIface{index: n3Iface.Index, name: n3AttachmentInterface, tagged: n3Vlan != 0}
	n6Attach := datapathIface{index: n6Iface.Index, name: n6AttachmentInterface, tagged: n6Vlan != 0}

	for _, ni := range instances {
		if ni.datapath.Vlan == 0 {
			continue
		}

		n3Attach.tagged = n3Attach.tagged || int(ni.datapath.Ifindex) == n3Iface.Index
		n6Attach.tagged = n6Attach.tagged || int(ni.datapath.Ifindex) == n6Iface.Index
	}

	attachedMode, n3Link, n6Link, extraLinks, err := attachDatapath(bpfObjects, attachMode, n3Attach, n6Attach, extraAttach)
	if err != nil {
		return nil, err
	}

	logger.UpfLog.Info("datapath attached", zap.String("attach_mode", attachedMode),
		zap.String("n3", n3AttachmentInterface), zap.String("n6", n6AttachmentInterface))

	instanceIDs := make(map[string]uint8, len(instances))

	for _, ni := range instances {
		if err := bpfObjects.PutNetworkInstance(ni.datapath); err != nil {
			return nil, err
		}

		instanceIDs[ni.name] = uint8(ni.datapath.ID)

		logger.UpfLog.Info("network instance attached", zap.String("network_instance", ni.name), zap.String("n6", ni.interfaceName))
	}

	resourceManager, err := engine.NewFteIDResourceManager(teidPoolSize(bpfObjects.Sizing.MaxSessions))
	if err != nil {
		return nil, fmt.Errorf("failed to create Resource Manager: %w", err)
	}

	se, err := engine.NewSessionEngine(PfcpAddress, PfcpNodeID, n3IPv4, n3IPv6, advertisedN3IPv4, advertisedN3IPv6, bpfObjects, resourceManager)
	if err != nil {
		return nil, fmt.Errorf("failed to create session engine: %w", err)
	}

	se.SetNetworkInstances(instanceIDs)

	n3VRFDevice, err := netutil.VRFDeviceForInterface(n3Interface.Name)
	if err != nil {
		logger.UpfLog.Warn("failed to resolve N3 VRF device, gNB neighbours will be resolved against the main routing table",
			zap.String("n3_interface", n3Interface.Name), zap.Error(err))
	}

	se.SetN3VRFDevice(n3VRFDevice)

	notificationReader, err := ringbuf.NewReader(bpfObjects.NocpMap)
	if err != nil {
		return nil, fmt.Errorf("coud not start traffic notification reader: %s", err.Error())
	}

	noNeighReader, err := ringbuf.NewReader(bpfObjects.NoNeighMap)
	if err != nil {
		return nil, fmt.Errorf("coud not start missing neighbour reader: %s", err.Error())
	}

	errorIndReader, err := ringbuf.NewReader(bpfObjects.ErrorIndMap)
	if err != nil {
		return nil, fmt.Errorf("coud not start error indication reader: %s", err.Error())
	}

	cpDeliveryReader, err := ringbuf.NewReader(bpfObjects.CpDeliveryMap)
	if err != nil {
		return nil, fmt.Errorf("could not start control plane delivery reader: %w", err)
	}

	upf := &UPF{
		attachedMode:       attachedMode,
		n3Link:             n3Link,
		n6Link:             n6Link,
		n3Ifindex:          n3Iface.Index,
		n6Ifindex:          n6Iface.Index,
		instanceLinks:      make(map[int]link.Link, len(extraLinks)),
		instances:          newNetworkInstanceStates(instances),
		datapathIfindex:    map[int]bool{n3Iface.Index: true, n6Iface.Index: true},
		se:                 se,
		smf:                smfHandler,
		notificationReader: notificationReader,
		noNeighReader:      noNeighReader,
		errorIndReader:     errorIndReader,
		cpDeliveryReader:   cpDeliveryReader,
		ctx:                ctx,
	}

	for i, l := range extraLinks {
		upf.instanceLinks[extraAttach[i].index] = l
	}

	// Start the RA responder for IPv6 prefix delegation (RS → RA via veth).
	if n3IPv4.IsValid() || n3IPv6.IsValid() {
		raResp, err := NewRAResponder(bpfObjects, n3Iface.Index)
		if err != nil {
			logger.UpfLog.Warn("failed to create RA responder, IPv6 RS/RA will be unavailable", zap.Error(err))
		} else {
			if err := raResp.Start(); err != nil {
				logger.UpfLog.Warn("failed to start RA responder, IPv6 RS/RA will be unavailable", zap.Error(err))

				_ = raResp.Close()
			} else {
				upf.raResponder = raResp
			}
		}
	} else {
		logger.UpfLog.Warn("skipping RA responder startup because no N3 transport address is available",
			zap.Stringer("n3_ipv4", n3IPv4),
			zap.Stringer("n3_ipv6", n3IPv6),
			zap.String("n3_interface", n3AttachmentInterface),
		)
	}

	bufferResponder := NewBufferResponder(bpfObjects)
	if err := bufferResponder.Start(); err != nil {
		logger.UpfLog.Warn("failed to start downlink buffer responder, downlink packets to an idle UE will not be buffered",
			zap.Error(err))

		_ = bufferResponder.Close()
	} else {
		upf.bufferResponder = bufferResponder
		se.SetDownlinkBuffer(bufferResponder)
	}

	n3Ifindexes := []int{n3RoutingIface.Index}

	if n3VRFDevice != "" {
		if vrf, err := net.InterfaceByName(n3VRFDevice); err == nil {
			n3Ifindexes = append(n3Ifindexes, vrf.Index)
		}
	}

	fragResponder := NewFragmentationResponder(bpfObjects, se, bpfObjects.HasPdrUplink, n3Ifindexes...)
	if err := fragResponder.Start(); err != nil {
		logger.UpfLog.Warn("failed to start the GTP-U fragmentation responder, fragmented GTP-U will be dropped and oversized downlink packets will not be fragmented",
			zap.Error(err))

		_ = fragResponder.Close()
	} else {
		upf.fragResponder = fragResponder
		se.SetDownlinkQueue(fragResponder)
	}

	if err := enslaveVethPairsToReferenceVRF(n3Interface.Name); err != nil {
		upf.Close(ctx)

		return nil, fmt.Errorf("failed to enslave veth pairs to the N3 VRF: %w", err)
	}

	go upf.listenForTrafficNotifications() // #nosec: G118 -- lifecycle goroutine, not request-scoped

	go upf.listenForMissingNeighbours() // #nosec: G118 -- lifecycle goroutine, not request-scoped

	go upf.listenForErrorIndications() // #nosec: G118 -- lifecycle goroutine, not request-scoped

	go upf.listenForControlPlaneDelivery() // #nosec: G118 -- lifecycle goroutine, not request-scoped

	if masquerade {
		upf.startGC(ctx)
	}

	if flowact {
		upf.startFlowCollection(ctx)
	}

	upf.startCleanupReaper(ctx)

	upf.seedMerging()
	upf.startLinkWatch(ctx)

	return upf, nil
}

func (u *UPF) StopDatapath() error {
	var errs []error

	u.stopLinkWatch()

	u.instanceMu.Lock()

	for _, l := range u.instanceLinks {
		if err := l.Close(); err != nil {
			errs = append(errs, fmt.Errorf("detach eBPF from a network instance: %w", err))
		}
	}

	u.instanceLinks = nil

	u.instanceMu.Unlock()

	if u.n6Link != nil {
		if err := (*u.n6Link).Close(); err != nil {
			errs = append(errs, fmt.Errorf("detach eBPF from n6: %w", err))
		}

		u.n6Link = nil
	}

	if u.n3Link != nil {
		if err := u.n3Link.Close(); err != nil {
			errs = append(errs, fmt.Errorf("detach eBPF from n3: %w", err))
		}

		u.n3Link = nil
	}

	if u.bufferResponder != nil {
		if err := u.bufferResponder.detach(); err != nil {
			errs = append(errs, fmt.Errorf("detach the downlink buffer program: %w", err))
		}
	}

	if u.fragResponder != nil {
		if err := u.fragResponder.detach(); err != nil {
			errs = append(errs, fmt.Errorf("detach the GTP-U reassembly program: %w", err))
		}
	}

	if u.se != nil {
		if err := u.se.WaitForDatapath(); err != nil {
			errs = append(errs, fmt.Errorf("wait for running datapath programs: %w", err))
		}
	}

	return errors.Join(errs...)
}

func (u *UPF) Close(ctx context.Context) {
	u.stopGC()
	u.stopFlowCollection()
	u.stopCleanupReaper()
	u.stopLinkWatch()

	// Resource cleanup: BPF detach, object close, perf reader close.
	// These are kernel-level operations that are normally fast, but run
	// them in a goroutine so the shutdown context can bound total time.
	done := make(chan struct{})

	go func() {
		defer close(done)

		if u.raResponder != nil {
			if err := u.raResponder.Close(); err != nil {
				logger.UpfLog.Warn("Failed to close RA responder", zap.Error(err))
			}
		}

		if u.bufferResponder != nil {
			if err := u.bufferResponder.Close(); err != nil {
				logger.UpfLog.Warn("Failed to close downlink buffer responder", zap.Error(err))
			}
		}

		if u.fragResponder != nil {
			if err := u.fragResponder.Close(); err != nil {
				logger.UpfLog.Warn("Failed to close GTP-U fragmentation responder", zap.Error(err))
			}
		}

		if err := u.se.Close(); err != nil {
			logger.UpfLog.Warn("Failed to close session engine sockets", zap.Error(err))
		}

		u.instanceMu.Lock()

		for _, l := range u.instanceLinks {
			if err := l.Close(); err != nil {
				logger.UpfLog.Warn("Failed to detach eBPF from a network instance", zap.Error(err))
			}
		}

		u.instanceLinks = nil

		u.instanceMu.Unlock()

		if u.n6Link != nil {
			if err := (*u.n6Link).Close(); err != nil {
				logger.UpfLog.Warn("Failed to detach eBPF from n6", zap.Error(err))
			}
		}

		if u.n3Link != nil {
			if err := u.n3Link.Close(); err != nil {
				logger.UpfLog.Warn("Failed to detach eBPF from n3", zap.Error(err))
			}
		}

		if err := u.se.BpfObjects.Close(); err != nil {
			logger.UpfLog.Warn("Failed to close BPF objects", zap.Error(err))
		}

		if err := u.notificationReader.Close(); err != nil {
			logger.UpfLog.Warn("Failed to close notification reader", zap.Error(err))
		}

		if err := u.noNeighReader.Close(); err != nil {
			logger.UpfLog.Warn("Failed to close missing neighbour reader", zap.Error(err))
		}

		if err := u.errorIndReader.Close(); err != nil {
			logger.UpfLog.Warn("Failed to close error indication reader", zap.Error(err))
		}

		if err := u.cpDeliveryReader.Close(); err != nil {
			logger.UpfLog.Warn("Failed to close control plane delivery reader", zap.Error(err))
		}
	}()

	select {
	case <-done:
		logger.UpfLog.Info("UPF resources released")
	case <-ctx.Done():
		logger.UpfLog.Warn("UPF shutdown timed out, some resources may not have been released")
	}
}

func (u *UPF) Engine() *engine.SessionEngine {
	return u.se
}

// RegisterIPv6Session registers an IPv6 session for RA responses.
// Called by the SMF adapter after the gNB tunnel endpoint is known.
func (u *UPF) RegisterIPv6Session(ulTEID uint32, sessionCtx *IPv6SessionContext) {
	if u.raResponder == nil {
		return
	}

	u.raResponder.RegisterSession(ulTEID, sessionCtx)
}

// UnregisterIPv6Session removes an IPv6 session from the RA responder.
// Called by the SMF adapter on session release.
func (u *UPF) UnregisterIPv6Session(ulTEID uint32) {
	if u.raResponder == nil {
		return
	}

	u.raResponder.UnregisterSession(ulTEID)
}

func (u *UPF) UpdateAdvertisedN3Addresses(newN3AddrIPv4, newN3AddrIPv6 netip.Addr) {
	u.se.SetAdvertisedN3Addresses(newN3AddrIPv4, newN3AddrIPv6)
}

func (u *UPF) UpdateFilters(ctx context.Context, policyID string, direction models.Direction, rules []models.FilterRule) error {
	return u.se.UpdateFilters(ctx, policyID, direction, rules)
}

// updateAttachedPrograms points every attached link at the newly loaded
// programs. A link left on an old program keeps the previous global values.
func (u *UPF) updateAttachedPrograms() error {
	if u.n3Link != nil {
		if err := u.updateInterfaceLink(u.n3Link, u.n3Ifindex); err != nil {
			return err
		}
	}

	if u.n6Link != nil {
		if err := u.updateInterfaceLink(*u.n6Link, u.n6Ifindex); err != nil {
			return err
		}
	}

	for index, l := range u.instanceLinks {
		if err := u.updateInterfaceLink(l, index); err != nil {
			return err
		}
	}

	if u.raResponder != nil {
		if err := u.raResponder.UpdateProgram(u.se.BpfObjects.VethXdpFunc); err != nil {
			return err
		}
	}

	if u.bufferResponder != nil {
		if err := u.bufferResponder.UpdateProgram(u.se.BpfObjects.UpfDownlinkFunc); err != nil {
			return err
		}
	}

	if u.fragResponder != nil {
		if err := u.fragResponder.UpdateProgram(u.se.BpfObjects.UpfUplinkFunc); err != nil {
			return err
		}
	}

	return nil
}

func (u *UPF) updateInterfaceLink(l link.Link, ifindex int) error {
	entry, _, err := u.se.BpfObjects.InterfaceEntry(ifindex)
	if err != nil {
		return err
	}

	return l.Update(entry)
}

func (u *UPF) ApplyDatapathSettings(settings DatapathSettings) error {
	if err := u.reloadDatapath(settings); err != nil {
		return err
	}

	if settings.NAT {
		u.startGC(u.ctx)
	} else {
		u.stopGC()
	}

	if settings.FlowAccounting {
		u.startFlowCollection(u.ctx)
	} else {
		u.stopFlowCollection()
	}

	return nil
}

func (u *UPF) reloadDatapath(settings DatapathSettings) error {
	u.instanceMu.Lock()
	defer u.instanceMu.Unlock()

	u.se.BpfObjects.Masquerade = settings.NAT
	u.se.BpfObjects.FlowAccounting = settings.FlowAccounting

	release, err := u.se.BpfObjects.ReloadPrograms()
	if err != nil {
		return fmt.Errorf("couldn't load BPF objects: %w", err)
	}

	defer release()

	return u.updateAttachedPrograms()
}

func (u *UPF) startGC(ctx context.Context) {
	u.gcMu.Lock()
	defer u.gcMu.Unlock()

	if u.gcCancel != nil {
		return
	}

	cctx, cancel := context.WithCancel(ctx)

	u.gcCancel = cancel
	u.gcDone = make(chan struct{})

	// Captured locally so the deferred close targets this channel, not whatever
	// u.gcDone points at by the time the goroutine exits.
	done := u.gcDone

	go func() {
		defer close(done)

		u.collectCollectionTrackingGarbage(cctx)
	}()
}

// Waits, so a caller that goes on to close the BPF collection cannot pull the
// maps out from under an in-flight NatCt.BatchLookup / BatchDelete. The wait is
// under gcMu so that every caller gets that guarantee, not just the first: a
// second caller must not observe the cleared gcCancel and race ahead to
// BpfObjects.Close() while the loop is still draining. Safe to hold across the
// wait because the GC goroutine never takes gcMu.
func (u *UPF) stopGC() {
	u.gcMu.Lock()
	defer u.gcMu.Unlock()

	if u.gcCancel == nil {
		return
	}

	cancel := u.gcCancel
	done := u.gcDone
	u.gcCancel = nil
	u.gcDone = nil

	cancel()

	<-done
}

func (u *UPF) startFlowCollection(ctx context.Context) {
	u.fcMu.Lock()
	defer u.fcMu.Unlock()

	if u.fcCancel != nil {
		return
	}

	cctx, cancel := context.WithCancel(ctx)

	u.fcCancel = cancel
	flows := make(chan flowReport, maxInFlightFlows)
	u.fcScanDone = make(chan struct{})
	u.fcDone = make(chan struct{})

	// Capture channels in local variables so the goroutine closures close the
	// channels allocated above, not whatever u.fcScanDone / u.fcDone point to
	// at the time the deferred close executes (which may have been reassigned
	// by a subsequent startFlowCollection call).
	scanDone := u.fcScanDone
	done := u.fcDone

	go func() {
		defer close(scanDone)

		u.collectExpiredFlows(cctx, flows)
	}()
	go func() {
		defer close(done)

		u.reportFlows(flows)
	}()
}

// stopFlowCollection cancels the flow-collection goroutines and waits for both
// to exit before returning.
//
// Sequencing:
//  1. cancel() unblocks collectExpiredFlows, which does a final scan, closes
//     flowch, then closes fcScanDone.
//  2. We wait on fcScanDone — at this point it is safe to close BPF objects,
//     because collectExpiredFlows will no longer touch the BPF map.
//  3. Closing flowch causes reportFlows to drain any remaining buffered entries
//     and exit, closing fcDone.
//  4. We wait on fcDone — all flows have been forwarded to the SMF.
//
// The whole sequence runs under fcMu so that every caller gets the guarantee,
// not just the first: a second caller must not observe the cleared fcCancel and
// race ahead to BpfObjects.Close() while collectExpiredFlows is still reading the
// map. Safe to hold across the waits because neither goroutine takes fcMu.
func (u *UPF) stopFlowCollection() {
	u.fcMu.Lock()
	defer u.fcMu.Unlock()

	if u.fcCancel == nil {
		return
	}

	cancel := u.fcCancel
	scanDone := u.fcScanDone
	done := u.fcDone
	u.fcCancel = nil

	cancel()
	<-scanDone // wait for producer: BPF map is no longer accessed after this

	select {
	case <-done: // wait for consumer: all buffered flows have been reported
	case <-time.After(30 * time.Second):
		logger.UpfLog.Warn("Flow reporter drain timed out; some flows may be lost")
	}
}

func (u *UPF) collectCollectionTrackingGarbage(ctx context.Context) {
	interval := natGCMinInterval

	timer := time.NewTimer(interval)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		scanned, deleted, ok := u.sweepNATConntrack()
		if ok && scanned > 0 {
			next := nextNATGCInterval(interval, float64(deleted)/float64(scanned))
			if next != interval {
				logger.UpfLog.Debug("NAT conntrack GC interval recalculated",
					zap.Duration("interval", next), zap.Int("scanned", scanned), zap.Int("deleted", deleted))
			}

			interval = next
		}

		timer.Reset(interval)
	}
}

func (u *UPF) sweepNATConntrack() (scanned, deleted int, ok bool) {
	var ts unix.Timespec

	// refresh_ts is bpf_ktime_get_ns (CLOCK_MONOTONIC); comparing
	// against any other clock ages entries by the suspend time.
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		logger.UpfLog.Warn("Failed to query monotonic clock", zap.Error(err))
		return 0, 0, false
	}

	return u.sweepNATConntrackAt(uint64(ts.Nano()))
}

func (u *UPF) sweepNATConntrackAt(nowNs uint64) (scanned, deleted int, ok bool) {
	var (
		cursor bpf.MapBatchCursor
		keys   = make([]ebpf.N3N6EntrypointFiveTuple, natGCBatchSize)
		values = make([]ebpf.N3N6EntrypointNatEntry, natGCBatchSize)
	)

	natCt := u.se.BpfObjects.NatCt

	lookup := func(k ebpf.N3N6EntrypointFiveTuple) (ebpf.N3N6EntrypointNatEntry, bool) {
		var v ebpf.N3N6EntrypointNatEntry
		return v, natCt.Lookup(&k, &v) == nil
	}

	for {
		n, err := natCt.BatchLookup(&cursor, keys, values, nil)
		scanned += n

		if expired := natExpiredKeys(keys[:n], values[:n], lookup, nowNs); len(expired) > 0 {
			deleted += deleteNATKeys(natCt, expired)
		}

		if err != nil {
			ok = errors.Is(err, bpf.ErrKeyNotExist)
			if !ok {
				logger.UpfLog.Warn("Conntrack scan failed", zap.Error(err))
			}

			break
		}
	}

	if ok {
		u.se.BpfObjects.SetOccupancy(ebpf.MapNatCt, max(scanned-deleted, 0))
	}

	if deleted > 0 {
		logger.UpfLog.Debug("Deleted expired conntrack entries", zap.Int("count", deleted))
	}

	return scanned, deleted, ok
}

func deleteNATKeys(m *bpf.Map, keys []ebpf.N3N6EntrypointFiveTuple) int {
	deleted := 0

	for len(keys) > 0 {
		n, err := m.BatchDelete(keys, &bpf.BatchOptions{})
		deleted += n

		if err == nil {
			break
		}

		if !errors.Is(err, bpf.ErrKeyNotExist) {
			logger.UpfLog.Warn("Failed to delete expired conntrack entries", zap.Error(err))
			break
		}

		keys = keys[min(n+1, len(keys)):]
	}

	return deleted
}

func (u *UPF) listenForTrafficNotifications() {
	var (
		record ringbuf.Record
		event  ebpf.DataNotification
	)

	for {
		err := u.notificationReader.ReadInto(&record)
		if errors.Is(err, os.ErrClosed) {
			return
		}

		// record still holds the previous iteration's sample; falling through
		// re-notifies the SMF of downlink data it already has, in a tight loop.
		if err != nil {
			logger.UpfLog.Warn("downlink notification ring buffer read error", zap.Error(err))
			continue
		}

		if err = binary.Read(bytes.NewBuffer(record.RawSample), binary.NativeEndian, &event); err != nil {
			logger.UpfLog.Error("Failed to decode data notification", zap.Error(err))
			continue
		}

		logger.UpfLog.Debug("Received notification for", logger.SEID(event.LocalSEID), logger.PDRID(uint32(event.PdrID)), logger.QFI(event.QFI))

		if !u.se.BpfObjects.IsAlreadyNotified(event) {
			logger.UpfLog.Debug("Notifying SMF of downlink data", logger.SEID(event.LocalSEID), logger.PDRID(uint32(event.PdrID)), logger.QFI(event.QFI))

			err = u.se.SendDownlinkDataReport(u.ctx, u.smf, event.LocalSEID, event.PdrID, event.QFI)
			if err != nil {
				logger.UpfLog.Warn("Failed to send downlink data notification", zap.Error(err))
			} else {
				u.se.BpfObjects.MarkNotified(event)
			}
		}
	}
}

func (u *UPF) listenForErrorIndications() {
	var (
		record ringbuf.Record
		event  ebpf.ErrorIndication
	)

	for {
		err := u.errorIndReader.ReadInto(&record)
		if errors.Is(err, os.ErrClosed) {
			return
		}

		if err != nil {
			logger.UpfLog.Warn("error indication ring buffer read error", zap.Error(err))
			continue
		}

		if err = binary.Read(bytes.NewBuffer(record.RawSample), binary.NativeEndian, &event); err != nil {
			logger.UpfLog.Error("Failed to decode error indication", zap.Error(err))
			continue
		}

		remote := models.FTEID{TEID: event.TEID, Addr: ebpf.In6AddrToIP(event.PeerAddr)}

		if err := u.se.SendErrorIndicationReport(u.ctx, u.smf, remote); err != nil {
			if errors.Is(err, engine.ErrNoSessionForRemoteFTEID) {
				logger.UpfLog.Debug("Ignoring a GTP-U Error Indication that matches no session",
					zap.String("gtpu_peer", remote.Addr.String()),
					logger.TEID(remote.TEID))

				continue
			}

			logger.UpfLog.Warn("Failed to report a received GTP-U Error Indication",
				zap.String("gtpu_peer", remote.Addr.String()),
				logger.TEID(remote.TEID), zap.Error(err))

			continue
		}
	}
}

func (u *UPF) listenForMissingNeighbours() {
	var record ringbuf.Record
	for {
		err := u.noNeighReader.ReadInto(&record)
		if errors.Is(err, os.ErrClosed) {
			return
		}

		// record still holds the previous sample; see listenForTrafficNotifications.
		if err != nil {
			logger.UpfLog.Warn("missing-neighbour ring buffer read error", zap.Error(err))
			continue
		}

		ifindex, ip, ok := parseNoNeighEvent(record.RawSample)
		if !ok {
			logger.UpfLog.Debug("could not parse no-neighbour event", zap.Binary("raw", record.RawSample))
			continue
		}

		if err := kernel.AddNeighbourOnLink(u.ctx, ip, ifindex); err != nil {
			logger.UpfLog.Warn("could not add neighbour", zap.String("destination", ip.String()),
				zap.Int("ifindex", ifindex), zap.Error(err))

			continue
		}
	}
}

// scanAndEnqueueExpiredFlows iterates over the FlowStats BPF map, deletes
// entries that have expired (inactive or max-active-lifetime exceeded), and
// forwards them to flowch for reporting.
//
// Expired entries are deleted before their reports are sent, so a full flowch
// delays only the next scan, never the cleanup of this one. Sends wait for the
// reporter until ctx is done; after that, reports that do not fit are dropped
// and counted.
//
// NOTE (TOCTOU): There is an inherent race between the scan and the subsequent
// BatchDelete. The eBPF XDP program may update a flow's byte or packet counters
// after the value has been read but before it is removed. The deleted entry will therefore contain a slightly
// stale counter. This inaccuracy is accepted as a reasonable trade-off to
// avoid per-key Lookup+Delete syscall pairs that would double the map load.
func (u *UPF) scanAndEnqueueExpiredFlows(ctx context.Context, expiryThreshold int64, flowch chan flowReport,
	keys []ebpf.N3N6EntrypointFlow, values []ebpf.N3N6EntrypointFlowStats,
) {
	var (
		expiredKeys  []ebpf.N3N6EntrypointFlow
		expiredFlows []flowReport
		cursor       bpf.MapBatchCursor
		scanned      int
		complete     bool
	)

	// The batch cursor is a bucket index. Iterate() resumes from a key, and
	// under LRU pressure an evicted one restarts the walk at bucket 0, which
	// re-yields a prefix of the map and reports those flows twice.
	for {
		n, err := u.se.BpfObjects.FlowStats.BatchLookup(&cursor, keys, values, nil)

		scanned += n

		for i := range n {
			value := values[i]
			if value.LastTs < uint64(expiryThreshold) || (value.LastTs-value.FirstTs) > uint64(ActiveFlowTimeout.Nanoseconds()) {
				expiredKeys = append(expiredKeys, keys[i])
				expiredFlows = append(expiredFlows, flowReport{flow: keys[i], stats: value})
			}
		}

		if err != nil {
			complete = errors.Is(err, bpf.ErrKeyNotExist)
			if !complete {
				logger.UpfLog.Warn("Flow entry scan failed", zap.Error(err))
			}

			break
		}

		// Completion is signalled with ENOENT, so this is belt and
		// braces against a cursor that stops advancing.
		if n == 0 {
			break
		}
	}

	if len(expiredKeys) == 0 {
		if complete {
			u.se.BpfObjects.SetOccupancy(ebpf.MapFlowStats, scanned)
		}

		return
	}

	// Delete from the BPF map immediately so the kernel can reuse the slots
	// as fast as possible, before we spend time forwarding reports.
	count := u.deleteFlowKeys(expiredKeys)

	if complete {
		u.se.BpfObjects.SetOccupancy(ebpf.MapFlowStats, scanned-count)
	}

	logger.UpfLog.Debug("Deleted expired flow entries", zap.Int("count", count))

	if dropped := enqueueFlowReports(ctx, flowch, expiredFlows); dropped > 0 {
		flowReportsDropped.WithLabelValues(flowReportDropChannelFull).Add(float64(dropped))
		logger.UpfLog.Warn("Dropped flow reports: reporter channel full", zap.Int("dropped", dropped))
	}
}

func enqueueFlowReports(ctx context.Context, flowch chan<- flowReport, flows []flowReport) int {
	dropped := 0

	for _, f := range flows {
		select {
		case flowch <- f:
			continue
		default:
		}

		select {
		case flowch <- f:
		case <-ctx.Done():
			dropped++
		}
	}

	return dropped
}

// deleteFlowKeys removes the given keys and returns how many were deleted.
//
// A batch delete stops at the first key it cannot find, so each failure skips
// one key and resumes: one key evicted between the scan and here otherwise
// strands the rest, and they are reported again next sweep.
func (u *UPF) deleteFlowKeys(keys []ebpf.N3N6EntrypointFlow) int {
	deleted := 0

	for len(keys) > 0 {
		n, err := u.se.BpfObjects.FlowStats.BatchDelete(keys, &bpf.BatchOptions{})
		deleted += n

		if err == nil {
			break
		}

		if n >= len(keys) {
			logger.UpfLog.Warn("Failed to delete expired flow entries", zap.Error(err))
			break
		}

		keys = keys[n+1:]
	}

	return deleted
}

func (u *UPF) collectExpiredFlows(ctx context.Context, flowch chan flowReport) {
	var (
		ts     unix.Timespec
		keys   = make([]ebpf.N3N6EntrypointFlow, flowScanBatchSize)
		values = make([]ebpf.N3N6EntrypointFlowStats, flowScanBatchSize)
	)

	ticker := time.NewTicker(InactiveFlowTimeout / 2)
	defer ticker.Stop()
	defer close(flowch)

	for {
		select {
		case <-ctx.Done():
			// Perform one final scan so flows that expired since the last tick
			// are not silently lost on a graceful shutdown.
			if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
				logger.UpfLog.Error("Failed to query monotonic clock during final scan", zap.Error(err))
				return
			}

			u.scanAndEnqueueExpiredFlows(ctx, ts.Nano()-InactiveFlowTimeout.Nanoseconds(), flowch,
				keys, values)

			return
		case <-ticker.C:
		}

		if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
			logger.UpfLog.Error("Failed to query monotonic clock", zap.Error(err))
			continue
		}

		u.scanAndEnqueueExpiredFlows(ctx, ts.Nano()-InactiveFlowTimeout.Nanoseconds(), flowch,
			keys, values)
	}
}

// reportFlows drains flowch in batches and forwards each batch to the SMF
// via SendFlowReports. Batching amortises the cost of SQLite transactions:
// instead of one fsync per flow, all flows in a batch share a single
// transaction.
//
// The goroutine accumulates flows until either maxFlowBatchSize entries have
// been collected or flowBatchTimeout elapses since the first entry in the
// current batch, whichever comes first. This ensures low-latency reporting
// during light traffic while achieving high throughput during bursts.
//
// The function returns only when flowch is closed by collectExpiredFlows,
// ensuring that all flows buffered before shutdown are reported.
func (u *UPF) reportFlows(flowch chan flowReport) {
	const (
		maxFlowBatchSize = 500
		flowBatchTimeout = 100 * time.Millisecond
	)

	batch := make([]flowReport, 0, maxFlowBatchSize)
	timer := time.NewTimer(flowBatchTimeout)
	timer.Stop()

	flush := func() {
		if len(batch) == 0 {
			return
		}

		reqs := make([]*models.FlowReportRequest, len(batch))
		for i, f := range batch {
			reqs[i] = engine.BuildFlowReportRequest(f.flow, f.stats)
		}

		rctx, span := tracer.Start(context.Background(), "upf/report_flows",
			trace.WithSpanKind(trace.SpanKindInternal),
			trace.WithAttributes(attribute.Int("upf.flow_report.batch_size", len(batch))),
		)

		rctx, cancel := context.WithTimeout(rctx, flowReportTimeout)
		err := u.smf.SendFlowReports(rctx, reqs)

		cancel()

		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "failed to send flow report batch")
			logger.From(rctx, logger.UpfLog).Error("failed to send flow report batch",
				zap.Int("batch_size", len(batch)),
				zap.Error(err),
			)
		}

		span.End()

		batch = batch[:0]
	}

	for {
		select {
		case f, ok := <-flowch:
			if !ok {
				flush()
				timer.Stop()

				return
			}

			if len(batch) == 0 {
				timer.Reset(flowBatchTimeout)
			}

			batch = append(batch, f)

			if len(batch) >= maxFlowBatchSize {
				timer.Stop()
				flush()
			}
		case <-timer.C:
			flush()
		}
	}
}

// parseNoNeighEvent decodes a struct no_neigh_event emitted by the XDP datapath:
// a native-endian ifindex and family followed by a 16-byte address field.
func parseNoNeighEvent(b []byte) (ifindex int, addr netip.Addr, ok bool) {
	const (
		afInet  = 2
		afInet6 = 10
		size    = 24
	)

	if len(b) < size {
		return 0, netip.Addr{}, false
	}

	ifindex = int(binary.NativeEndian.Uint32(b[0:4]))

	switch binary.NativeEndian.Uint32(b[4:8]) {
	case afInet:
		addr, ok = netip.AddrFromSlice(b[8:12])
	case afInet6:
		addr, ok = netip.AddrFromSlice(b[8:24])
	default:
		return 0, netip.Addr{}, false
	}

	if !ok || ifindex <= 0 {
		return 0, netip.Addr{}, false
	}

	return ifindex, addr, true
}

func (u *UPF) HasNetworkInstance(name string) bool {
	return u.se.HasNetworkInstance(name)
}

func teidPoolSize(maxSessions uint32) uint32 {
	return max(FTEIDPool, maxSessions)
}
