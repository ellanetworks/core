// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package client

import (
	"bytes"
	"context"
	"encoding/json"
)

type WarningTrackingArea struct {
	Mcc string `json:"mcc"`
	Mnc string `json:"mnc"`
	Tac string `json:"tac"`
}

type Warning struct {
	ID                 string                `json:"id"`
	MessageIdentifier  uint16                `json:"message_identifier"`
	SerialNumber       uint16                `json:"serial_number"`
	Text               string                `json:"text"`
	EmergencyUserAlert bool                  `json:"emergency_user_alert"`
	Popup              bool                  `json:"popup"`
	RepetitionPeriod   uint32                `json:"repetition_period"`
	NumberOfBroadcasts uint16                `json:"number_of_broadcasts"`
	TrackingAreas      []WarningTrackingArea `json:"tracking_areas"`
	State              string                `json:"state"`
	CreatedAt          string                `json:"created_at"`
	CancelledAt        *string               `json:"cancelled_at,omitempty"`
}

type CreateWarningOptions struct {
	MessageIdentifier  uint16                `json:"message_identifier"`
	Text               string                `json:"text,omitempty"`
	EmergencyUserAlert *bool                 `json:"emergency_user_alert,omitempty"`
	Popup              *bool                 `json:"popup,omitempty"`
	RepetitionPeriod   uint32                `json:"repetition_period"`
	NumberOfBroadcasts uint16                `json:"number_of_broadcasts"`
	TrackingAreas      []WarningTrackingArea `json:"tracking_areas,omitempty"`
}

type CreateWarningResponse struct {
	Message string `json:"message"`
	ID      string `json:"id"`
}

func (c *Client) ListWarnings(ctx context.Context) ([]Warning, error) {
	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "GET",
		Path:   "api/v1/ran/warnings",
	})
	if err != nil {
		return nil, err
	}

	var warnings []Warning

	if err := resp.DecodeResult(&warnings); err != nil {
		return nil, err
	}

	return warnings, nil
}

func (c *Client) GetWarning(ctx context.Context, id string) (*Warning, error) {
	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "GET",
		Path:   "api/v1/ran/warnings/" + id,
	})
	if err != nil {
		return nil, err
	}

	var warning Warning

	if err := resp.DecodeResult(&warning); err != nil {
		return nil, err
	}

	return &warning, nil
}

func (c *Client) CreateWarning(ctx context.Context, opts *CreateWarningOptions) (*CreateWarningResponse, error) {
	var body bytes.Buffer

	if err := json.NewEncoder(&body).Encode(opts); err != nil {
		return nil, err
	}

	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "POST",
		Path:   "api/v1/ran/warnings",
		Body:   &body,
	})
	if err != nil {
		return nil, err
	}

	var created CreateWarningResponse

	if err := resp.DecodeResult(&created); err != nil {
		return nil, err
	}

	return &created, nil
}

func (c *Client) CancelWarning(ctx context.Context, id string) error {
	_, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "POST",
		Path:   "api/v1/ran/warnings/" + id + "/cancel",
	})

	return err
}
