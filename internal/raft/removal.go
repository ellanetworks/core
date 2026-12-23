// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package raft

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/hashicorp/raft"
	"go.uber.org/zap"
)

var ErrRemoved = errors.New("this node was removed from the cluster; delete its data directory to join a cluster again")

const (
	ForwardCodeRemoved = "removed"
	ClusterStatusPath  = "/cluster/status"

	removedMarkerFile = "removed"

	removalTick           = time.Second
	removalProbeInterval  = 10 * time.Second
	removalLeaderlessFor  = 60 * time.Second
	removalProbeTimeout   = 2 * time.Second
	maxRemovalProbeAnswer = 4 * 1024
)

func CheckNotRemoved(dataDir string) error {
	_, err := os.Stat(filepath.Join(dataDir, removedMarkerFile))
	if err == nil {
		return ErrRemoved
	}

	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	return fmt.Errorf("check the removed marker: %w", err)
}

func writeRemovedMarker(dataDir string, reason string) error {
	path := filepath.Join(dataDir, removedMarkerFile)

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- under dataDir
	if err != nil {
		return err
	}

	if _, err := f.WriteString(reason + "\n"); err != nil {
		_ = f.Close()
		return err
	}

	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	dir, err := os.Open(dataDir) // #nosec G304 -- the data directory
	if err != nil {
		return err
	}

	defer func() { _ = dir.Close() }()

	return dir.Sync()
}

func (m *Manager) Removed() <-chan struct{} {
	return m.removed
}

func (m *Manager) MarkRemoved(reason string) {
	m.removedOnce.Do(func() {
		if err := writeRemovedMarker(m.dataDir, reason); err != nil {
			logger.RaftLog.Error("Failed to persist that this node was removed from the cluster", zap.Error(err))
		}

		logger.RaftLog.Error("This node was removed from the cluster; stopping it", zap.String("reason", reason))

		close(m.removed)
	})
}

func (m *Manager) DemoteVoter(nodeID string) error {
	if err := m.raft.DemoteVoter(raft.ServerID(nodeID), 0, 0).Error(); err != nil {
		return fmt.Errorf("demote voter %s: %w", nodeID, err)
	}

	return nil
}

func (m *Manager) voter() bool {
	for _, s := range m.Servers() {
		if s.NodeID == m.raftID {
			return s.Suffrage == "voter"
		}
	}

	return false
}

func (m *Manager) mayBeRemoved(leaderless time.Duration) bool {
	return !m.voter() || leaderless >= removalLeaderlessFor
}

func (m *Manager) watchRemoval() {
	ticker := time.NewTicker(removalTick)
	defer ticker.Stop()

	lastLeader := time.Now()

	var lastProbe time.Time

	for {
		select {
		case <-m.shutdownCh:
			return
		case <-m.removed:
			return
		case now := <-ticker.C:
			if m.HasLeader() {
				lastLeader = now
				continue
			}

			if !m.mayBeRemoved(now.Sub(lastLeader)) || now.Sub(lastProbe) < removalProbeInterval {
				continue
			}

			lastProbe = now

			if peer := m.probeRemoval(); peer != "" {
				m.MarkRemoved("peer " + peer + " reported that this node was removed from the cluster")
			}
		}
	}
}

func (m *Manager) probeRemoval() string {
	if m.probeClient == nil {
		return ""
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		select {
		case <-m.shutdownCh:
			cancel()
		case <-ctx.Done():
		}
	}()

	for _, s := range m.Servers() {
		if s.NodeID == m.raftID {
			continue
		}

		resp, err := m.probeClient.do(ctx, s.Address, s.NodeID, leaderHTTPRequest{
			method:           http.MethodGet,
			path:             ClusterStatusPath,
			maxResponseBytes: maxRemovalProbeAnswer,
			timeout:          removalProbeTimeout,
		})
		if err != nil {
			continue
		}

		if removedAnswer(resp.StatusCode, resp.Body) {
			return s.NodeID
		}
	}

	return ""
}

func removedAnswer(status int, body []byte) bool {
	return status == http.StatusGone && ForwardErrorCode(decodeForwardError(body, status)) == ForwardCodeRemoved
}

func (m *Manager) checkRemovedAnswer(peerID string, status int, body []byte) {
	if removedAnswer(status, body) {
		m.MarkRemoved("peer " + peerID + " reported that this node was removed from the cluster")
	}
}
