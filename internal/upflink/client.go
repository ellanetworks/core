// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upflink

import (
	"context"
	"crypto/tls"
	"errors"
	"sync"
	"time"

	"github.com/ellanetworks/core/internal/models"
	pb "github.com/ellanetworks/core/internal/upflink/upflinkpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	callTimeout     = 10 * time.Second
	reportsInFlight = 64
)

type Client struct {
	conn  *grpc.ClientConn
	up    pb.UserPlaneClient
	epoch string
}

func Dial(address string, t *tls.Config, epoch string) (*Client, error) {
	conn, err := grpc.NewClient("passthrough:///"+address,
		grpc.WithTransportCredentials(credentials.NewTLS(t)),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 10 * time.Second, Timeout: 5 * time.Second, PermitWithoutStream: true}),
	)
	if err != nil {
		return nil, err
	}

	return &Client{conn: conn, up: pb.NewUserPlaneClient(conn), epoch: epoch}, nil
}

func (c *Client) Close() error { return c.conn.Close() }

func (c *Client) outgoing(ctx context.Context) (context.Context, context.CancelFunc) {
	cancel := context.CancelFunc(func() {})
	if _, ok := ctx.Deadline(); !ok {
		ctx, cancel = context.WithTimeout(ctx, callTimeout)
	}

	return metadata.AppendToOutgoingContext(ctx, epochHeader, c.epoch), cancel
}

func (c *Client) Status(ctx context.Context) (Status, error) {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	m, err := c.up.GetStatus(ctx, &emptypb.Empty{})
	if err != nil {
		return Status{}, fromStatus(err, false)
	}

	return statusFromPB(m)
}

func (c *Client) UpdateControllers(ctx context.Context, set ControllerSet) error {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	_, err := c.up.UpdateControllers(ctx, controllersToPB(set))

	return fromStatus(err, true)
}

func (c *Client) BeginSettings(ctx context.Context) error {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	_, err := c.up.BeginSettings(ctx, &emptypb.Empty{})

	return fromStatus(err, true)
}

func (c *Client) ApplySettings(ctx context.Context, nat, flowAccounting bool) error {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	_, err := c.up.ApplySettings(ctx, &pb.DatapathSettings{Nat: nat, FlowAccounting: flowAccounting})

	return fromStatus(err, true)
}

func (c *Client) UpdateFilters(ctx context.Context, policy string, direction models.Direction, rules []models.FilterRule) error {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	_, err := c.up.UpdateFilters(ctx, filtersToPB(policy, direction, rules))

	return fromStatus(err, true)
}

func (c *Client) CommitSettings(ctx context.Context) error {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	_, err := c.up.CommitSettings(ctx, &emptypb.Empty{})

	return fromStatus(err, true)
}

func (c *Client) Establish(ctx context.Context, r *models.EstablishRequest) (*models.EstablishResponse, error) {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	m, err := c.up.Establish(ctx, establishToPB(r))
	if err != nil {
		return nil, fromStatus(err, true)
	}

	return establishResponseFromPB(m)
}

func (c *Client) Modify(ctx context.Context, r *models.ModifyRequest) (*models.ModifyResponse, error) {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	m, err := c.up.Modify(ctx, modifyToPB(r))
	if err != nil {
		return nil, fromStatus(err, true)
	}

	return modifyResponseFromPB(m)
}

func (c *Client) Delete(ctx context.Context, seid uint64) ([]models.UsageReport, error) {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	m, err := c.up.Delete(ctx, &pb.SessionRef{Seid: seid})
	if err != nil {
		return nil, fromStatus(err, true)
	}

	return usageFromPB(m.GetUsage())
}

func (c *Client) QueryUsage(ctx context.Context, seid uint64, trigger models.UsageReportTrigger) ([]models.UsageReport, error) {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	m, err := c.up.QueryUsage(ctx, &pb.QueryUsageRequest{Seid: seid, Trigger: usageTriggerToPB(trigger)})
	if err != nil {
		return nil, fromStatus(err, true)
	}

	return usageFromPB(m.GetUsage())
}

func (c *Client) SuppressDownlinkNotification(ctx context.Context, seid uint64) error {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	_, err := c.up.SuppressDownlinkNotification(ctx, &pb.SessionRef{Seid: seid})

	return fromStatus(err, true)
}

func (c *Client) ClearDownlinkNotification(ctx context.Context, seid uint64) error {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	_, err := c.up.ClearDownlinkNotification(ctx, &pb.SessionRef{Seid: seid})

	return fromStatus(err, true)
}

func (c *Client) RegisterIPv6(ctx context.Context, r *models.IPv6SessionRegistration) error {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	_, err := c.up.RegisterIPv6(ctx, ipv6ToPB(r))

	return fromStatus(err, true)
}

func (c *Client) UnregisterIPv6(ctx context.Context, seid uint64, teid uint32) error {
	ctx, cancel := c.outgoing(ctx)
	defer cancel()

	_, err := c.up.UnregisterIPv6(ctx, &pb.UnregisterIPv6Request{Seid: seid, UplinkTeid: teid})

	return fromStatus(err, true)
}

type Association struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

func (a *Association) Done() <-chan struct{} { return a.done }

func (a *Association) Err() error {
	<-a.done
	return a.err
}

func (a *Association) Close() {
	a.cancel()
	<-a.done
}

func (c *Client) Associate(ctx context.Context, grace time.Duration, r Reporter) (*Association, Status, error) {
	ctx, cancel := context.WithCancel(ctx)

	stream, err := c.up.Associate(ctx)
	if err != nil {
		cancel()
		return nil, Status{}, fromStatus(err, false)
	}

	if err := stream.Send(&pb.AssociateRequest{Body: &pb.AssociateRequest_Hello{Hello: &pb.Hello{ControllerEpoch: c.epoch, DisconnectedLimit: durationpb.New(grace)}}}); err != nil {
		cancel()
		return nil, Status{}, fromStatus(err, false)
	}

	first, err := stream.Recv()
	if err != nil {
		cancel()
		return nil, Status{}, fromStatus(err, false)
	}

	accepted := first.GetAccepted()
	if accepted == nil {
		cancel()
		return nil, Status{}, status.Error(codes.Internal, "the UPF did not accept the association")
	}

	st, err := statusFromPB(accepted)
	if err != nil {
		cancel()
		return nil, Status{}, err
	}

	a := &Association{cancel: cancel, done: make(chan struct{})}

	go func() {
		defer close(a.done)

		a.err = receiveReports(ctx, stream, r)

		cancel()
	}()

	return a, st, nil
}

func receiveReports(ctx context.Context, stream pb.UserPlane_AssociateClient, r Reporter) error {
	var (
		wg     sync.WaitGroup
		sendMu sync.Mutex
	)

	defer wg.Wait()

	slots := make(chan struct{}, reportsInFlight)

	for {
		m, err := stream.Recv()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}

			return fromStatus(err, false)
		}

		report := m.GetReport()
		if report == nil {
			return status.Error(codes.InvalidArgument, "only reports may follow the association acceptance")
		}

		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}

		wg.Go(func() {
			defer func() { <-slots }()

			ack := &pb.ReportAck{Id: report.GetId()}

			if err := handleReport(ctx, report, r); err != nil {
				reason, _, _ := reasonOf(err)
				ack.Reason, ack.Message = reason, err.Error()
			}

			sendMu.Lock()
			defer sendMu.Unlock()

			_ = stream.Send(&pb.AssociateRequest{Body: &pb.AssociateRequest_Ack{Ack: ack}})
		})
	}
}

func handleReport(ctx context.Context, m *pb.Report, r Reporter) error {
	switch body := m.GetBody().(type) {
	case *pb.Report_Downlink:
		report, err := downlinkFromPB(body.Downlink)
		if err != nil {
			return err
		}

		return r.Downlink(ctx, report)
	case *pb.Report_ErrorIndication:
		report, err := errorIndicationFromPB(body.ErrorIndication)
		if err != nil {
			return err
		}

		return r.ErrorIndication(ctx, report)
	case *pb.Report_Flows:
		flows, err := flowsFromPB(body.Flows)
		if err != nil {
			return err
		}

		return r.Flows(ctx, flows)
	case *pb.Report_Cleaned:
		return r.Cleaned(ctx, body.Cleaned.GetSeid())
	case *pb.Report_Availability:
		st, err := statusFromPB(body.Availability)
		if err != nil {
			return err
		}

		return r.Availability(ctx, st)
	default:
		return errors.New("unknown UPF report")
	}
}
