// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upflink

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	pb "github.com/ellanetworks/core/internal/upflink/upflinkpb"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	epochHeader          = "ella-controller-epoch"
	reportTimeout        = 10 * time.Second
	maxConcurrentStreams = 256
)

type Controller struct{ Pin, Epoch string }

type Reporter interface {
	Downlink(ctx context.Context, r *models.DownlinkDataReport) error
	ErrorIndication(ctx context.Context, r *models.ErrorIndicationReport) error
	Flows(ctx context.Context, flows []*models.FlowReportRequest) error
	Cleaned(ctx context.Context, seid uint64) error
	Availability(ctx context.Context, s Status) error
}

type ControllerLink interface {
	Reporter
	Close()
}

type Datapath interface {
	Attach(c Controller, grace time.Duration, link ControllerLink) (Status, error)
	Detach(c Controller, link ControllerLink)
	Status(c Controller) (Status, error)
	UpdateControllers(c Controller, set ControllerSet) error
	BeginSettings(ctx context.Context, c Controller) error
	ApplySettings(ctx context.Context, c Controller, nat, flowAccounting bool) error
	UpdateFilters(ctx context.Context, c Controller, policy string, direction models.Direction, rules []models.FilterRule) error
	CommitSettings(ctx context.Context, c Controller) error
	Establish(ctx context.Context, c Controller, r *models.EstablishRequest) (*models.EstablishResponse, error)
	Modify(ctx context.Context, c Controller, r *models.ModifyRequest) (*models.ModifyResponse, error)
	Delete(ctx context.Context, c Controller, seid uint64) ([]models.UsageReport, error)
	QueryUsage(ctx context.Context, c Controller, seid uint64, trigger models.UsageReportTrigger) ([]models.UsageReport, error)
	SuppressDownlinkNotification(ctx context.Context, c Controller, seid uint64) error
	ClearDownlinkNotification(ctx context.Context, c Controller, seid uint64) error
	RegisterIPv6(ctx context.Context, c Controller, r *models.IPv6SessionRegistration) error
	UnregisterIPv6(ctx context.Context, c Controller, seid uint64, teid uint32) error
}

func peerPin(ctx context.Context) (string, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return "", status.Error(codes.Unauthenticated, "no UPF control peer")
	}

	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.PeerCertificates) == 0 {
		return "", status.Error(codes.Unauthenticated, "no verified controller certificate")
	}

	return publicKeyPin(info.State.PeerCertificates[0]), nil
}

type controllerKey struct{}

func controllerFrom(ctx context.Context) Controller {
	c, _ := ctx.Value(controllerKey{}).(Controller)
	return c
}

func identifyController(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	pin, err := peerPin(ctx)
	if err != nil {
		return nil, err
	}

	md, _ := metadata.FromIncomingContext(ctx)

	epochs := md.Get(epochHeader)
	if len(epochs) != 1 || epochs[0] == "" {
		return nil, status.Error(codes.InvalidArgument, "missing controller epoch")
	}

	if _, ok := ctx.Deadline(); !ok {
		return nil, status.Error(codes.InvalidArgument, "UPF commands require a deadline")
	}

	return handler(context.WithValue(ctx, controllerKey{}, Controller{Pin: pin, Epoch: epochs[0]}), req)
}

func ServeUserPlane(ctx context.Context, l net.Listener, t *tls.Config, dp Datapath) error {
	gs := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(t)),
		grpc.UnaryInterceptor(identifyController),
		grpc.MaxConcurrentStreams(maxConcurrentStreams),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 10 * time.Second, PermitWithoutStream: true}),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: 10 * time.Second, Timeout: 5 * time.Second}),
	)
	pb.RegisterUserPlaneServer(gs, &userPlaneServer{dp: dp})

	stop := context.AfterFunc(ctx, gs.Stop)
	defer stop()

	logger.UpfLog.Info("Listening for UPF controllers", zap.Stringer("listen", l.Addr()))

	if err := gs.Serve(l); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}

	return nil
}

type userPlaneServer struct {
	pb.UnimplementedUserPlaneServer
	dp Datapath
}

var empty = &emptypb.Empty{}

func done(err error) (*emptypb.Empty, error) {
	if err != nil {
		return nil, toStatus(err)
	}

	return empty, nil
}

func invalid(err error) error { return status.Error(codes.InvalidArgument, err.Error()) }

func (s *userPlaneServer) GetStatus(ctx context.Context, _ *emptypb.Empty) (*pb.Status, error) {
	st, err := s.dp.Status(controllerFrom(ctx))
	if err != nil {
		return nil, toStatus(err)
	}

	m, err := statusToPB(&st)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}

	return m, nil
}

func (s *userPlaneServer) UpdateControllers(ctx context.Context, m *pb.ControllerSet) (*emptypb.Empty, error) {
	set, err := controllersFromPB(m)
	if err != nil {
		return nil, invalid(err)
	}

	return done(s.dp.UpdateControllers(controllerFrom(ctx), set))
}

func (s *userPlaneServer) BeginSettings(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
	return done(s.dp.BeginSettings(ctx, controllerFrom(ctx)))
}

func (s *userPlaneServer) ApplySettings(ctx context.Context, m *pb.DatapathSettings) (*emptypb.Empty, error) {
	return done(s.dp.ApplySettings(ctx, controllerFrom(ctx), m.GetNat(), m.GetFlowAccounting()))
}

func (s *userPlaneServer) UpdateFilters(ctx context.Context, m *pb.UpdateFiltersRequest) (*emptypb.Empty, error) {
	policy, direction, rules, err := filtersFromPB(m)
	if err != nil {
		return nil, invalid(err)
	}

	return done(s.dp.UpdateFilters(ctx, controllerFrom(ctx), policy, direction, rules))
}

func (s *userPlaneServer) CommitSettings(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
	return done(s.dp.CommitSettings(ctx, controllerFrom(ctx)))
}

func (s *userPlaneServer) Establish(ctx context.Context, m *pb.EstablishRequest) (*pb.EstablishResponse, error) {
	r, err := establishFromPB(m)
	if err != nil {
		return nil, invalid(err)
	}

	res, err := s.dp.Establish(ctx, controllerFrom(ctx), r)
	if err != nil {
		return nil, toStatus(err)
	}

	return establishResponseToPB(res), nil
}

func (s *userPlaneServer) Modify(ctx context.Context, m *pb.ModifyRequest) (*pb.ModifyResponse, error) {
	r, err := modifyFromPB(m)
	if err != nil {
		return nil, invalid(err)
	}

	res, err := s.dp.Modify(ctx, controllerFrom(ctx), r)
	if err != nil {
		return nil, toStatus(err)
	}

	if res == nil {
		res = &models.ModifyResponse{}
	}

	return modifyResponseToPB(res), nil
}

func (s *userPlaneServer) Delete(ctx context.Context, m *pb.SessionRef) (*pb.UsageReports, error) {
	usage, err := s.dp.Delete(ctx, controllerFrom(ctx), m.GetSeid())
	if err != nil {
		return nil, toStatus(err)
	}

	return &pb.UsageReports{Usage: usageToPB(usage)}, nil
}

func (s *userPlaneServer) QueryUsage(ctx context.Context, m *pb.QueryUsageRequest) (*pb.UsageReports, error) {
	var d decoder

	trigger := d.usageTrigger(m.GetTrigger(), "trigger")
	if d.err != nil {
		return nil, invalid(d.err)
	}

	usage, err := s.dp.QueryUsage(ctx, controllerFrom(ctx), m.GetSeid(), trigger)
	if err != nil {
		return nil, toStatus(err)
	}

	return &pb.UsageReports{Usage: usageToPB(usage)}, nil
}

func (s *userPlaneServer) SuppressDownlinkNotification(ctx context.Context, m *pb.SessionRef) (*emptypb.Empty, error) {
	return done(s.dp.SuppressDownlinkNotification(ctx, controllerFrom(ctx), m.GetSeid()))
}

func (s *userPlaneServer) ClearDownlinkNotification(ctx context.Context, m *pb.SessionRef) (*emptypb.Empty, error) {
	return done(s.dp.ClearDownlinkNotification(ctx, controllerFrom(ctx), m.GetSeid()))
}

func (s *userPlaneServer) RegisterIPv6(ctx context.Context, m *pb.IPv6SessionRegistration) (*emptypb.Empty, error) {
	r, err := ipv6FromPB(m)
	if err != nil {
		return nil, invalid(err)
	}

	return done(s.dp.RegisterIPv6(ctx, controllerFrom(ctx), r))
}

func (s *userPlaneServer) UnregisterIPv6(ctx context.Context, m *pb.UnregisterIPv6Request) (*emptypb.Empty, error) {
	return done(s.dp.UnregisterIPv6(ctx, controllerFrom(ctx), m.GetSeid(), m.GetUplinkTeid()))
}

func (s *userPlaneServer) Associate(stream pb.UserPlane_AssociateServer) error {
	pin, err := peerPin(stream.Context())
	if err != nil {
		return err
	}

	first, err := stream.Recv()
	if err != nil {
		return err
	}

	hello := first.GetHello()
	if hello == nil || hello.GetControllerEpoch() == "" || hello.GetDisconnectedLimit().CheckValid() != nil || hello.GetDisconnectedLimit().AsDuration() <= 0 {
		return status.Error(codes.InvalidArgument, "the first association message must be a hello with an epoch and a positive disconnected limit")
	}

	c := Controller{Pin: pin, Epoch: hello.GetControllerEpoch()}
	link := newStreamLink(stream)

	st, err := s.dp.Attach(c, hello.GetDisconnectedLimit().AsDuration(), link)
	if err != nil {
		link.Close()
		return toStatus(err)
	}

	defer s.dp.Detach(c, link)
	defer link.Close()

	accepted, err := statusToPB(&st)
	if err != nil {
		return status.Error(codes.Internal, err.Error())
	}

	if err := link.send(&pb.AssociateResponse{Body: &pb.AssociateResponse_Accepted{Accepted: accepted}}); err != nil {
		return err
	}

	close(link.accepted)

	return link.run()
}

type streamLink struct {
	stream   pb.UserPlane_AssociateServer
	ctx      context.Context
	cancel   context.CancelFunc
	accepted chan struct{}
	sendMu   sync.Mutex
	mu       sync.Mutex
	pending  map[uint64]chan *pb.ReportAck
	next     atomic.Uint64
}

func newStreamLink(stream pb.UserPlane_AssociateServer) *streamLink {
	ctx, cancel := context.WithCancel(stream.Context())
	return &streamLink{stream: stream, ctx: ctx, cancel: cancel, accepted: make(chan struct{}), pending: map[uint64]chan *pb.ReportAck{}}
}

func (l *streamLink) Close() { l.cancel() }

func (l *streamLink) send(m *pb.AssociateResponse) error {
	l.sendMu.Lock()
	defer l.sendMu.Unlock()

	return l.stream.Send(m)
}

func (l *streamLink) run() error {
	failed := make(chan error, 1)

	go func() {
		for {
			m, err := l.stream.Recv()
			if err != nil {
				failed <- err
				return
			}

			ack := m.GetAck()
			if ack == nil {
				failed <- status.Error(codes.InvalidArgument, "only report acknowledgements may follow the hello")
				return
			}

			l.mu.Lock()
			ch := l.pending[ack.GetId()]
			delete(l.pending, ack.GetId())
			l.mu.Unlock()

			if ch != nil {
				ch <- ack
			}
		}
	}()

	select {
	case err := <-failed:
		return err
	case <-l.ctx.Done():
		return status.Error(codes.Aborted, "association closed by the UPF")
	}
}

func (l *streamLink) report(ctx context.Context, r *pb.Report) error {
	ctx, cancel := context.WithTimeout(ctx, reportTimeout)
	defer cancel()

	select {
	case <-l.accepted:
	case <-l.ctx.Done():
		return ErrDisconnected
	case <-ctx.Done():
		return ctx.Err()
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	r.Id = l.next.Add(1)
	ch := make(chan *pb.ReportAck, 1)

	l.mu.Lock()
	l.pending[r.Id] = ch
	l.mu.Unlock()

	defer func() {
		l.mu.Lock()
		delete(l.pending, r.Id)
		l.mu.Unlock()
	}()

	if l.ctx.Err() != nil {
		return ErrDisconnected
	}

	if err := l.send(&pb.AssociateResponse{Body: &pb.AssociateResponse_Report{Report: r}}); err != nil {
		return errors.Join(ErrDisconnected, err)
	}

	select {
	case ack := <-ch:
		if ack.GetReason() == "" && ack.GetMessage() == "" {
			return nil
		}

		return errorForReason(ack.GetReason(), ack.GetMessage())
	case <-ctx.Done():
		return errors.Join(ErrOutcomeUnknown, ctx.Err())
	case <-l.ctx.Done():
		return errors.Join(ErrOutcomeUnknown, ErrDisconnected)
	}
}

func (l *streamLink) Downlink(ctx context.Context, r *models.DownlinkDataReport) error {
	return l.report(ctx, &pb.Report{Body: &pb.Report_Downlink{Downlink: downlinkToPB(r)}})
}

func (l *streamLink) ErrorIndication(ctx context.Context, r *models.ErrorIndicationReport) error {
	return l.report(ctx, &pb.Report{Body: &pb.Report_ErrorIndication{ErrorIndication: errorIndicationToPB(r)}})
}

func (l *streamLink) Flows(ctx context.Context, flows []*models.FlowReportRequest) error {
	return l.report(ctx, &pb.Report{Body: &pb.Report_Flows{Flows: flowsToPB(flows)}})
}

func (l *streamLink) Cleaned(ctx context.Context, seid uint64) error {
	return l.report(ctx, &pb.Report{Body: &pb.Report_Cleaned{Cleaned: &pb.SessionRef{Seid: seid}}})
}

func (l *streamLink) Availability(ctx context.Context, s Status) error {
	m, err := statusToPB(&s)
	if err != nil {
		return err
	}

	return l.report(ctx, &pb.Report{Body: &pb.Report_Availability{Availability: m}})
}
