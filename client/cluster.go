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

type ClusterMember struct {
	NodeID         NodeID `json:"nodeId"`
	DisplayName    string `json:"displayName"`
	AMFPointer     int    `json:"amfPointer"`
	RaftAddress    string `json:"raftAddress"`
	APIAddress     string `json:"apiAddress"`
	BinaryVersion  string `json:"binaryVersion"`
	Suffrage       string `json:"suffrage"`
	IsLeader       bool   `json:"isLeader"`
	DrainState     string `json:"drainState"`
	DrainUpdatedAt string `json:"drainUpdatedAt,omitempty"`
	Locked         bool   `json:"locked"`
	LocalTerm      uint32 `json:"localTerm"`
}

type DrainResponse struct {
	DrainState string `json:"drainState"`
}

// AutopilotServer is the live per-peer health reported by raft-autopilot.
type AutopilotServer struct {
	NodeID          NodeID `json:"nodeId"`
	RaftAddress     string `json:"raftAddress"`
	NodeStatus      string `json:"nodeStatus"`
	Healthy         bool   `json:"healthy"`
	IsLeader        bool   `json:"isLeader"`
	HasVotingRights bool   `json:"hasVotingRights"`
	StableSince     string `json:"stableSince,omitempty"`
}

// AutopilotState is the cluster-wide live health snapshot. Autopilot
// runs leader-only; followers proxy the request transparently.
type AutopilotState struct {
	Healthy          bool              `json:"healthy"`
	FailureTolerance int               `json:"failureTolerance"`
	LeaderNodeID     NodeID            `json:"leaderNodeId"`
	Voters           []NodeID          `json:"voters"`
	Servers          []AutopilotServer `json:"servers"`
}

func (c *Client) ListClusterMembers(ctx context.Context) ([]ClusterMember, error) {
	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "GET",
		Path:   "api/v1/cluster/members",
	})
	if err != nil {
		return nil, err
	}

	var members []ClusterMember

	err = resp.DecodeResult(&members)
	if err != nil {
		return nil, err
	}

	return members, nil
}

// GetAutopilotState returns the live autopilot view. Safe to call from
// any node — the server proxies to the leader when needed.
func (c *Client) GetAutopilotState(ctx context.Context) (*AutopilotState, error) {
	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "GET",
		Path:   "api/v1/cluster/autopilot",
	})
	if err != nil {
		return nil, err
	}

	var state AutopilotState

	err = resp.DecodeResult(&state)
	if err != nil {
		return nil, err
	}

	return &state, nil
}

const (
	ClusterHealthHealthy  = "healthy"
	ClusterHealthDegraded = "degraded"
	ClusterHealthNoLeader = "no_leader"
	ClusterHealthUnknown  = "unknown"
)

type ClusterHealth struct {
	State            string `json:"state"`
	TotalVoters      int    `json:"totalVoters"`
	HealthyVoters    *int   `json:"healthyVoters,omitempty"`
	FailureTolerance *int   `json:"failureTolerance,omitempty"`
}

func (c *Client) GetClusterHealth(ctx context.Context) (*ClusterHealth, error) {
	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "GET",
		Path:   "api/v1/cluster/health",
	})
	if err != nil {
		return nil, err
	}

	var health ClusterHealth

	err = resp.DecodeResult(&health)
	if err != nil {
		return nil, err
	}

	return &health, nil
}

func (c *Client) DrainClusterMember(ctx context.Context, nodeID NodeID) (*DrainResponse, error) {
	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "POST",
		Path:   fmt.Sprintf("api/v1/cluster/members/%s/drain", url.PathEscape(string(nodeID))),
	})
	if err != nil {
		return nil, err
	}

	var drainResp DrainResponse

	err = resp.DecodeResult(&drainResp)
	if err != nil {
		return nil, err
	}

	return &drainResp, nil
}

func (c *Client) ResumeClusterMember(ctx context.Context, nodeID NodeID) error {
	_, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "POST",
		Path:   fmt.Sprintf("api/v1/cluster/members/%s/resume", url.PathEscape(string(nodeID))),
	})

	return err
}

// PromoteClusterMember promotes a non-voter to a voter immediately.
// Autopilot also promotes stable non-voters automatically after a short
// stabilization window; use this call when you need promotion without
// waiting.
func (c *Client) SetClusterMemberDisplayName(ctx context.Context, nodeID NodeID, displayName string) error {
	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(map[string]string{"displayName": displayName}); err != nil {
		return fmt.Errorf("marshal display name: %w", err)
	}

	_, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "PUT",
		Path:   fmt.Sprintf("api/v1/cluster/members/%s/display-name", url.PathEscape(string(nodeID))),
		Body:   &body,
	})
	if err != nil {
		return err
	}

	return nil
}

func (c *Client) PromoteClusterMember(ctx context.Context, nodeID NodeID) error {
	_, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "POST",
		Path:   fmt.Sprintf("api/v1/cluster/members/%s/promote", url.PathEscape(string(nodeID))),
	})
	if err != nil {
		return err
	}

	return nil
}

// RemoveClusterMember removes a node. The server requires the node's
// drainState to be "drained" first; pass force=true to skip that check
// (use sparingly — skipping drain leaves the node's dynamic IP leases and
// RAN connections uncleaned until the removal itself triggers the usual
// post-remove purge).
func (c *Client) RemoveClusterMember(ctx context.Context, nodeID NodeID, force bool) error {
	var query url.Values

	if force {
		query = url.Values{"force": {"true"}}
	}

	_, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "DELETE",
		Path:   fmt.Sprintf("api/v1/cluster/members/%s", url.PathEscape(string(nodeID))),
		Query:  query,
	})
	if err != nil {
		return err
	}

	return nil
}

// MintJoinTokenOptions is the body for MintClusterJoinToken.
type MintJoinTokenOptions struct {
	TTLSeconds int `json:"ttlSeconds,omitempty"`
}

// MintJoinTokenResponse is the parsed payload of
// POST /api/v1/cluster/pki/join-tokens.
type MintJoinTokenResponse struct {
	Token     string `json:"token"`
	ExpiresAt int64  `json:"expiresAt"`
}

func (c *Client) MintClusterJoinToken(ctx context.Context, opts *MintJoinTokenOptions) (*MintJoinTokenResponse, error) {
	if opts == nil {
		return nil, fmt.Errorf("MintClusterJoinToken: opts must not be nil")
	}

	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(opts); err != nil {
		return nil, fmt.Errorf("marshal opts: %w", err)
	}

	resp, err := c.Requester.Do(ctx, &RequestOptions{
		Type:   SyncRequest,
		Method: "POST",
		Path:   "api/v1/cluster/pki/join-tokens",
		Body:   &body,
	})
	if err != nil {
		return nil, err
	}

	var out MintJoinTokenResponse
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}

	return &out, nil
}
