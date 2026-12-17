// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package pws

import (
	"errors"
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/models"
)

const (
	MaxRepetitionPeriod   = 131071
	MaxNumberOfBroadcasts = 65535
)

type State string

const (
	StateActive    State = "active"
	StateFinished  State = "finished"
	StateCancelled State = "cancelled"
)

type Warning struct {
	ID                 string
	MessageIdentifier  uint16
	SerialNumber       uint16
	Text               string
	EmergencyUserAlert bool
	Popup              bool
	RepetitionPeriod   uint32
	NumberOfBroadcasts uint16
	TrackingAreas      []models.Tai
	CreatedAt          time.Time
	CancelledAt        *time.Time
}

func (w *Warning) Validate() error {
	if !ValidMessageIdentifier(w.MessageIdentifier) {
		return fmt.Errorf("message identifier %d is not a local-language public warning identifier of TS 23.041", w.MessageIdentifier)
	}

	if w.Text == "" && !IsETWS(w.MessageIdentifier) {
		return errors.New("text is required for a non-ETWS warning")
	}

	if !IsETWS(w.MessageIdentifier) && (w.EmergencyUserAlert || w.Popup) {
		return errors.New("emergency user alert and popup apply only to ETWS warnings")
	}

	if w.RepetitionPeriod > MaxRepetitionPeriod {
		return fmt.Errorf("repetition period must be at most %d seconds", MaxRepetitionPeriod)
	}

	if w.RepetitionPeriod == 0 && w.NumberOfBroadcasts != 1 {
		return errors.New("a repetition period of 0 requires exactly one broadcast")
	}

	if w.Text != "" {
		if _, err := EncodeText(w.Text); err != nil {
			return err
		}
	}

	return nil
}

func (w *Warning) State(now time.Time) State {
	if w.CancelledAt != nil {
		return StateCancelled
	}

	if w.NumberOfBroadcasts == 0 {
		return StateActive
	}

	end := w.CreatedAt.Add(time.Duration(w.RepetitionPeriod) * time.Duration(w.NumberOfBroadcasts) * time.Second)
	if !now.Before(end) {
		return StateFinished
	}

	return StateActive
}

func (w *Warning) Reload(now time.Time) Warning {
	out := *w

	if w.NumberOfBroadcasts == 0 || w.RepetitionPeriod == 0 {
		return out
	}

	period := time.Duration(w.RepetitionPeriod) * time.Second
	end := w.CreatedAt.Add(period * time.Duration(w.NumberOfBroadcasts))
	remaining := (end.Sub(now) + period - 1) / period

	if remaining < 1 {
		remaining = 1
	}

	if remaining < time.Duration(w.NumberOfBroadcasts) {
		out.NumberOfBroadcasts = uint16(remaining)
	}

	return out
}

func (w *Warning) WarningType() ([2]byte, bool) {
	if !IsETWS(w.MessageIdentifier) {
		return [2]byte{}, false
	}

	var t [2]byte

	t[0] = etwsWarningTypeValue(w.MessageIdentifier) << 1
	if w.EmergencyUserAlert {
		t[0] |= 1
	}

	if w.Popup {
		t[1] = 1 << 7
	}

	return t, true
}

func (w *Warning) Content() (*Content, error) {
	if w.Text == "" {
		return nil, nil
	}

	c, err := EncodeText(w.Text)
	if err != nil {
		return nil, err
	}

	return &c, nil
}

func (w *Warning) Targets(supported []models.Tai) bool {
	if len(w.TrackingAreas) == 0 {
		return true
	}

	for _, s := range supported {
		for _, t := range w.TrackingAreas {
			if s.Equal(t) {
				return true
			}
		}
	}

	return false
}
