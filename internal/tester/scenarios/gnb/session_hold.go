// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package gnb

import (
	"context"
	"fmt"

	"github.com/ellanetworks/core/internal/tester/gnb"
	"github.com/ellanetworks/core/internal/tester/logger"
	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/spf13/pflag"
	"go.uber.org/zap"
)

const sessionHoldIMSI = "001017271246590"

type sessionHoldParams struct {
	imsi, gnbID, upf, tunnel string
	expectRelease            bool
}

func init() {
	scenarios.Register(scenarios.Scenario{
		Name: "gnb/session_hold",
		BindFlags: func(fs *pflag.FlagSet) any {
			p := new(sessionHoldParams)
			fs.StringVar(&p.imsi, "imsi", sessionHoldIMSI, "subscriber IMSI")
			fs.StringVar(&p.gnbID, "gnb-id", scenarios.DefaultGNBID, "gNB ID")
			fs.StringVar(&p.upf, "expected-upf", "", "expected UPF N3 address in the RAN setup")
			fs.StringVar(&p.tunnel, "tunnel", "", "create a TUN interface for traffic during the hold")
			fs.BoolVar(&p.expectRelease, "expect-release", false, "require a network-initiated session release before shutdown")

			return p
		},
		Run: func(ctx context.Context, env scenarios.Env, params any) error {
			return runSessionHold(ctx, env, params.(*sessionHoldParams))
		},
		Fixture: func(_ scenarios.Env) scenarios.FixtureSpec {
			return scenarios.FixtureSpec{
				Subscribers: []scenarios.SubscriberSpec{
					scenarios.DefaultSubscriberWith(sessionHoldIMSI, ""),
				},
			}
		},
	})
}

// runSessionHold holds the PDU session and its IP lease open until ctx is
// cancelled so external tests can observe the BGP route advertisement before tear-down.
func runSessionHold(ctx context.Context, env scenarios.Env, p *sessionHoldParams) error {
	if len(p.imsi) != 15 {
		return fmt.Errorf("IMSI must have 15 digits")
	}

	gNodeB, err := startGNBWithID(env, p.gnbID)
	if err != nil {
		return err
	}

	defer gNodeB.Close()

	newUE, err := newDefaultUE(gNodeB, p.imsi[5:], scenarios.DefaultKey, scenarios.DefaultOPC, scenarios.DefaultSequenceNumber, env.PDUSessionType())
	if err != nil {
		return fmt.Errorf("could not create UE: %v", err)
	}

	ranUENGAPID := int64(scenarios.DefaultRANUENGAPID)
	gNodeB.AddUE(ranUENGAPID, newUE)

	registration, err := gNodeB.Register(newUE, ranUENGAPID, scenarios.DefaultPDUSessionID, registrationTimeout)
	if err != nil {
		return fmt.Errorf("initial registration failed: %v", err)
	}

	session := registration.Session
	if p.upf != "" && session.UpfAddress != p.upf {
		return fmt.Errorf("RAN received UPF N3 address %q, want %q", session.UpfAddress, p.upf)
	}

	if p.tunnel != "" {
		opts := &gnb.TunnelOpts{
			UpfAddress: session.UpfAddress, TunInterfaceName: p.tunnel,
			ULTEID: session.ULTEID, DLTEID: session.DLTEID, MTU: session.MTU, QFI: session.QFI,
		}
		if session.UEIPv4 != "" {
			opts.UEIPv4 = session.UEIPv4 + "/32"
		}

		if session.UEIPv6 != "" {
			opts.UEIPv6 = session.UEIPv6 + "/64"
		}

		if err := gNodeB.AddTunnel(opts); err != nil {
			return fmt.Errorf("add traffic tunnel: %w", err)
		}

		defer gNodeB.CloseTunnel(session.DLTEID)
	}

	logger.Logger.Info("session established, holding until cancelled",
		zap.String("IMSI", p.imsi),
		zap.String("UE IP", session.UEIPv4),
	)

	<-ctx.Done()

	logger.Logger.Info("context cancelled, tearing down session",
		zap.String("IMSI", p.imsi),
	)

	if p.expectRelease {
		if err := gNodeB.AwaitPDUSessionRelease(ranUENGAPID, scenarios.DefaultPDUSessionID, releaseTimeout); err != nil {
			return fmt.Errorf("network did not release the RAN session: %w", err)
		}
	}

	if err := gNodeB.Deregister(newUE, ranUENGAPID, releaseTimeout); err != nil {
		logger.Logger.Warn("deregistration failed during teardown", zap.Error(err))
	}

	return nil
}
