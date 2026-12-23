// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

// Handlers for /cluster/pki/register on the cluster HTTP port.
//
// A joining node POSTs (cert, token) on the bootstrap ALPN. An
// already-pinned node may POST (cert) over the regular mTLS ALPN;
// the presenting cert's nodeID must match the new cert's URI nodeID
// so a member cannot overwrite another member's pin.

package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/ellanetworks/core/internal/cluster/listener"
	"github.com/ellanetworks/core/internal/cluster/pkiagent"
	"github.com/ellanetworks/core/internal/cluster/pkiissuer"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption/keymanager"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/pki"
	hraft "github.com/hashicorp/raft"
	"go.uber.org/zap"
)

const clusterPKIMaxBody = 32 * 1024

// ClusterPKIRegister handles POST /cluster/pki/register. On the
// bootstrap ALPN it requires a valid join token; on the mTLS ALPN
// the presenting peer cert's nodeID must equal the requested
// nodeID, restricting re-pinning to the cert's owner.
func ClusterPKIRegister(svc *pkiissuer.Service) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, clusterPKIMaxBody))
		if err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "read body", err, logger.APILog)
			return
		}

		var req pkiagent.RegisterRequest
		if err := json.Unmarshal(body, &req); err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "decode body", err, logger.APILog)
			return
		}

		normalizedNodeID, err := pki.NormalizeNodeID(string(req.NodeID))
		if err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "node-id must be a UUID or a legacy integer node id", err, logger.APILog)
			return
		}

		req.NodeID = pki.NodeID(normalizedNodeID)

		peerNodeID, hasPeer := peerNodeIDFromContext(r.Context())

		var (
			fp       string
			pins     []db.ClusterNodeCert
			keyReply *keymanager.JoinReply
		)

		switch {
		case hasPeer:
			// mTLS path: the cert's owner is the only caller who
			// may re-pin its nodeID.
			if peerNodeID != string(req.NodeID) {
				writeError(r.Context(), w, http.StatusForbidden,
					"node-id in body does not match presenting peer cert", nil, logger.APILog)

				return
			}

			fp, pins, err = svc.RegisterCert(r.Context(), string(req.NodeID), []byte(req.CertPEM))
			if err != nil {
				writeError(r.Context(), w, clusterPKIStatus(err, http.StatusBadRequest), "register cert", err, logger.APILog)
				return
			}

		default:
			if req.Token == "" {
				writeError(r.Context(), w, http.StatusUnauthorized,
					"join token required on bootstrap path", nil, logger.APILog)

				return
			}

			keys := loadClusterKeys()
			if keys != nil {
				if err := svc.VerifyJoinToken(r.Context(), req.Token); err != nil {
					writeError(r.Context(), w, clusterPKIStatus(err, http.StatusUnauthorized),
						clusterPKIMessage(err, "redeem join token"), err, logger.APILog)

					return
				}

				keyReply, err = keys.JoinReply(r.Context(), req.Encryption)
				if err != nil {
					writeClusterKeyError(r.Context(), w, err)
					return
				}

				if keyReply != nil {
					defer clear(keyReply.KeyFile)
				}
			}

			fp, pins, err = svc.RedeemJoinToken(r.Context(), req.Token, string(req.NodeID), []byte(req.CertPEM))
			if err != nil {
				writeError(r.Context(), w, clusterPKIStatus(err, http.StatusUnauthorized),
					clusterPKIMessage(err, "redeem join token"), err, logger.APILog)

				return
			}

			if keyReply != nil && len(keyReply.KeyFile) > 0 {
				keys.KeyFileSent(r.Context(), string(req.NodeID))
			}
		}

		records := make([]pkiagent.PinRecord, 0, len(pins))
		for _, p := range pins {
			records = append(records, pkiagent.PinRecord{NodeID: pki.NodeID(p.NodeID), Fingerprint: p.Fingerprint})
		}

		out, err := json.Marshal(pkiagent.RegisterResponse{
			Fingerprint: fp,
			Pins:        records,
			Encryption:  keyReply,
		})
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "encode the registration", err, logger.APILog)
			return
		}

		defer clear(out)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(out)
	})
}

func clusterPKIStatus(err error, deny int) int {
	switch {
	case errors.Is(err, db.ErrMigrationPending),
		errors.Is(err, db.ErrProposeTimeout),
		errors.Is(err, db.ErrNotFound),
		errors.Is(err, hraft.ErrNotLeader):
		return http.StatusServiceUnavailable

	case errors.Is(err, db.ErrOutcomeUnknown):
		return http.StatusConflict

	default:
		return deny
	}
}

func clusterPKIMessage(err error, fallback string) string {
	switch {
	case errors.Is(err, db.ErrJoinTokenExpired),
		errors.Is(err, db.ErrJoinTokenAlreadyConsumed),
		errors.Is(err, db.ErrJoinTokenNodeMismatch):
		return err.Error()

	default:
		return fallback
	}
}

// RegisterBootstrapALPN dispatches POST /cluster/pki/register on
// the bootstrap ALPN (no client cert) and closes the connection
// after one request.
func RegisterBootstrapALPN(ln *listener.Listener, svc *pkiissuer.Service) {
	register := ClusterPKIRegister(svc)

	ln.Register(listener.ALPNPKIBootstrap, func(conn net.Conn) {
		defer func() { _ = conn.Close() }()

		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))

		br := bufio.NewReader(conn)

		req, err := http.ReadRequest(br)
		if err != nil {
			logger.APILog.Warn("bootstrap: read request", zap.Error(err))
			return
		}

		if req.Method != http.MethodPost || req.URL.Path != "/cluster/pki/register" {
			writeInlineResponse(conn, http.StatusNotFound, "only POST /cluster/pki/register is served on the bootstrap ALPN")
			return
		}

		bw := &bufferedResponseWriter{header: http.Header{}}
		register.ServeHTTP(bw, req)
		bw.writeTo(conn)
		clear(bw.body)
	})
}

type bufferedResponseWriter struct {
	header http.Header
	status int
	body   []byte
}

func (b *bufferedResponseWriter) Header() http.Header { return b.header }
func (b *bufferedResponseWriter) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}

func (b *bufferedResponseWriter) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}

	b.body = append(b.body, p...)

	return len(p), nil
}

func (b *bufferedResponseWriter) writeTo(conn net.Conn) {
	if b.status == 0 {
		b.status = http.StatusOK
	}

	resp := &http.Response{
		StatusCode:    b.status,
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        b.header,
		Body:          io.NopCloser(bytes.NewReader(b.body)),
		ContentLength: int64(len(b.body)),
	}

	_ = resp.Write(conn)
}

func writeInlineResponse(conn net.Conn, status int, msg string) {
	resp := &http.Response{
		StatusCode:    status,
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": []string{"text/plain"}},
		Body:          io.NopCloser(bytes.NewReader([]byte(msg))),
		ContentLength: int64(len(msg)),
	}

	_ = resp.Write(conn)
}
