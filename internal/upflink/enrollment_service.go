// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upflink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/ellanetworks/core/internal/logger"
	pb "github.com/ellanetworks/core/internal/upflink/upflinkpb"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

const maxAddressLength = 255

type Registration struct {
	Name, Fingerprint, Address string
	InvitationDigest           []byte
}

type Registrar interface {
	Register(ctx context.Context, r Registration) (ControllerSet, error)
}

func ValidControlAddress(address string) error {
	if len(address) > maxAddressLength {
		return fmt.Errorf("UPF control address exceeds %d characters", maxAddressLength)
	}

	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("invalid UPF control address %q: %w", address, err)
	}

	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || host == "" {
		return fmt.Errorf("invalid UPF control address %q (expected host:port)", address)
	}

	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		return fmt.Errorf("UPF control address %q is not reachable by cores", address)
	}

	return nil
}

func ServeEnrollment(ctx context.Context, l net.Listener, t *tls.Config, r Registrar) error {
	rejections := logger.SmfLog.WithOptions(zap.WrapCore(func(c zapcore.Core) zapcore.Core {
		return zapcore.NewSamplerWithOptions(c, time.Minute, 5, 0)
	}))

	gs := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(t)),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 10 * time.Second}),
	)
	pb.RegisterEnrollmentServer(gs, &enrollmentServer{registrar: r, log: rejections})

	stop := context.AfterFunc(ctx, gs.Stop)
	defer stop()

	logger.SmfLog.Info("Listening for UPF enrollment", zap.Stringer("listen", l.Addr()))

	if err := gs.Serve(l); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}

	return nil
}

type enrollmentServer struct {
	pb.UnimplementedEnrollmentServer
	registrar Registrar
	log       *zap.Logger
}

func (s *enrollmentServer) Register(ctx context.Context, m *pb.RegisterRequest) (*pb.RegisterResponse, error) {
	p, _ := peer.FromContext(ctx)
	log := s.log.With(zap.String("upf", m.GetName()))

	if p != nil {
		log = log.With(zap.Stringer("peer", p.Addr))
	}

	reg, err := registrationFrom(ctx, m)
	if err != nil {
		log.Warn("UPF registration rejected", zap.Error(err))
		return nil, err
	}

	set, err := s.registrar.Register(ctx, reg)
	if err != nil {
		log.Warn("UPF registration rejected", zap.Error(err))
		return nil, toStatus(err)
	}

	return &pb.RegisterResponse{Controllers: controllersToPB(set)}, nil
}

func registrationFrom(ctx context.Context, m *pb.RegisterRequest) (Registration, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return Registration{}, status.Error(codes.Unauthenticated, "no UPF peer")
	}

	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.PeerCertificates) == 0 {
		return Registration{}, status.Error(codes.Unauthenticated, "no UPF client certificate")
	}

	leaf := info.State.PeerCertificates[0]
	if err := checkLeaf(leaf, x509.ExtKeyUsageClientAuth); err != nil {
		return Registration{}, status.Error(codes.Unauthenticated, "invalid UPF client certificate")
	}

	name := m.GetName()
	if !ValidName(name) {
		return Registration{}, status.Errorf(codes.InvalidArgument, "invalid UPF name %q", name)
	}

	if ip := net.ParseIP(name); ip != nil {
		if !slices.ContainsFunc(leaf.IPAddresses, ip.Equal) {
			return Registration{}, status.Errorf(codes.PermissionDenied, "UPF name %q does not match the worker certificate", name)
		}
	} else if !slices.Contains(leaf.DNSNames, name) {
		return Registration{}, status.Errorf(codes.PermissionDenied, "UPF name %q does not match the worker certificate", name)
	}

	if err := ValidControlAddress(m.GetControlAddress()); err != nil {
		return Registration{}, status.Error(codes.InvalidArgument, err.Error())
	}

	reg := Registration{Name: name, Fingerprint: publicKeyPin(leaf), Address: m.GetControlAddress()}

	if token := m.GetInvitation(); token != "" {
		if len(token) > tokenLimit {
			return Registration{}, toStatus(ErrInvalidInvitation)
		}

		reg.InvitationDigest = TokenDigest(token)
	}

	return reg, nil
}

func Register(ctx context.Context, endpoint string, t *tls.Config, name, address, token string) (ControllerSet, string, error) {
	var corePin atomic.Pointer[string]

	verified := t.Clone()
	verify := verified.VerifyConnection
	verified.VerifyConnection = func(s tls.ConnectionState) error {
		if err := verify(s); err != nil {
			return err
		}

		pin := publicKeyPin(s.PeerCertificates[0])
		corePin.Store(&pin)

		return nil
	}

	conn, err := grpc.NewClient("passthrough:///"+endpoint, grpc.WithTransportCredentials(credentials.NewTLS(verified)))
	if err != nil {
		return ControllerSet{}, "", err
	}
	defer func() { _ = conn.Close() }()

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	res, err := pb.NewEnrollmentClient(conn).Register(ctx, &pb.RegisterRequest{Name: name, Invitation: token, ControlAddress: address})
	if err != nil {
		return ControllerSet{}, "", fromStatus(err, true)
	}

	set, err := controllersFromPB(res.GetControllers())
	if err != nil {
		return ControllerSet{}, "", err
	}

	pin := corePin.Load()
	if pin == nil {
		return ControllerSet{}, "", errors.New("no verified core identity")
	}

	return set, *pin, nil
}
