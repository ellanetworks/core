// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import (
	"context"
	"fmt"

	api "github.com/osrg/gobgp/v4/api"
	gobgp "github.com/osrg/gobgp/v4/pkg/server"
)

func configureExportPolicy(ctx context.Context, server *gobgp.BgpServer) error {
	policy := &api.Policy{
		Name: "ella-local-routes",
		Statements: []*api.Statement{{
			Name:       "ella-local-routes",
			Conditions: &api.Conditions{RouteType: api.Conditions_ROUTE_TYPE_LOCAL},
			Actions:    &api.Actions{RouteAction: api.RouteAction_ROUTE_ACTION_ACCEPT},
		}},
	}

	if err := server.AddPolicy(ctx, &api.AddPolicyRequest{Policy: policy}); err != nil {
		return fmt.Errorf("failed to add local-route export policy: %w", err)
	}

	if err := server.SetPolicyAssignment(ctx, &api.SetPolicyAssignmentRequest{
		Assignment: &api.PolicyAssignment{
			Name:          "global",
			Direction:     api.PolicyDirection_POLICY_DIRECTION_EXPORT,
			Policies:      []*api.Policy{{Name: policy.Name}},
			DefaultAction: api.RouteAction_ROUTE_ACTION_REJECT,
		},
	}); err != nil {
		return fmt.Errorf("failed to assign local-route export policy: %w", err)
	}

	return nil
}
