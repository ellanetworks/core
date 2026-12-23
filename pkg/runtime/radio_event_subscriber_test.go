// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/dbwriter"
	"github.com/ellanetworks/core/internal/tester/scenarios"
)

func (c *benchCore) settledRadioEvents(t *testing.T, done func([]dbwriter.RadioEvent) error) []dbwriter.RadioEvent {
	t.Helper()

	deadline := time.Now().Add(e2eBenchTimeout)

	for {
		var lastErr error

		if c.writer.Pending() == 0 {
			events, _, err := c.db.ListRadioEvents(context.Background(), 1, 500, nil)
			if err != nil {
				t.Fatalf("list radio events: %v", err)
			}

			if lastErr = done(events); lastErr == nil {
				return events
			}

			if time.Now().After(deadline) {
				t.Fatalf("%v\n%s", lastErr, dumpRadioEvents(events))
			}
		}

		time.Sleep(20 * time.Millisecond)
	}
}

func dumpRadioEvents(events []dbwriter.RadioEvent) string {
	var b strings.Builder

	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]

		ranUE := "-"
		if e.RanUeID != nil {
			ranUE = fmt.Sprint(*e.RanUeID)
		}

		fmt.Fprintf(&b, "%d %s %s %s ran_ue=%s imsi=%q\n", e.ID, e.Protocol, e.Direction, e.MessageType, ranUE, e.IMSI)
	}

	return b.String()
}

func allUEEventsTagged(imsi string, initialMessages int, nonUE ...string) func([]dbwriter.RadioEvent) error {
	return func(events []dbwriter.RadioEvent) error {
		initial := 0

		for _, e := range events {
			for _, m := range nonUE {
				if e.MessageType == m && e.IMSI != "" {
					return fmt.Errorf("%s tagged with %q, want untagged", e.MessageType, e.IMSI)
				}
			}

			if e.RanUeID == nil {
				continue
			}

			if e.IMSI != imsi {
				return fmt.Errorf("%s (event %d) tagged %q, want %q", e.MessageType, e.ID, e.IMSI, imsi)
			}

			if e.MessageType == "InitialUEMessage" {
				initial++
			}
		}

		if initial != initialMessages {
			return fmt.Errorf("%d tagged Initial UE Messages, want %d", initial, initialMessages)
		}

		return nil
	}
}

func TestRadioEventsCarrySubscriber5G(t *testing.T) {
	core := newBenchCore(t)
	w := core.worker(t, registrationScenario, 0)

	core.settledRadioEvents(t, allUEEventsTagged(w.imsi, 2, "NGSetupRequest", "NGSetupResponse"))
}

func TestRadioEventsCarrySubscriber4G(t *testing.T) {
	core := newBenchCore(t)
	w := core.worker(t, attachScenario, 0)

	core.settledRadioEvents(t, allUEEventsTagged(w.imsi, 1, "S1SetupRequest", "S1SetupResponse"))
}

func TestRadioEventsLeaveUnknownSubscriberUntagged5G(t *testing.T) {
	core := newBenchCore(t)
	g, _ := core.gnbRadio(t, 0)

	unknown := fmt.Sprintf("%s%s%010d", scenarios.DefaultMCC, scenarios.DefaultMNC, 999)

	u, err := newBenchUE(g, unknown, false)
	if err != nil {
		t.Fatalf("create UE: %v", err)
	}

	g.AddUE(1, u)

	if err := g.RegisterWithoutSession(u, 1, 2*time.Second); err == nil {
		t.Fatal("registration of an unprovisioned subscriber succeeded")
	}

	core.settledRadioEvents(t, func(events []dbwriter.RadioEvent) error {
		ue := 0

		for _, e := range events {
			if e.IMSI != "" {
				return fmt.Errorf("%s tagged %q, want no tag for an unprovisioned subscriber", e.MessageType, e.IMSI)
			}

			if e.RanUeID != nil {
				ue++
			}
		}

		if ue == 0 {
			return fmt.Errorf("no UE-associated events logged")
		}

		return nil
	})
}

func TestRadioEventsLeaveUnknownSubscriberUntagged4G(t *testing.T) {
	core := newBenchCore(t)
	e := core.enbRadio(t, 0)

	unknown := fmt.Sprintf("%s%s%010d", scenarios.DefaultMCC, scenarios.DefaultMNC, 999)

	if _, err := e.Attach(e.NewUE(unknown, benchK, benchOPc), 2*time.Second); err == nil {
		t.Fatal("attach of an unprovisioned subscriber succeeded")
	}

	core.settledRadioEvents(t, func(events []dbwriter.RadioEvent) error {
		ue := 0

		for _, ev := range events {
			if ev.IMSI != "" {
				return fmt.Errorf("%s tagged %q, want no tag for an unprovisioned subscriber", ev.MessageType, ev.IMSI)
			}

			if ev.RanUeID != nil {
				ue++
			}
		}

		if ue == 0 {
			return fmt.Errorf("no UE-associated events logged")
		}

		return nil
	})
}

func TestRadioEventsTagFailedAuthenticationWithClaimedSubscriber5G(t *testing.T) {
	core := newBenchCore(t)
	g, _ := core.gnbRadio(t, 0)

	imsi := benchIMSI(0)
	ctx := context.Background()

	profile, err := core.db.GetProfile(ctx, db.InitialProfileName)
	if err != nil {
		t.Fatalf("get default profile: %v", err)
	}

	if err := core.db.CreateSubscriber(ctx, &db.Subscriber{
		Imsi:           imsi,
		SequenceNumber: scenarios.DefaultSequenceNumber,
		PermanentKey:   strings.Repeat("0", len(scenarios.DefaultKey)),
		Opc:            scenarios.DefaultOPC,
		ProfileID:      profile.ID,
	}); err != nil {
		t.Fatalf("create subscriber %s: %v", imsi, err)
	}

	u, err := newBenchUE(g, imsi, false)
	if err != nil {
		t.Fatalf("create UE: %v", err)
	}

	g.AddUE(1, u)

	if err := g.RegisterWithoutSession(u, 1, 2*time.Second); err == nil {
		t.Fatal("registration with a mismatched key succeeded")
	}

	core.settledRadioEvents(t, allUEEventsTagged(imsi, 1, "NGSetupRequest", "NGSetupResponse"))
}

func TestRadioEventsKeepSubscriberWhenRANUEIDIsReused5G(t *testing.T) {
	core := newBenchCore(t)
	first := core.worker(t, registrationScenario, 0)

	second := *first
	second.imsi = benchIMSI(1)
	core.provisionSubscriber(t, second.imsi)

	if err := registrationScenario.cycle(&second, samples{}); err != nil {
		t.Fatalf("register %s on the reused RAN UE NGAP ID: %v", second.imsi, err)
	}

	core.settledRadioEvents(t, func(events []dbwriter.RadioEvent) error {
		initial := map[string]int{}
		current := first.imsi

		for i := len(events) - 1; i >= 0; i-- {
			e := events[i]
			if e.RanUeID == nil {
				continue
			}

			if e.IMSI == second.imsi {
				current = second.imsi
			}

			if e.IMSI != current {
				return fmt.Errorf("%s (event %d) tagged %q, want %q", e.MessageType, e.ID, e.IMSI, current)
			}

			if e.MessageType == "InitialUEMessage" {
				initial[e.IMSI]++
			}
		}

		if initial[first.imsi] != 2 || initial[second.imsi] != 2 {
			return fmt.Errorf("tagged Initial UE Messages = %v, want 2 for each subscriber", initial)
		}

		return nil
	})
}
