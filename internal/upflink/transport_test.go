// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upflink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/models"
	pb "github.com/ellanetworks/core/internal/upflink/upflinkpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/emptypb"
)

type fakeDatapath struct {
	mu       sync.Mutex
	callers  []Controller
	grace    time.Duration
	link     ControllerLink
	detached chan struct{}
	fail     error
	block    chan error
}

func (f *fakeDatapath) seen(c Controller) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.callers = append(f.callers, c)
}

func (f *fakeDatapath) Attach(c Controller, grace time.Duration, link ControllerLink) (Status, error) {
	f.seen(c)

	f.mu.Lock()
	defer f.mu.Unlock()

	f.grace, f.link = grace, link

	return Status{Name: "edge", Boot: "boot", Capacity: 4, Shared: true}, nil
}

func (f *fakeDatapath) Detach(Controller, ControllerLink) { close(f.detached) }

func (f *fakeDatapath) Status(c Controller) (Status, error) {
	f.seen(c)
	return Status{Name: "edge", Boot: "boot", Capacity: 4, OwnerGeneration: 3, Shared: true}, f.fail
}

func (f *fakeDatapath) UpdateControllers(c Controller, _ ControllerSet) error {
	f.seen(c)
	return f.fail
}

func (f *fakeDatapath) BeginSettings(_ context.Context, c Controller) error { f.seen(c); return f.fail }

func (f *fakeDatapath) ApplySettings(_ context.Context, c Controller, _, _ bool) error {
	f.seen(c)
	return f.fail
}

func (f *fakeDatapath) UpdateFilters(_ context.Context, c Controller, _ string, _ models.Direction, _ []models.FilterRule) error {
	f.seen(c)
	return f.fail
}

func (f *fakeDatapath) CommitSettings(_ context.Context, c Controller) error {
	f.seen(c)
	return f.fail
}

func (f *fakeDatapath) Establish(ctx context.Context, c Controller, r *models.EstablishRequest) (*models.EstablishResponse, error) {
	f.seen(c)

	if f.block != nil {
		<-ctx.Done()

		f.block <- ctx.Err()

		return nil, ctx.Err()
	}

	if f.fail != nil {
		return nil, f.fail
	}

	return &models.EstablishResponse{N3TEID: uint32(r.SEID), N3IPv4: netip.MustParseAddr("192.0.2.1")}, nil
}

func (f *fakeDatapath) Modify(_ context.Context, c Controller, r *models.ModifyRequest) (*models.ModifyResponse, error) {
	f.seen(c)
	return &models.ModifyResponse{ChosenTEIDs: map[uint8]uint32{1: uint32(r.SEID)}}, f.fail
}

func (f *fakeDatapath) Delete(_ context.Context, c Controller, seid uint64) ([]models.UsageReport, error) {
	f.seen(c)
	return []models.UsageReport{{URRID: uint32(seid), Trigger: models.UsageTriggerTermination}}, f.fail
}

func (f *fakeDatapath) QueryUsage(_ context.Context, c Controller, seid uint64, t models.UsageReportTrigger) ([]models.UsageReport, error) {
	f.seen(c)
	return []models.UsageReport{{URRID: uint32(seid), Trigger: t}}, f.fail
}

func (f *fakeDatapath) SuppressDownlinkNotification(_ context.Context, c Controller, _ uint64) error {
	f.seen(c)
	return f.fail
}

func (f *fakeDatapath) ClearDownlinkNotification(_ context.Context, c Controller, _ uint64) error {
	f.seen(c)
	return f.fail
}

func (f *fakeDatapath) RegisterIPv6(_ context.Context, c Controller, _ *models.IPv6SessionRegistration) error {
	f.seen(c)
	return f.fail
}

func (f *fakeDatapath) UnregisterIPv6(_ context.Context, c Controller, _ uint64, _ uint32) error {
	f.seen(c)
	return f.fail
}

type fakeReporter struct {
	downlinks chan *models.DownlinkDataReport
	fail      error
}

func (r *fakeReporter) Downlink(_ context.Context, d *models.DownlinkDataReport) error {
	r.downlinks <- d
	return r.fail
}

func (r *fakeReporter) ErrorIndication(context.Context, *models.ErrorIndicationReport) error {
	return r.fail
}

func (r *fakeReporter) Flows(context.Context, []*models.FlowReportRequest) error { return r.fail }
func (r *fakeReporter) Cleaned(context.Context, uint64) error                    { return r.fail }
func (r *fakeReporter) Availability(context.Context, Status) error               { return r.fail }

type testLink struct {
	core    *CoreIdentity
	worker  *WorkerIdentity
	address string
	dp      *fakeDatapath
}

func newTestLink(t *testing.T) *testLink {
	t.Helper()

	core, err := LoadCore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	token, err := NewToken("edge", core.Pin, ControllerSet{Version: 1, Pins: []string{core.Pin}})
	if err != nil {
		t.Fatal(err)
	}

	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}

	worker, err := LoadWorker(&config.UPFLink{StateDir: t.TempDir()}, file)
	if err != nil {
		t.Fatal(err)
	}

	var lc net.ListenConfig

	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	dp := &fakeDatapath{detached: make(chan struct{})}
	ctx, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)

	go func() { served <- ServeUserPlane(ctx, l, worker.ServerTLS(), dp) }()

	t.Cleanup(func() {
		stop()

		if err := <-served; err != nil {
			t.Error(err)
		}
	})

	return &testLink{core: core, worker: worker, address: l.Addr().String(), dp: dp}
}

func (l *testLink) dial(t *testing.T, epoch string) *Client {
	t.Helper()

	c, err := Dial(l.address, l.core.DialTLS(l.worker.Pin), epoch)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = c.Close() })

	return c
}

func TestCommandsCarryTheControllerIdentity(t *testing.T) {
	ctx := t.Context()
	l := newTestLink(t)
	c := l.dial(t, "epoch-1")

	if res, err := c.Establish(ctx, &models.EstablishRequest{SEID: 7, PDRs: fullPDRs()}); err != nil || res.N3TEID != 7 || res.N3IPv4 != netip.MustParseAddr("192.0.2.1") {
		t.Fatalf("establish: %+v %v", res, err)
	}

	if res, err := c.Modify(ctx, &models.ModifyRequest{SEID: 7}); err != nil || res.ChosenTEIDs[1] != 7 {
		t.Fatalf("modify: %+v %v", res, err)
	}

	if usage, err := c.QueryUsage(ctx, 7, models.UsageTriggerQuery); err != nil || usage[0].Trigger != models.UsageTriggerQuery {
		t.Fatalf("usage: %+v %v", usage, err)
	}

	if usage, err := c.Delete(ctx, 7); err != nil || usage[0].URRID != 7 {
		t.Fatalf("delete: %+v %v", usage, err)
	}

	if st, err := c.Status(ctx); err != nil || st.OwnerGeneration != 3 {
		t.Fatalf("status: %+v %v", st, err)
	}

	for name, call := range map[string]func() error{
		"suppress":    func() error { return c.SuppressDownlinkNotification(ctx, 7) },
		"clear":       func() error { return c.ClearDownlinkNotification(ctx, 7) },
		"register":    func() error { return c.RegisterIPv6(ctx, &models.IPv6SessionRegistration{SEID: 7}) },
		"unregister":  func() error { return c.UnregisterIPv6(ctx, 7, 7) },
		"begin":       func() error { return c.BeginSettings(ctx) },
		"apply":       func() error { return c.ApplySettings(ctx, true, false) },
		"filters":     func() error { return c.UpdateFilters(ctx, "p", models.DirectionUplink, nil) },
		"commit":      func() error { return c.CommitSettings(ctx) },
		"controllers": func() error { return c.UpdateControllers(ctx, ControllerSet{Pins: []string{l.core.Pin}}) },
	} {
		if err := call(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	want := Controller{Pin: l.core.Pin, Epoch: "epoch-1"}

	l.dp.mu.Lock()
	defer l.dp.mu.Unlock()

	if len(l.dp.callers) != 14 {
		t.Fatalf("%d calls reached the datapath", len(l.dp.callers))
	}

	for _, got := range l.dp.callers {
		if got != want {
			t.Fatalf("caller %+v, want %+v", got, want)
		}
	}
}

func TestKnownErrorsSurviveTheLink(t *testing.T) {
	ctx := t.Context()
	l := newTestLink(t)
	c := l.dial(t, "epoch")

	for _, want := range []error{models.ErrSessionNotFound, models.ErrNetworkInstanceUnavailable, models.ErrDatapathCapacity, models.ErrSessionUnrecoverable, models.ErrUsageOutcomeUnknown, ErrSessionDeleted, ErrDisconnected} {
		l.dp.fail = want

		if _, err := c.Establish(ctx, &models.EstablishRequest{SEID: 1}); !errors.Is(err, want) {
			t.Fatalf("establish error %v, want %v", err, want)
		}

		if _, err := c.Delete(ctx, 1); !errors.Is(err, want) {
			t.Fatalf("delete error %v, want %v", err, want)
		}
	}

	l.dp.fail = errors.New("datapath exploded")

	if err := c.ClearDownlinkNotification(ctx, 1); err == nil || errors.Is(err, models.ErrSessionNotFound) || status.Code(err) != codes.Unknown {
		t.Fatalf("unknown error: %v", err)
	}
}

func TestOnlyPinnedPeersCanTalk(t *testing.T) {
	ctx := t.Context()
	l := newTestLink(t)

	stranger, err := LoadCore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	rogue, err := Dial(l.address, stranger.DialTLS(l.worker.Pin), "epoch")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rogue.Close() }()

	if _, err := rogue.Status(ctx); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("untrusted core reached the worker: %v", err)
	}

	impostor, err := Dial(l.address, l.core.DialTLS(stranger.Pin), "epoch")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = impostor.Close() }()

	if _, err := impostor.Status(ctx); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("core accepted a worker with the wrong key: %v", err)
	}

	if len(l.dp.callers) != 0 {
		t.Fatal("an unauthenticated call reached the datapath")
	}
}

func TestCommandsNeedADeadlineAndHonourIt(t *testing.T) {
	l := newTestLink(t)
	c := l.dial(t, "epoch")

	ctx := metadata.AppendToOutgoingContext(t.Context(), epochHeader, "epoch")
	if _, err := c.up.GetStatus(ctx, &emptypb.Empty{}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("call without a deadline: %v", err)
	}

	noEpoch, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	if _, err := c.up.GetStatus(noEpoch, &emptypb.Empty{}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("call without an epoch: %v", err)
	}

	l.dp.block = make(chan error, 1)

	short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	if _, err := c.Establish(short, &models.EstablishRequest{SEID: 1}); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("timed-out establishment: %v", err)
	}

	select {
	case err := <-l.dp.block:
		if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			t.Fatalf("worker saw %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the caller's deadline never reached the worker")
	}
}

func TestAssociationCarriesReportsBothWays(t *testing.T) {
	ctx := t.Context()
	l := newTestLink(t)
	c := l.dial(t, "epoch")
	reporter := &fakeReporter{downlinks: make(chan *models.DownlinkDataReport, 1)}

	a, st, err := c.Associate(ctx, 3*time.Minute, reporter)
	if err != nil || st.Name != "edge" || !st.Shared {
		t.Fatalf("associate: %+v %v", st, err)
	}

	l.dp.mu.Lock()
	link, grace := l.dp.link, l.dp.grace
	l.dp.mu.Unlock()

	if grace != 3*time.Minute {
		t.Fatalf("disconnected limit %v", grace)
	}

	want := &models.DownlinkDataReport{SEID: 9, PDRID: 2, QFI: 1}
	if err := link.Downlink(ctx, want); err != nil || !reflect.DeepEqual(<-reporter.downlinks, want) {
		t.Fatalf("downlink report: %v", err)
	}

	reporter.fail = models.ErrSessionNotFound
	if err := link.Downlink(ctx, want); !errors.Is(err, models.ErrSessionNotFound) {
		t.Fatalf("report outcome: %v", err)
	}

	<-reporter.downlinks

	link.Close()

	select {
	case <-a.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the core did not notice the worker closing the association")
	}

	select {
	case <-l.dp.detached:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker did not detach the closed association")
	}

	if err := link.Downlink(ctx, want); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("report on a closed association: %v", err)
	}
}

type associationTestStream struct {
	pb.UserPlane_AssociateServer
	ctx       context.Context
	requests  chan *pb.AssociateRequest
	responses chan *pb.AssociateResponse
}

func (s *associationTestStream) Context() context.Context { return s.ctx }

func (s *associationTestStream) Recv() (*pb.AssociateRequest, error) {
	if request, ok := <-s.requests; ok {
		return request, nil
	}

	return nil, io.EOF
}

func (s *associationTestStream) Send(response *pb.AssociateResponse) error {
	s.responses <- response
	return nil
}

type attachingDatapath struct {
	Datapath
	attached     chan ControllerLink
	finishAttach <-chan struct{}
}

func (d attachingDatapath) Attach(c Controller, grace time.Duration, link ControllerLink) (Status, error) {
	d.attached <- link

	<-d.finishAttach

	return d.Datapath.Attach(c, grace, link)
}

func TestAssociationSendsAcceptanceBeforeEarlyReports(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cert := &x509.Certificate{RawSubjectPublicKeyInfo: []byte("test controller")}
		ctx := peer.NewContext(t.Context(), &peer.Peer{
			AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}},
		})

		stream := &associationTestStream{
			ctx:       ctx,
			requests:  make(chan *pb.AssociateRequest, 1),
			responses: make(chan *pb.AssociateResponse, 2),
		}
		defer close(stream.requests)

		attached := make(chan ControllerLink)

		finishAttach := make(chan struct{}, 1)
		defer close(finishAttach)

		dp := attachingDatapath{Datapath: &fakeDatapath{detached: make(chan struct{})}, attached: attached, finishAttach: finishAttach}
		server := &userPlaneServer{dp: dp}

		stream.requests <- &pb.AssociateRequest{Body: &pb.AssociateRequest_Hello{Hello: &pb.Hello{ControllerEpoch: "epoch", DisconnectedLimit: durationpb.New(time.Minute)}}}

		go func() { _ = server.Associate(stream) }()

		link := <-attached
		want := &models.DownlinkDataReport{SEID: 9, PDRID: 2, QFI: 1}
		reported := make(chan error, 1)

		go func() { reported <- link.Downlink(ctx, want) }()

		synctest.Wait()

		select {
		case response := <-stream.responses:
			t.Fatalf("sent a response before attachment finished: %v", response)
		default:
		}

		canceled, cancel := context.WithCancel(ctx)
		cancel()

		if err := link.Downlink(canceled, want); !errors.Is(err, context.Canceled) || errors.Is(err, ErrOutcomeUnknown) {
			t.Fatalf("canceled report before acceptance: %v", err)
		}

		finishAttach <- struct{}{}

		if first := <-stream.responses; first.GetAccepted().GetName() != "edge" {
			t.Fatalf("first response was not the acceptance: %v", first)
		}

		report := (<-stream.responses).GetReport()

		got, err := downlinkFromPB(report.GetDownlink())
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("early report = %+v, %v; want %+v", got, err, want)
		}

		stream.requests <- &pb.AssociateRequest{Body: &pb.AssociateRequest_Ack{Ack: &pb.ReportAck{Id: report.GetId()}}}

		if err := <-reported; err != nil {
			t.Fatalf("early report was not acknowledged: %v", err)
		}
	})
}

func TestAssociationRequiresAValidHello(t *testing.T) {
	l := newTestLink(t)
	c := l.dial(t, "epoch")

	stream, err := c.up.Associate(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if err := stream.Send(&pb.AssociateRequest{Body: &pb.AssociateRequest_Hello{Hello: &pb.Hello{ControllerEpoch: "epoch", DisconnectedLimit: durationpb.New(0)}}}); err != nil {
		t.Fatal(err)
	}

	if _, err := stream.Recv(); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("hello without a disconnected limit: %v", err)
	}
}
