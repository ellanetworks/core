// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"fmt"
	"net"
	"net/http"
	"strconv"
)

const (
	minRetentionDays = 1
	maxRetentionDays = 3650
)

var errRetentionDaysOutOfRange = fmt.Sprintf("retention days must be between %d and %d", minRetentionDays, maxRetentionDays)

func retentionDaysValid(days int) bool {
	return days >= minRetentionDays && days <= maxRetentionDays
}

func getEmailFromContext(r *http.Request) string {
	if email, ok := r.Context().Value(contextKeyEmail).(string); ok {
		return email
	}

	return ""
}

// getActorFromContext resolves the audit-log actor for a request. Requests
// arriving on the cluster mTLS port carry a peer node-id (set by
// peerNodeIDConnContext) and have no JWT email; attribute them to
// ella-node-<n>. Requests on the public API port fall back to the JWT email.
func getActorFromContext(r *http.Request) string {
	if nodeID, ok := peerNodeIDFromContext(r.Context()); ok {
		return fmt.Sprintf("ella-node-%s", nodeID)
	}

	return getEmailFromContext(r)
}

// getClientIP extracts the client IP address from the direct connection.
func getClientIP(r *http.Request) string {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	return ip
}

func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}

	if v, err := strconv.Atoi(s); err == nil {
		return v
	}

	return def
}
