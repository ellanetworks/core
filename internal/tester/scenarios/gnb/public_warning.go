// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package gnb

import (
	"context"
	"fmt"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/ellanetworks/core/ngap"
	"github.com/spf13/pflag"
)

const (
	publicWarningTimeout   = 10 * time.Second
	publicWarningQuietTime = 2 * time.Second
)

func init() {
	scenarios.Register(scenarios.Scenario{
		Name:      "gnb/public_warning",
		BindFlags: func(fs *pflag.FlagSet) any { return struct{}{} },
		Run:       runPublicWarning,
		Fixture:   func(_ scenarios.Env) scenarios.FixtureSpec { return scenarios.FixtureSpec{} },
	})
}

func runPublicWarning(ctx context.Context, env scenarios.Env, _ any) error {
	cl, err := client.New(&client.Config{BaseURL: env.APIAddress})
	if err != nil {
		return fmt.Errorf("create core client: %w", err)
	}

	cl.SetToken(env.APIToken)

	g, err := startGNB(env)
	if err != nil {
		return err
	}

	defer g.Close()

	created, err := cl.CreateWarning(ctx, &client.CreateWarningOptions{
		MessageIdentifier: 4352,
		RepetitionPeriod:  10,
	})
	if err != nil {
		return fmt.Errorf("create warning: %w", err)
	}

	defer func() { _ = cl.CancelWarning(context.Background(), created.ID) }()

	warning, err := cl.GetWarning(ctx, created.ID)
	if err != nil {
		return fmt.Errorf("get warning: %w", err)
	}

	req, err := g.WaitForWriteReplaceWarningRequest(publicWarningTimeout)
	if err != nil {
		return fmt.Errorf("await Write-Replace Warning Request: %w", err)
	}

	if err := checkWriteReplaceWarning(req, warning, false); err != nil {
		return err
	}

	if err := g.SendWriteReplaceWarningResponse(req); err != nil {
		return err
	}

	if err := g.SendPWSRestartIndication(); err != nil {
		return err
	}

	reload, err := g.WaitForWriteReplaceWarningRequest(publicWarningTimeout)
	if err != nil {
		return fmt.Errorf("await Write-Replace Warning Request after PWS restart: %w", err)
	}

	if err := checkWriteReplaceWarning(reload, warning, true); err != nil {
		return fmt.Errorf("after PWS restart: %w", err)
	}

	if err := g.SendWriteReplaceWarningResponse(reload); err != nil {
		return err
	}

	if err := g.SendPWSRestartIndication(); err != nil {
		return err
	}

	if _, err := g.WaitForWriteReplaceWarningRequest(publicWarningQuietTime); err == nil {
		return fmt.Errorf("AMF reloaded warnings for a duplicate PWS Restart Indication")
	}

	if err := cl.CancelWarning(ctx, created.ID); err != nil {
		return fmt.Errorf("cancel warning: %w", err)
	}

	cancel, err := g.WaitForPWSCancelRequest(publicWarningTimeout)
	if err != nil {
		return fmt.Errorf("await PWS Cancel Request: %w", err)
	}

	if uint16(cancel.MessageIdentifier) != warning.MessageIdentifier || uint16(cancel.SerialNumber) != warning.SerialNumber {
		return fmt.Errorf("PWS Cancel Request names %d/%#04x, want %d/%#04x", cancel.MessageIdentifier, cancel.SerialNumber, warning.MessageIdentifier, warning.SerialNumber)
	}

	if cancel.WarningAreaList != nil {
		return fmt.Errorf("PWS Cancel Request carries a warning area list for a warning sent to every radio")
	}

	return g.SendPWSCancelResponse(cancel)
}

func checkWriteReplaceWarning(req *ngap.WriteReplaceWarningRequest, w *client.Warning, reload bool) error {
	if uint16(req.MessageIdentifier) != w.MessageIdentifier || uint16(req.SerialNumber) != w.SerialNumber {
		return fmt.Errorf("Write-Replace Warning Request names %d/%#04x, want %d/%#04x", req.MessageIdentifier, req.SerialNumber, w.MessageIdentifier, w.SerialNumber)
	}

	if req.RepetitionPeriod != 10 || req.NumberOfBroadcastsRequested != 0 || req.ConcurrentWarningMessageInd == nil {
		return fmt.Errorf("unexpected broadcast parameters %d/%d/%v", req.RepetitionPeriod, req.NumberOfBroadcastsRequested, req.ConcurrentWarningMessageInd)
	}

	if req.WarningType == nil || req.WarningType[0] != 0x01 || req.WarningType[1] != 0x80 {
		return fmt.Errorf("warning type %v, want earthquake with user alert and popup", req.WarningType)
	}

	if req.DataCodingScheme != nil || len(req.WarningMessageContents) != 0 {
		return fmt.Errorf("ETWS primary notification carries contents")
	}

	if !reload {
		if req.WarningAreaList != nil {
			return fmt.Errorf("warning for every radio carries a warning area list")
		}

		return nil
	}

	if req.WarningAreaList == nil || req.WarningAreaList.NRCGIListForWarning == nil || len(*req.WarningAreaList.NRCGIListForWarning) != 1 {
		return fmt.Errorf("reload warning area list %+v, want the restarted NR cell", req.WarningAreaList)
	}

	return nil
}
