// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/pki"
	ellaraft "github.com/ellanetworks/core/internal/raft"
	"go.uber.org/zap"
)

const (
	ClusterMemberAddAction    = "cluster_member_add"
	ClusterMemberRemoveAction = "cluster_member_remove"
	ClusterMemberRenameAction = "cluster_member_rename"
)

type ClusterMemberResponse struct {
	NodeID         pki.NodeID `json:"nodeId"`
	DisplayName    string     `json:"displayName"`
	AMFPointer     int        `json:"amfPointer"`
	RaftAddress    string     `json:"raftAddress"`
	APIAddress     string     `json:"apiAddress"`
	BinaryVersion  string     `json:"binaryVersion"`
	Suffrage       string     `json:"suffrage"`
	IsLeader       bool       `json:"isLeader"`
	DrainState     string     `json:"drainState"`
	DrainUpdatedAt string     `json:"drainUpdatedAt,omitempty"`
	Locked         bool       `json:"locked"`
	LocalTerm      uint32     `json:"localTerm"`
}

func toClusterMemberResponse(m db.ClusterMember, srv *ellaraft.Server, leaderNodeID string) ClusterMemberResponse {
	state := m.DrainState
	if state == "" {
		state = db.DrainStateActive
	}

	updated := ""
	if m.DrainUpdatedAt > 0 {
		updated = time.Unix(m.DrainUpdatedAt, 0).UTC().Format(time.RFC3339)
	}

	raftAddress := ""
	suffrage := ""

	if srv != nil {
		raftAddress = srv.Address
		suffrage = srv.Suffrage
	}

	return ClusterMemberResponse{
		NodeID:         pki.NodeID(m.NodeID),
		DisplayName:    m.DisplayName,
		AMFPointer:     m.AMFPointer,
		RaftAddress:    raftAddress,
		APIAddress:     m.APIAddress,
		BinaryVersion:  m.BinaryVersion,
		Suffrage:       suffrage,
		IsLeader:       leaderNodeID != "" && m.NodeID == leaderNodeID,
		DrainState:     state,
		DrainUpdatedAt: updated,
	}
}

type AddClusterMemberRequest struct {
	NodeID        pki.NodeID `json:"nodeId"`
	RaftAddress   string     `json:"raftAddress"`
	APIAddress    string     `json:"apiAddress"`
	ClusterID     string     `json:"clusterId,omitempty"`
	SchemaVersion int        `json:"schemaVersion,omitempty"`
	BinaryVersion string     `json:"binaryVersion,omitempty"`
	Suffrage      string     `json:"suffrage,omitempty"`
}

func ListClusterMembers(dbInstance *db.Database, enc EncryptionNode) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		members, err := dbInstance.ListClusterMembers(r.Context())
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to list cluster members", err, logger.APILog)
			return
		}

		encryptionKeys, err := dbInstance.EncryptionKeys(r.Context())
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to read the encryption keys", err, logger.APILog)
			return
		}

		memberKeys, err := dbInstance.ClusterMemberEncryptionKeys(r.Context())
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to list cluster members", err, logger.APILog)
			return
		}

		if enc != nil {
			memberKeys[dbInstance.RaftID()] = enc.UnlockedWith()
		}

		localTerms, err := dbInstance.ClusterMemberLocalTerms(r.Context())
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to list cluster members", err, logger.APILog)
			return
		}

		_, leaderNodeID := dbInstance.LeaderAddressAndID()

		servers := make(map[string]ellaraft.Server, len(members))
		for _, s := range dbInstance.RaftServers() {
			servers[s.NodeID] = s
		}

		result := make([]ClusterMemberResponse, 0, len(members))

		for _, m := range members {
			var srv *ellaraft.Server
			if s, ok := servers[m.NodeID]; ok {
				srv = &s
			}

			member := toClusterMemberResponse(m, srv, leaderNodeID)
			member.Locked = encryptionKeys.Initialized() && memberKeys[m.NodeID] == ""
			member.LocalTerm = localTerms[m.NodeID]

			result = append(result, member)
		}

		writeResponse(r.Context(), w, result, http.StatusOK, logger.APILog)
	})
}

func AddClusterMember(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req AddClusterMemberRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid request body", err, logger.APILog)
			return
		}

		normalizedNodeID, err := pki.NormalizeNodeID(string(req.NodeID))
		if err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "nodeId must be a UUID or a legacy integer node id", err, logger.APILog)
			return
		}

		req.NodeID = pki.NodeID(normalizedNodeID)

		if req.RaftAddress == "" {
			writeError(r.Context(), w, http.StatusBadRequest, "raftAddress is required", nil, logger.APILog)
			return
		}

		if req.APIAddress == "" {
			writeError(r.Context(), w, http.StatusBadRequest, "apiAddress is required", nil, logger.APILog)
			return
		}

		// Zero means "not provided" by convention; negative is always a
		// client bug and must not pass through silently.
		if req.SchemaVersion < 0 {
			writeError(r.Context(), w, http.StatusBadRequest, "schemaVersion must be non-negative", nil, logger.APILog)
			return
		}

		// Default suffrage to "voter" for backward compatibility.
		suffrage := req.Suffrage
		if suffrage == "" {
			suffrage = "voter"
		}

		if suffrage != "voter" && suffrage != "nonvoter" {
			writeError(r.Context(), w, http.StatusBadRequest,
				"suffrage must be \"voter\" or \"nonvoter\"", nil, logger.APILog)

			return
		}

		if req.ClusterID != "" {
			op, err := dbInstance.GetOperator(r.Context())
			if err != nil {
				writeError(r.Context(), w, http.StatusInternalServerError, "Failed to read operator", err, logger.APILog)
				return
			}

			if op.ClusterID != "" && req.ClusterID != op.ClusterID {
				writeError(r.Context(), w, http.StatusConflict, "Cluster ID mismatch: node belongs to a different cluster", nil, logger.APILog)
				return
			}
		}

		// Schema handshake (leader side): reject joiners whose schema is
		// older than the leader's — they would miss migrations already
		// applied. Newer joiners are accepted; the leader will eventually
		// propose its own migrations through Raft. The follower-side
		// counterpart lives in discovery.go:discoveryTick.
		if req.SchemaVersion > 0 {
			local := db.SchemaVersion()
			if req.SchemaVersion < local {
				writeError(r.Context(), w, http.StatusConflict,
					fmt.Sprintf("Schema version mismatch: node has %d, cluster has %d", req.SchemaVersion, local),
					nil, logger.APILog)

				return
			}
		}

		for _, srv := range dbInstance.RaftServers() {
			if srv.Address == req.RaftAddress && srv.NodeID != string(req.NodeID) {
				writeError(r.Context(), w, http.StatusConflict,
					fmt.Sprintf("Raft address %s is already in use by node %s", req.RaftAddress, srv.NodeID),
					nil, logger.APILog)

				return
			}
		}

		if err := peerReachableForJoin(r.Context(), string(req.NodeID), req.RaftAddress); err != nil {
			writeError(r.Context(), w, http.StatusBadGateway,
				fmt.Sprintf("Cannot reach node %s at the cluster address %s it asked to be registered under; check that node's cluster bind and advertise addresses and that it is reachable from this node",
					req.NodeID, req.RaftAddress),
				err, logger.APILog)

			return
		}

		if suffrage == "nonvoter" {
			if err := dbInstance.AddNonvoter(string(req.NodeID), req.RaftAddress); err != nil {
				writeError(r.Context(), w, http.StatusInternalServerError, "Failed to add nonvoter to Raft cluster", err, logger.APILog)
				return
			}
		} else {
			if err := dbInstance.AddVoter(string(req.NodeID), req.RaftAddress); err != nil {
				writeError(r.Context(), w, http.StatusInternalServerError, "Failed to add voter to Raft cluster", err, logger.APILog)
				return
			}
		}

		member := &db.ClusterMember{
			NodeID:        string(req.NodeID),
			APIAddress:    req.APIAddress,
			BinaryVersion: req.BinaryVersion,
		}

		if err := dbInstance.UpsertClusterMember(r.Context(), member); err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to register cluster member", err, logger.APILog)
			return
		}

		actor := getActorFromContext(r)

		logger.LogAuditEvent(
			r.Context(),
			ClusterMemberAddAction,
			actor,
			getClientIP(r),
			fmt.Sprintf("Added cluster member node %s at %s (suffrage: %s)", req.NodeID, req.RaftAddress, suffrage),
		)

		writeResponse(r.Context(), w, SuccessResponse{Message: "Cluster member added"}, http.StatusCreated, logger.APILog)
	})
}

func RemoveClusterMember(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nodeID, err := pki.NormalizeNodeID(r.PathValue("id"))
		if err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid node ID", err, logger.APILog)
			return
		}

		if err := dbInstance.ReadBarrier(); err != nil {
			writeError(r.Context(), w, http.StatusServiceUnavailable,
				"Cluster state has not settled after a leadership change; retry", err, logger.APILog)

			return
		}

		force := r.URL.Query().Get("force") == "true"

		member, err := dbInstance.GetClusterMember(r.Context(), nodeID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				if force && dbInstance.IsRaftConfigurationMember(nodeID) {
					removeStrandedConfigurationMember(w, r, dbInstance, nodeID)
					return
				}

				writeError(r.Context(), w, http.StatusNotFound, "Cluster member not found", nil, logger.APILog)

				return
			}

			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to look up cluster member", err, logger.APILog)

			return
		}

		// Refuse to remove the current leader. The operator must drain and
		// transfer leadership first; otherwise we disrupt writes and risk
		// proxied callers losing the session mid-remove.
		if _, leaderNodeID := dbInstance.LeaderAddressAndID(); leaderNodeID != "" && nodeID == leaderNodeID {
			writeError(r.Context(), w, http.StatusConflict,
				"Cannot remove the current leader; drain this node first so leadership transfers, then retry",
				nil, logger.APILog)

			return
		}

		// Drain precondition: refuse removal unless the node has been
		// drained or the caller explicitly opts into force-remove.
		// force=true skips the drain check but not the leader check.
		if !force && member.DrainState != db.DrainStateDrained {
			writeError(r.Context(), w, http.StatusConflict,
				fmt.Sprintf("Node is not drained (state=%s); drain it first via POST /api/v1/cluster/members/%s/drain, or pass ?force=true to skip",
					member.DrainState, nodeID),
				nil, logger.APILog)

			return
		}

		if err := tombstoneRemovedNode(r.Context(), dbInstance, nodeID); err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to record the removal of the node", err, logger.APILog)
			return
		}

		if err := dbInstance.RemoveServer(nodeID); err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to remove server from Raft cluster", err, logger.APILog)
			return
		}

		if err := dbInstance.DeleteClusterMember(r.Context(), nodeID); err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to remove cluster member record", err, logger.APILog)
			return
		}

		// Purge the removed node's dynamic IP leases so the addresses
		// they occupy are returned to the cluster-wide pool. Static
		// leases are preserved by the underlying DELETE (it filters
		// by type='dynamic'). Failure here is logged but non-fatal:
		// the membership change has already succeeded and an operator
		// can re-run cleanup later via a direct DB operation if needed.
		if err := dbInstance.DeleteDynamicLeasesByNode(r.Context(), nodeID); err != nil {
			logger.APILog.Warn("Failed to purge dynamic IP leases for removed cluster member; leases will linger until manually cleaned",
				zap.String("node_id", nodeID), zap.Error(err))
		}

		// Drop the removed node's pin from cluster_node_certs. The
		// row deletion replicates through Raft; once committed,
		// peer listeners refuse the removed node's handshakes,
		// except on the HTTP ALPN, where they answer 410. We
		// also close any currently-active mTLS conns whose peer
		// matches the dropped fingerprint, so the cutover is
		// sub-second.
		dropPinForRemovedNode(r.Context(), dbInstance, clusterListenerForPeerLookup, nodeID)

		actor := getActorFromContext(r)

		logger.LogAuditEvent(
			r.Context(),
			ClusterMemberRemoveAction,
			actor,
			getClientIP(r),
			fmt.Sprintf("Removed cluster member node %s", nodeID),
		)

		writeResponse(r.Context(), w, SuccessResponse{Message: "Cluster member removed"}, http.StatusOK, logger.APILog)
	})
}

func removeStrandedConfigurationMember(w http.ResponseWriter, r *http.Request, dbInstance *db.Database, nodeID string) {
	if _, leaderID := dbInstance.LeaderAddressAndID(); leaderID != "" && leaderID == nodeID {
		writeError(r.Context(), w, http.StatusConflict,
			"Cannot remove the current leader; drain this node first so leadership transfers, then retry",
			nil, logger.APILog)

		return
	}

	if err := tombstoneRemovedNode(r.Context(), dbInstance, nodeID); err != nil {
		writeError(r.Context(), w, http.StatusInternalServerError, "Failed to record the removal of the node", err, logger.APILog)
		return
	}

	if err := dbInstance.RemoveServer(nodeID); err != nil {
		writeError(r.Context(), w, http.StatusInternalServerError, "Failed to remove server from Raft cluster", err, logger.APILog)
		return
	}

	if err := dbInstance.DeleteDynamicLeasesByNode(r.Context(), nodeID); err != nil {
		logger.APILog.Warn("Failed to purge dynamic IP leases for removed cluster member; leases will linger until manually cleaned",
			zap.String("node_id", nodeID), zap.Error(err))
	}

	dropPinForRemovedNode(r.Context(), dbInstance, clusterListenerForPeerLookup, nodeID)

	logger.LogAuditEvent(
		r.Context(),
		ClusterMemberRemoveAction,
		getActorFromContext(r),
		getClientIP(r),
		fmt.Sprintf("Removed cluster member node %s (no cluster_members row; force)", nodeID),
	)

	writeResponse(r.Context(), w, SuccessResponse{Message: "Cluster member removed"}, http.StatusOK, logger.APILog)
}

const ClusterMemberPromoteAction = "cluster_member_promote"

func PromoteClusterMember(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nodeID, err := pki.NormalizeNodeID(r.PathValue("id"))
		if err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid node ID", err, logger.APILog)
			return
		}

		if _, err := dbInstance.GetClusterMember(r.Context(), nodeID); err != nil {
			writeError(r.Context(), w, http.StatusNotFound, "Cluster member not found", err, logger.APILog)
			return
		}

		srv := dbInstance.RaftServer(nodeID)
		if srv == nil {
			writeError(r.Context(), w, http.StatusNotFound, "Cluster member not found in the Raft configuration", nil, logger.APILog)
			return
		}

		if srv.Suffrage == "voter" {
			writeError(r.Context(), w, http.StatusConflict, "Node is already a voter", nil, logger.APILog)
			return
		}

		if err := dbInstance.AddVoter(nodeID, srv.Address); err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to promote node to voter", err, logger.APILog)
			return
		}

		actor := getActorFromContext(r)

		logger.LogAuditEvent(
			r.Context(),
			ClusterMemberPromoteAction,
			actor,
			getClientIP(r),
			fmt.Sprintf("Promoted cluster member node %s to voter", nodeID),
		)

		writeResponse(r.Context(), w, SuccessResponse{Message: "Cluster member promoted to voter"}, http.StatusOK, logger.APILog)
	})
}

type SetDisplayNameRequest struct {
	DisplayName string `json:"displayName"`
}

// SetClusterMemberDisplayName handles PUT /api/v1/cluster/members/{id}/display-name.
//
// Runs on the Raft leader (followers forward).
func SetClusterMemberDisplayName(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nodeID, err := pki.NormalizeNodeID(r.PathValue("id"))
		if err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid node ID", err, logger.APILog)
			return
		}

		var req SetDisplayNameRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid request body", err, logger.APILog)
			return
		}

		if len(req.DisplayName) > db.MaxDisplayNameLength {
			writeError(r.Context(), w, http.StatusBadRequest,
				fmt.Sprintf("displayName must be at most %d bytes", db.MaxDisplayNameLength), nil, logger.APILog)

			return
		}

		if err := dbInstance.SetDisplayName(r.Context(), nodeID, req.DisplayName); err != nil {
			if errors.Is(err, db.ErrNotFound) {
				writeError(r.Context(), w, http.StatusNotFound, "Cluster member not found", nil, logger.APILog)
				return
			}

			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to set display name", err, logger.APILog)

			return
		}

		logger.LogAuditEvent(
			r.Context(),
			ClusterMemberRenameAction,
			getActorFromContext(r),
			getClientIP(r),
			fmt.Sprintf("Set display name of node %s to %q", nodeID, req.DisplayName),
		)

		writeResponse(r.Context(), w, SuccessResponse{Message: "Display name updated"}, http.StatusOK, logger.APILog)
	})
}
