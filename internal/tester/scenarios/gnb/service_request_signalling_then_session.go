// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package gnb

import (
	"context"
	"fmt"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/tester/gnb"
	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/spf13/pflag"
)

func init() {
	scenarios.Register(scenarios.Scenario{
		Name:      "gnb/service_request/signalling_then_session",
		BindFlags: func(fs *pflag.FlagSet) any { return struct{}{} },
		Run: func(ctx context.Context, env scenarios.Env, params any) error {
			return runServiceRequestSignallingThenSession(ctx, env, params)
		},
		Fixture: fixtureServiceRequestSignalling,
	})
}

func runServiceRequestSignallingThenSession(_ context.Context, env scenarios.Env, _ any) error {
	gNodeB, err := startGNB(env)
	if err != nil {
		return err
	}

	defer gNodeB.Close()

	gNodeB.OmitUEContextRequest = true

	newUE, err := newSignallingOnlyUE(gNodeB, scenarios.DefaultIMSI[5:], scenarios.DefaultKey, scenarios.DefaultOPC, scenarios.DefaultSequenceNumber, env.PDUSessionType())
	if err != nil {
		return fmt.Errorf("could not create UE: %v", err)
	}

	ranUENGAPID := int64(scenarios.DefaultRANUENGAPID)

	gNodeB.AddUE(ranUENGAPID, newUE)

	if err := gNodeB.RegisterWithoutSession(newUE, ranUENGAPID, registrationTimeout); err != nil {
		return fmt.Errorf("initial registration procedure failed: %v", err)
	}

	for range 2 {
		if err := gNodeB.ReleaseContext(newUE, ranUENGAPID, nil, gnb.CauseUserInactivity, releaseTimeout); err != nil {
			return fmt.Errorf("UEContextReleaseProcedure failed: %v", err)
		}

		if err := gNodeB.ServiceRequestSignalling(newUE, ranUENGAPID, registrationTimeout); err != nil {
			return fmt.Errorf("signalling service request procedure failed: %v", err)
		}

		if _, err := gNodeB.EstablishPDUSession(newUE, ranUENGAPID, scenarios.DefaultPDUSessionID, scenarios.DefaultDNN,
			models.Snssai{Sst: scenarios.DefaultSST, Sd: scenarios.DefaultSD}, registrationTimeout); err != nil {
			return fmt.Errorf("PDU session establishment after a signalling service request failed: %v", err)
		}

		if err := gNodeB.ReleasePDUSession(newUE, ranUENGAPID, scenarios.DefaultPDUSessionID, releaseTimeout); err != nil {
			return fmt.Errorf("UE-requested PDU session release failed: %v", err)
		}
	}

	if err := gNodeB.Deregister(newUE, ranUENGAPID, releaseTimeout); err != nil {
		return fmt.Errorf("DeregistrationProcedure failed: %v", err)
	}

	return nil
}
