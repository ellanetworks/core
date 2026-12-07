// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/upflink"
)

type UPFStatus struct {
	Shared         bool      `json:"shared,omitempty"`
	Revocable      bool      `json:"revocable,omitempty"`
	FlowAccounting *bool     `json:"flowAccounting,omitempty"`
	Fingerprint    string    `json:"fingerprint,omitempty"`
	Address        string    `json:"address,omitempty"`
	Draining       bool      `json:"draining"`
	Name           string    `json:"name"`
	State          string    `json:"state"`
	Instances      []string  `json:"networkInstances"`
	Sessions       uint32    `json:"sessions"`
	Capacity       uint32    `json:"capacity"`
	N3             []string  `json:"advertisedN3"`
	N6             []string  `json:"defaultN6"`
	LastSeen       time.Time `json:"lastSeen,omitzero"`
}

type UPFAdmissionFunc func(ctx context.Context, name, action string) error

type InvalidUPFAdmission string

func (e InvalidUPFAdmission) Error() string { return string(e) }

func SetUPFAdmission(set UPFAdmissionFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if set == nil {
			writeError(r.Context(), w, http.StatusConflict, "This core does not have a UPF pool", nil, logger.APILog)
			return
		}

		var p struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid UPF admission request", err, logger.APILog)
			return
		}

		name := r.PathValue("name")
		if err := set(r.Context(), name, p.Action); err != nil {
			var invalid InvalidUPFAdmission
			if errors.As(err, &invalid) {
				writeError(r.Context(), w, http.StatusBadRequest, invalid.Error(), nil, logger.APILog)
			} else {
				writeError(r.Context(), w, http.StatusInternalServerError, "Could not update UPF admission", err, logger.APILog)
			}

			return
		}

		logger.LogAuditEvent(r.Context(), "update_upf_admission", getEmailFromContext(r), getClientIP(r), p.Action+" UPF "+name)
		writeResponse(r.Context(), w, SuccessResponse{Message: "UPF admission updated"}, http.StatusOK, logger.APILog)
	})
}

type UPFInvitation struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type InviteUPFFunc func(context.Context, string) (UPFInvitation, error)

func InviteUPF(invite InviteUPFFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if invite == nil {
			writeError(r.Context(), w, http.StatusConflict, "Configure a UPF link listener on this core first", nil, logger.APILog)
			return
		}

		var params struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&params); err != nil || !upflink.ValidName(params.Name) {
			writeError(r.Context(), w, http.StatusBadRequest, "Enter a UPF name (1–128 letters, digits, dots, colons, underscores or hyphens, starting with a letter or digit; local is reserved)", nil, logger.APILog)
			return
		}

		res, err := invite(r.Context(), params.Name)
		if errors.Is(err, db.ErrAlreadyExists) {
			writeError(r.Context(), w, http.StatusConflict, "A worker or unexpired invitation already uses this name", nil, logger.APILog)
			return
		}

		var invalid InvalidUPFAdmission
		if errors.As(err, &invalid) {
			writeError(r.Context(), w, http.StatusBadRequest, invalid.Error(), nil, logger.APILog)
			return
		}

		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Could not create UPF invitation", err, logger.APILog)
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		logger.LogAuditEvent(r.Context(), "invite_upf", getEmailFromContext(r), getClientIP(r), "Invited UPF "+params.Name)
		writeResponse(r.Context(), w, res, http.StatusCreated, logger.APILog)
	})
}

func ListUPFs(list func() []UPFStatus, store *db.Database, enrollment, admission bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		items := []UPFStatus{}
		if list != nil {
			items = list()
		}

		if enrollment || store.ClusterEnabled() {
			names, err := store.PendingUPFInvitations(r.Context())
			if err != nil {
				writeError(r.Context(), w, http.StatusInternalServerError, "Could not list pending UPF invitations", err, logger.APILog)
				return
			}

			shared, err := store.SharedUPFNames(r.Context())
			if err != nil {
				writeError(r.Context(), w, http.StatusInternalServerError, "Could not list enrolled UPFs", err, logger.APILog)
				return
			}

			records := map[string]bool{}
			for _, n := range names {
				records[n] = false
			}

			for _, n := range shared {
				records[n] = true
			}

			out := items[:0]
			for _, s := range items {
				if s.Shared && !records[s.Name] {
					continue
				}

				s.Revocable = records[s.Name]
				delete(records, s.Name)
				out = append(out, s)
			}

			items = out
			for n, revocable := range records {
				items = append(items, UPFStatus{Name: n, State: "awaiting connection", Revocable: revocable, Instances: []string{}, N3: []string{}, N6: []string{}})
			}

			slices.SortFunc(items, func(a, b UPFStatus) int { return strings.Compare(a.Name, b.Name) })
		}

		writeResponse(r.Context(), w, struct {
			Items             []UPFStatus `json:"items"`
			EnrollmentEnabled bool        `json:"enrollmentEnabled"`
			AdmissionEnabled  bool        `json:"admissionEnabled"`
		}{items, enrollment, admission}, http.StatusOK, logger.APILog)
	})
}

func RevokeUPF(store *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")

		err := store.SetSharedUPF(r.Context(), name, "revoke")
		if errors.Is(err, db.ErrNotFound) {
			writeError(r.Context(), w, http.StatusNotFound, "Unknown UPF enrollment", nil, logger.APILog)
			return
		}

		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Could not revoke UPF enrollment", err, logger.APILog)
			return
		}

		logger.LogAuditEvent(r.Context(), "revoke_upf", getEmailFromContext(r), getClientIP(r), "Revoked UPF "+name)
		writeResponse(r.Context(), w, SuccessResponse{Message: "UPF enrollment revoked"}, http.StatusOK, logger.APILog)
	})
}
