// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
)

type GetRadioOptions struct {
	Ref string `json:"ref"`
}

type PlmnID struct {
	Mcc string `json:"mcc"`
	Mnc string `json:"mnc"`
}

type Tai struct {
	PlmnID PlmnID `json:"plmnID"`
	Tac    string `json:"tac"`
}

type Snssai struct {
	Sst int32  `json:"sst"`
	Sd  string `json:"sd"`
}

type SupportedTAI struct {
	Tai     Tai      `json:"tai"`
	SNssais []Snssai `json:"snssais"`
}

type Radio struct {
	Name           string  `json:"name"`
	Ref            string  `json:"ref"`
	ID             string  `json:"id"`
	PlmnID         *PlmnID `json:"plmn,omitempty"`
	BitLength      *int32  `json:"bit_length,omitempty"`
	Address        string  `json:"address"`
	RanNodeType    string  `json:"type"`
	Status         string  `json:"status"`
	ConnectedAt    string  `json:"connected_at"`
	LastSeenAt     string  `json:"last_seen_at"`
	DisconnectedAt string  `json:"disconnected_at"`
}

type RadioDetail struct {
	Name           string         `json:"name"`
	Ref            string         `json:"ref"`
	ID             string         `json:"id"`
	PlmnID         *PlmnID        `json:"plmn,omitempty"`
	BitLength      *int32         `json:"bit_length,omitempty"`
	Address        string         `json:"address"`
	Status         string         `json:"status"`
	ConnectedAt    string         `json:"connected_at"`
	LastSeenAt     string         `json:"last_seen_at"`
	DisconnectedAt string         `json:"disconnected_at"`
	RanNodeType    string         `json:"type"`
	SupportedTAIs  []SupportedTAI `json:"supported_tais"`
}

type ForgetRadioOptions struct {
	Ref string `json:"ref"`
}

type ListRadiosResponse struct {
	Items      []Radio `json:"items"`
	Page       int     `json:"page"`
	PerPage    int     `json:"per_page"`
	TotalCount int     `json:"total_count"`
}

type GetRadioEventsRetentionPolicy struct {
	Days int `json:"days"`
}

type UpdateRadioEventsRetentionPolicyOptions struct {
	Days int `json:"days"`
}

type RadioEventSettings struct {
	Enabled bool `json:"enabled"`
}

type UpdateRadioEventSettingsOptions struct {
	Enabled bool `json:"enabled"`
}

type RadioEvent struct {
	ID             int    `json:"id"`
	Timestamp      string `json:"timestamp"`
	Protocol       string `json:"protocol"`
	MessageType    string `json:"message_type"`
	Direction      string `json:"direction"`
	Radio          string `json:"radio"`
	SubscriberID   string `json:"subscriber_id,omitempty"`
	RoamingPartner string `json:"roaming_partner,omitempty"`
	Address        string `json:"address"`
	Details        string `json:"details"`
}

type ListRadioEventsResponse struct {
	Items      []RadioEvent `json:"items"`
	Page       int          `json:"page"`
	PerPage    int          `json:"per_page"`
	TotalCount int          `json:"total_count"`
}

type ListRadioEventsParams struct {
	Page         int    `json:"page"`
	PerPage      int    `json:"per_page"`
	Protocol     string `json:"protocol"`
	Direction    string `json:"direction"`
	Radio        string `json:"radio"`
	MessageType  string `json:"message_type"`
	SubscriberID string `json:"subscriber_id"`
	Start        string `json:"start"`
	End          string `json:"end"`
}

type RadioEventContent struct {
	Decoded any    `json:"decoded"`
	Raw     string `json:"raw"`
}

func radioPath(ref string) string {
	return "api/v1/ran/radios/" + url.PathEscape(ref)
}

func (c *Client) GetRadio(ctx context.Context, opts *GetRadioOptions) (*RadioDetail, error) {
	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "GET",
		Path:   radioPath(opts.Ref),
	})
	if err != nil {
		return nil, err
	}

	var radioResponse RadioDetail

	err = resp.DecodeResult(&radioResponse)
	if err != nil {
		return nil, err
	}

	return &radioResponse, nil
}

func (c *Client) ForgetRadio(ctx context.Context, opts *ForgetRadioOptions) error {
	_, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "DELETE",
		Path:   radioPath(opts.Ref),
	})

	return err
}

func (c *Client) ListRadios(ctx context.Context, p *ListParams) (*ListRadiosResponse, error) {
	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "GET",
		Path:   "api/v1/ran/radios",
		Query: url.Values{
			"page":     {fmt.Sprintf("%d", p.Page)},
			"per_page": {fmt.Sprintf("%d", p.PerPage)},
		},
	})
	if err != nil {
		return nil, err
	}

	var radios ListRadiosResponse

	err = resp.DecodeResult(&radios)
	if err != nil {
		return nil, err
	}

	return &radios, nil
}

func (c *Client) ListRadioEvents(ctx context.Context, p *ListRadioEventsParams) (*ListRadioEventsResponse, error) {
	query := url.Values{}
	if p.Page != 0 {
		query.Set("page", fmt.Sprintf("%d", p.Page))
	}

	if p.PerPage != 0 {
		query.Set("per_page", fmt.Sprintf("%d", p.PerPage))
	}

	if p.Protocol != "" {
		query.Set("protocol", p.Protocol)
	}

	if p.Direction != "" {
		query.Set("direction", p.Direction)
	}

	if p.Radio != "" {
		query.Set("radio", p.Radio)
	}

	if p.MessageType != "" {
		query.Set("message_type", p.MessageType)
	}

	if p.SubscriberID != "" {
		query.Set("subscriber_id", p.SubscriberID)
	}

	if p.Start != "" {
		query.Set("start", p.Start)
	}

	if p.End != "" {
		query.Set("end", p.End)
	}

	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "GET",
		Path:   "api/v1/ran/events",
		Query:  query,
	})
	if err != nil {
		return nil, err
	}

	var radioEvents ListRadioEventsResponse

	err = resp.DecodeResult(&radioEvents)
	if err != nil {
		return nil, err
	}

	return &radioEvents, nil
}

// ClearRadioEvents permanently deletes every stored radio event.
func (c *Client) ClearRadioEvents(ctx context.Context) error {
	_, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "DELETE",
		Path:   "api/v1/ran/events",
	})
	if err != nil {
		return err
	}

	return nil
}

func (c *Client) GetRadioEventRetentionPolicy(ctx context.Context) (*GetRadioEventsRetentionPolicy, error) {
	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "GET",
		Path:   "api/v1/ran/events/retention",
	})
	if err != nil {
		return nil, err
	}

	var policy GetRadioEventsRetentionPolicy

	err = resp.DecodeResult(&policy)
	if err != nil {
		return nil, err
	}

	return &policy, nil
}

func (c *Client) UpdateRadioEventRetentionPolicy(ctx context.Context, opts *UpdateRadioEventsRetentionPolicyOptions) error {
	payload := struct {
		Days int `json:"days"`
	}{
		Days: opts.Days,
	}

	var body bytes.Buffer

	err := json.NewEncoder(&body).Encode(payload)
	if err != nil {
		return err
	}

	_, err = c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "PUT",
		Path:   "api/v1/ran/events/retention",
		Body:   &body,
	})
	if err != nil {
		return err
	}

	return nil
}

func (c *Client) GetRadioEventSettings(ctx context.Context) (*RadioEventSettings, error) {
	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "GET",
		Path:   "api/v1/ran/events/settings",
	})
	if err != nil {
		return nil, err
	}

	var settings RadioEventSettings

	if err := resp.DecodeResult(&settings); err != nil {
		return nil, err
	}

	return &settings, nil
}

func (c *Client) UpdateRadioEventSettings(ctx context.Context, opts *UpdateRadioEventSettingsOptions) error {
	var body bytes.Buffer

	if err := json.NewEncoder(&body).Encode(opts); err != nil {
		return err
	}

	_, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "PUT",
		Path:   "api/v1/ran/events/settings",
		Body:   &body,
	})

	return err
}

func (c *Client) GetRadioEvent(ctx context.Context, id int) (*RadioEventContent, error) {
	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "GET",
		Path:   fmt.Sprintf("api/v1/ran/events/%d", id),
	})
	if err != nil {
		return nil, err
	}

	var logContent RadioEventContent

	err = resp.DecodeResult(&logContent)
	if err != nil {
		return nil, err
	}

	return &logContent, nil
}
