// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"context"
	"fmt"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/ellanetworks/core/s1ap"
	"github.com/spf13/pflag"
)

const (
	publicWarningTimeout   = 10 * time.Second
	publicWarningQuietTime = 2 * time.Second
)

func init() {
	scenarios.Register(scenarios.Scenario{
		Name:      "s1enb/public_warning",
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

	e, err := startENB(env)
	if err != nil {
		return fmt.Errorf("start eNB: %w", err)
	}

	defer func() { _ = e.Close() }()

	created, err := cl.CreateWarning(ctx, &client.CreateWarningOptions{
		MessageIdentifier: 4370,
		Text:              "Ella Core public warning test",
		RepetitionPeriod:  5000,
		TrackingAreas:     []client.WarningTrackingArea{{Mcc: scenarios.DefaultMCC, Mnc: scenarios.DefaultMNC, Tac: scenarios.DefaultTAC}},
	})
	if err != nil {
		return fmt.Errorf("create warning: %w", err)
	}

	defer func() { _ = cl.CancelWarning(context.Background(), created.ID) }()

	warning, err := cl.GetWarning(ctx, created.ID)
	if err != nil {
		return fmt.Errorf("get warning: %w", err)
	}

	req, err := e.WaitForWriteReplaceWarningRequest(publicWarningTimeout)
	if err != nil {
		return fmt.Errorf("await Write-Replace Warning Request: %w", err)
	}

	if err := checkWriteReplaceWarning(req, warning); err != nil {
		return err
	}

	if err := e.SendWriteReplaceWarningResponse(req); err != nil {
		return err
	}

	if err := e.SendPWSRestartIndication(); err != nil {
		return err
	}

	reload, err := e.WaitForWriteReplaceWarningRequest(publicWarningTimeout)
	if err != nil {
		return fmt.Errorf("await Write-Replace Warning Request after PWS restart: %w", err)
	}

	if err := checkWriteReplaceWarning(reload, warning); err != nil {
		return fmt.Errorf("after PWS restart: %w", err)
	}

	if err := e.SendWriteReplaceWarningResponse(reload); err != nil {
		return err
	}

	if err := e.SendPWSRestartIndication(); err != nil {
		return err
	}

	if _, err := e.WaitForWriteReplaceWarningRequest(publicWarningQuietTime); err == nil {
		return fmt.Errorf("MME reloaded warnings for a duplicate PWS Restart Indication")
	}

	late, err := startENBOn(env, env.FirstCore(), 1, false)
	if err != nil {
		return fmt.Errorf("start second eNB: %w", err)
	}

	sync, err := late.WaitForWriteReplaceWarningRequest(publicWarningTimeout)
	if err != nil {
		_ = late.Close()

		return fmt.Errorf("await Write-Replace Warning Request on an eNB that connected later: %w", err)
	}

	if err := checkWriteReplaceWarning(sync, warning); err != nil {
		_ = late.Close()

		return fmt.Errorf("on an eNB that connected later: %w", err)
	}

	if err := late.Close(); err != nil {
		return fmt.Errorf("close second eNB: %w", err)
	}

	if err := cl.CancelWarning(ctx, created.ID); err != nil {
		return fmt.Errorf("cancel warning: %w", err)
	}

	kill, err := e.WaitForKillRequest(publicWarningTimeout)
	if err != nil {
		return fmt.Errorf("await Kill Request: %w", err)
	}

	if uint16(kill.MessageIdentifier) != warning.MessageIdentifier || uint16(kill.SerialNumber) != warning.SerialNumber {
		return fmt.Errorf("the Kill Request names %d/%#04x, want %d/%#04x", kill.MessageIdentifier, kill.SerialNumber, warning.MessageIdentifier, warning.SerialNumber)
	}

	if err := e.SendKillResponse(kill); err != nil {
		return err
	}

	cancelled, err := cl.GetWarning(ctx, created.ID)
	if err != nil {
		return fmt.Errorf("get warning: %w", err)
	}

	if cancelled.State != "cancelled" {
		return fmt.Errorf("warning state %q after cancel, want cancelled", cancelled.State)
	}

	return nil
}

func checkWriteReplaceWarning(req *s1ap.WriteReplaceWarningRequest, w *client.Warning) error {
	if uint16(req.MessageIdentifier) != w.MessageIdentifier || uint16(req.SerialNumber) != w.SerialNumber {
		return fmt.Errorf("Write-Replace Warning Request names %d/%#04x, want %d/%#04x", req.MessageIdentifier, req.SerialNumber, w.MessageIdentifier, w.SerialNumber)
	}

	if req.RepetitionPeriod != 4095 || req.ExtendedRepetitionPeriod == nil || *req.ExtendedRepetitionPeriod != 5000 {
		return fmt.Errorf("repetition period %d, extended %v, want 4095 and 5000", req.RepetitionPeriod, req.ExtendedRepetitionPeriod)
	}

	if req.ConcurrentWarningMessageIndicator == nil {
		return fmt.Errorf("concurrent warning message indicator missing")
	}

	if req.DataCodingScheme == nil || req.WarningMessageContents == nil {
		return fmt.Errorf("warning message contents missing")
	}

	if req.WarningAreaList == nil || req.WarningAreaList.TrackingAreaListforWarning == nil {
		return fmt.Errorf("warning area list missing")
	}

	tais := *req.WarningAreaList.TrackingAreaListforWarning
	if len(tais) != 1 || tais[0].TAC != 1 {
		return fmt.Errorf("warning area list %+v, want TAC 1", tais)
	}

	return nil
}
