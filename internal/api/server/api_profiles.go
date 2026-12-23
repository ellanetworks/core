// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/logger"
)

type CreateProfileParams struct {
	Name           string `json:"name"`
	UeAmbrUplink   string `json:"ue_ambr_uplink"`
	UeAmbrDownlink string `json:"ue_ambr_downlink"`
	// Allow4G / Allow5G are the subscriber access control (TS 23.501 §5.3.4):
	// whether subscribers on this profile may use 4G / 5G. Omitted
	// defaults to true (unrestricted).
	Allow4G *bool `json:"allow_4g,omitempty"`
	Allow5G *bool `json:"allow_5g,omitempty"`
}

type UpdateProfileParams struct {
	UeAmbrUplink   string `json:"ue_ambr_uplink"`
	UeAmbrDownlink string `json:"ue_ambr_downlink"`
	// Omitted leaves the current value unchanged.
	Allow4G *bool `json:"allow_4g,omitempty"`
	Allow5G *bool `json:"allow_5g,omitempty"`
}

type ProfileResponse struct {
	Name           string `json:"name"`
	UeAmbrUplink   string `json:"ue_ambr_uplink"`
	UeAmbrDownlink string `json:"ue_ambr_downlink"`
	Allow4G        bool   `json:"allow_4g"`
	Allow5G        bool   `json:"allow_5g"`
}

// boolOr returns *p when set, else def.
func boolOr(p *bool, def bool) bool {
	if p != nil {
		return *p
	}

	return def
}

type ProfileListItem struct {
	ProfileResponse
	SubscriberCount int `json:"subscriber_count"`
	PolicyCount     int `json:"policy_count"`
}

type ListProfilesResponse struct {
	Items      []ProfileListItem `json:"items"`
	Page       int               `json:"page"`
	PerPage    int               `json:"per_page"`
	TotalCount int               `json:"total_count"`
}

const (
	CreateProfileAction = "create_profile"
	UpdateProfileAction = "update_profile"
	DeleteProfileAction = "delete_profile"
)

const MaxNumProfiles = 12

func ListProfiles(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		page := atoiDefault(q.Get("page"), 1)
		perPage := atoiDefault(q.Get("per_page"), 25)

		if page < 1 {
			writeError(r.Context(), w, http.StatusBadRequest, "page must be >= 1", nil, logger.APILog)
			return
		}

		if perPage < 1 || perPage > 100 {
			writeError(r.Context(), w, http.StatusBadRequest, "per_page must be between 1 and 100", nil, logger.APILog)
			return
		}

		dbProfiles, total, err := dbInstance.ListProfilesPage(r.Context(), page, perPage)
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to list profiles", err, logger.APILog)
			return
		}

		items := make([]ProfileListItem, 0, len(dbProfiles))
		for _, p := range dbProfiles {
			subscribers, err := dbInstance.CountSubscribersInProfile(r.Context(), p.ID)
			if err != nil {
				writeError(r.Context(), w, http.StatusInternalServerError, "Failed to list profiles", err, logger.APILog)
				return
			}

			policies, err := dbInstance.CountPoliciesInProfile(r.Context(), p.ID)
			if err != nil {
				writeError(r.Context(), w, http.StatusInternalServerError, "Failed to list profiles", err, logger.APILog)
				return
			}

			items = append(items, ProfileListItem{
				ProfileResponse: ProfileResponse{
					Name:           p.Name,
					UeAmbrUplink:   p.UeAmbrUplink,
					UeAmbrDownlink: p.UeAmbrDownlink,
					Allow4G:        p.Allow4G,
					Allow5G:        p.Allow5G,
				},
				SubscriberCount: subscribers,
				PolicyCount:     policies,
			})
		}

		writeResponse(r.Context(), w, ListProfilesResponse{
			Items:      items,
			Page:       page,
			PerPage:    perPage,
			TotalCount: total,
		}, http.StatusOK, logger.APILog)
	})
}

func GetProfile(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if name == "" {
			writeError(r.Context(), w, http.StatusBadRequest, "Missing name parameter", nil, logger.APILog)
			return
		}

		dbProfile, err := dbInstance.GetProfile(r.Context(), name)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				writeError(r.Context(), w, http.StatusNotFound, "Profile not found", nil, logger.APILog)
				return
			}

			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to retrieve profile", err, logger.APILog)

			return
		}

		writeResponse(r.Context(), w, ProfileResponse{
			Name:           dbProfile.Name,
			UeAmbrUplink:   dbProfile.UeAmbrUplink,
			UeAmbrDownlink: dbProfile.UeAmbrDownlink,
			Allow4G:        dbProfile.Allow4G,
			Allow5G:        dbProfile.Allow5G,
		}, http.StatusOK, logger.APILog)
	})
}

func CreateProfile(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		email := getEmailFromContext(r)

		var params CreateProfileParams
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid request data", err, logger.APILog)
			return
		}

		if params.Name == "" {
			writeError(r.Context(), w, http.StatusBadRequest, "name is missing", nil, logger.APILog)
			return
		}

		if !isResourceNameValid(params.Name) {
			writeError(r.Context(), w, http.StatusBadRequest, "invalid name format - must be less than 256 characters", nil, logger.APILog)
			return
		}

		if params.UeAmbrUplink == "" || params.UeAmbrDownlink == "" {
			writeError(r.Context(), w, http.StatusBadRequest, "ue_ambr_uplink and ue_ambr_downlink are required", nil, logger.APILog)
			return
		}

		if !isValidBitrate(params.UeAmbrUplink) {
			writeError(r.Context(), w, http.StatusBadRequest, "invalid ue_ambr_uplink format", nil, logger.APILog)
			return
		}

		if !isValidBitrate(params.UeAmbrDownlink) {
			writeError(r.Context(), w, http.StatusBadRequest, "invalid ue_ambr_downlink format", nil, logger.APILog)
			return
		}

		numProfiles, err := dbInstance.CountProfiles(r.Context())
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to count profiles", err, logger.APILog)
			return
		}

		if numProfiles >= MaxNumProfiles {
			writeError(r.Context(), w, http.StatusBadRequest, "Maximum number of profiles reached ("+strconv.Itoa(MaxNumProfiles)+")", nil, logger.APILog)
			return
		}

		profile := &db.Profile{
			Name:           params.Name,
			UeAmbrUplink:   params.UeAmbrUplink,
			UeAmbrDownlink: params.UeAmbrDownlink,
			Allow4G:        boolOr(params.Allow4G, true),
			Allow5G:        boolOr(params.Allow5G, true),
		}

		for _, ambr := range []struct{ label, value string }{
			{"ue_ambr_uplink", params.UeAmbrUplink},
			{"ue_ambr_downlink", params.UeAmbrDownlink},
		} {
			if err := checkUeAmbrEncodable(profile.Allow4G, profile.Allow5G, ambr.label, ambr.value); err != nil {
				writeError(r.Context(), w, http.StatusBadRequest, err.Error(), nil, logger.APILog)
				return
			}
		}

		if err := dbInstance.CreateProfile(r.Context(), profile); err != nil {
			if errors.Is(err, db.ErrAlreadyExists) {
				writeError(r.Context(), w, http.StatusConflict, "Profile already exists", nil, logger.APILog)
				return
			}

			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to create profile", err, logger.APILog)

			return
		}

		writeResponse(r.Context(), w, SuccessResponse{Message: "Profile created successfully"}, http.StatusCreated, logger.APILog)

		logger.LogAuditEvent(r.Context(), CreateProfileAction, email, getClientIP(r), "User created profile: "+params.Name)
	})
}

func UpdateProfile(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		email := getEmailFromContext(r)

		name := r.PathValue("name")
		if name == "" {
			writeError(r.Context(), w, http.StatusBadRequest, "Missing name parameter", nil, logger.APILog)
			return
		}

		var params UpdateProfileParams
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid request data", err, logger.APILog)
			return
		}

		if params.UeAmbrUplink == "" || params.UeAmbrDownlink == "" {
			writeError(r.Context(), w, http.StatusBadRequest, "ue_ambr_uplink and ue_ambr_downlink are required", nil, logger.APILog)
			return
		}

		if !isValidBitrate(params.UeAmbrUplink) {
			writeError(r.Context(), w, http.StatusBadRequest, "invalid ue_ambr_uplink format", nil, logger.APILog)
			return
		}

		if !isValidBitrate(params.UeAmbrDownlink) {
			writeError(r.Context(), w, http.StatusBadRequest, "invalid ue_ambr_downlink format", nil, logger.APILog)
			return
		}

		existing, err := dbInstance.GetProfile(r.Context(), name)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				writeError(r.Context(), w, http.StatusNotFound, "Profile not found", nil, logger.APILog)
				return
			}

			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to retrieve profile", err, logger.APILog)

			return
		}

		profile := &db.Profile{
			Name:           name,
			UeAmbrUplink:   params.UeAmbrUplink,
			UeAmbrDownlink: params.UeAmbrDownlink,
			Allow4G:        boolOr(params.Allow4G, existing.Allow4G),
			Allow5G:        boolOr(params.Allow5G, existing.Allow5G),
		}

		for _, ambr := range []struct{ label, value string }{
			{"ue_ambr_uplink", params.UeAmbrUplink},
			{"ue_ambr_downlink", params.UeAmbrDownlink},
		} {
			if err := checkUeAmbrEncodable(profile.Allow4G, profile.Allow5G, ambr.label, ambr.value); err != nil {
				writeError(r.Context(), w, http.StatusBadRequest, err.Error(), nil, logger.APILog)
				return
			}
		}

		// Enabling 4G requires every binding to use a QCI-compatible 5QI
		// (TS 23.203 Table 6.1.7), so an existing 5G-only QoS class cannot become
		// an invalid QCI on S1AP.
		if profile.Allow4G {
			policies, err := dbInstance.ListPoliciesByProfile(r.Context(), existing.ID)
			if err != nil {
				writeError(r.Context(), w, http.StatusInternalServerError, "Failed to list policies", err, logger.APILog)
				return
			}

			// EPS has no slice to disambiguate two bindings on one data network,
			// and requires the APN to be unique across a subscriber's
			// configurations (TS 29.272 §7.3.35).
			seenDataNetwork := make(map[string]string, len(policies))

			for _, p := range policies {
				if !is4GCompatible5Qi(p.Var5qi) {
					writeError(r.Context(), w, http.StatusBadRequest,
						fmt.Sprintf("cannot enable 4G: policy %q uses 5QI %d with no QCI counterpart", p.Name, p.Var5qi),
						nil, logger.APILog)

					return
				}

				// Only the 4G bound is new: the policy's 5G encodability was
				// settled when it was written.
				for _, ambr := range []struct{ label, value string }{
					{"session_ambr_uplink", p.SessionAmbrUplink},
					{"session_ambr_downlink", p.SessionAmbrDownlink},
				} {
					if err := checkSessionAmbrEncodable(true, false, ambr.label, ambr.value); err != nil {
						writeError(r.Context(), w, http.StatusBadRequest,
							fmt.Sprintf("cannot enable 4G: policy %q has a %s EPS cannot carry: %s", p.Name, ambr.label, err),
							nil, logger.APILog)

						return
					}
				}

				if other, dup := seenDataNetwork[p.DataNetworkID]; dup {
					writeError(r.Context(), w, http.StatusBadRequest,
						fmt.Sprintf("cannot enable 4G: policies %q and %q use the same data network", other, p.Name),
						nil, logger.APILog)

					return
				}

				seenDataNetwork[p.DataNetworkID] = p.Name
			}
		}

		if err := dbInstance.UpdateProfile(r.Context(), profile); err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to update profile", err, logger.APILog)
			return
		}

		writeResponse(r.Context(), w, SuccessResponse{Message: "Profile updated successfully"}, http.StatusOK, logger.APILog)

		logger.LogAuditEvent(r.Context(), UpdateProfileAction, email, getClientIP(r), "User updated profile: "+name)
	})
}

func DeleteProfile(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		email := getEmailFromContext(r)

		name := r.PathValue("name")
		if name == "" {
			writeError(r.Context(), w, http.StatusBadRequest, "Missing name parameter", nil, logger.APILog)
			return
		}

		if _, err := dbInstance.GetProfile(r.Context(), name); err != nil {
			if errors.Is(err, db.ErrNotFound) {
				writeError(r.Context(), w, http.StatusNotFound, "Profile not found", nil, logger.APILog)
				return
			}

			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to retrieve profile", err, logger.APILog)

			return
		}

		subscribersExist, err := dbInstance.SubscribersInProfile(r.Context(), name)
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to check subscribers", err, logger.APILog)
			return
		}

		if subscribersExist {
			writeError(r.Context(), w, http.StatusConflict, "Profile has subscribers", nil, logger.APILog)
			return
		}

		profile, err := dbInstance.GetProfile(r.Context(), name)
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to retrieve profile", err, logger.APILog)
			return
		}

		partners, err := dbInstance.ListRoamingPartners(r.Context())
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to check roaming partners", err, logger.APILog)
			return
		}

		for _, partner := range partners {
			if partner.ProfileID == profile.ID {
				writeError(r.Context(), w, http.StatusConflict, "Profile is used by roaming partner "+partner.Name, nil, logger.APILog)
				return
			}
		}

		policyCount, err := dbInstance.CountPoliciesInProfile(r.Context(), profile.ID)
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to check policies", err, logger.APILog)
			return
		}

		if policyCount > 0 {
			writeError(r.Context(), w, http.StatusConflict, "Profile has policies", nil, logger.APILog)
			return
		}

		if err := dbInstance.DeleteProfile(r.Context(), name); err != nil {
			if errors.Is(err, db.ErrNotFound) {
				writeError(r.Context(), w, http.StatusNotFound, "Profile not found", nil, logger.APILog)
				return
			}

			if errors.Is(err, db.ErrInUse) {
				writeError(r.Context(), w, http.StatusConflict, "Profile is in use", nil, logger.APILog)
				return
			}

			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to delete profile", err, logger.APILog)

			return
		}

		writeResponse(r.Context(), w, SuccessResponse{Message: "Profile deleted successfully"}, http.StatusOK, logger.APILog)

		logger.LogAuditEvent(r.Context(), DeleteProfileAction, email, getClientIP(r), "User deleted profile: "+name)
	})
}
