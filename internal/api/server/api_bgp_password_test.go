// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ellanetworks/core/internal/api/server"
	"github.com/ellanetworks/core/internal/db"
)

func TestCreateBGPPeerPasswordBytes(t *testing.T) {
	for _, test := range []struct {
		name     string
		password string
		status   int
	}{
		{name: "empty", status: http.StatusCreated},
		{name: "80 bytes", password: strings.Repeat("x", 80), status: http.StatusCreated},
		{name: "81 bytes", password: strings.Repeat("x", 81), status: http.StatusBadRequest},
		{name: "40 runes 80 bytes", password: strings.Repeat("é", 40), status: http.StatusCreated},
		{name: "41 runes 82 bytes", password: strings.Repeat("é", 41), status: http.StatusBadRequest},
		{name: "uint16 overflow", password: strings.Repeat("x", 65536), status: http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			env, client, token := newAuthedTestEnv(t)
			params := &CreateBGPPeerParams{Address: "192.0.2.1", RemoteAS: 65001, HoldTime: 90, Password: test.password}

			code, response, err := createBGPPeer(env.Server.URL, client, token, params)
			if err != nil {
				t.Fatal(err)
			}

			if code != test.status {
				t.Fatalf("status = %d, want %d", code, test.status)
			}

			peers, err := env.DB.ListAllBGPPeers(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if test.status == http.StatusBadRequest {
				if response.Error != "password must not exceed 80 bytes" {
					t.Fatalf("unexpected validation error: %q", response.Error)
				}

				if len(peers) != 0 {
					t.Fatal("rejected password was persisted")
				}

				return
			}

			if len(peers) != 1 || peers[0].Password != test.password {
				t.Fatal("valid password was not persisted unchanged")
			}
		})
	}
}

func TestUpdateBGPPeerPasswordBytes(t *testing.T) {
	valid := strings.Repeat("x", 80)
	oversized := strings.Repeat("x", 81)
	utf8Valid := strings.Repeat("é", 40)
	utf8Oversized := strings.Repeat("é", 41)
	empty := ""

	for _, test := range []struct {
		name     string
		stored   string
		password *string
		status   int
		want     string
	}{
		{name: "preserve", stored: valid, status: http.StatusOK, want: valid},
		{name: "clear", stored: valid, password: &empty, status: http.StatusOK},
		{name: "80 bytes", password: &valid, status: http.StatusOK, want: valid},
		{name: "81 bytes", stored: valid, password: &oversized, status: http.StatusBadRequest, want: valid},
		{name: "40 runes 80 bytes", password: &utf8Valid, status: http.StatusOK, want: utf8Valid},
		{name: "41 runes 82 bytes", stored: valid, password: &utf8Oversized, status: http.StatusBadRequest, want: valid},
		{name: "legacy preserve", stored: oversized, status: http.StatusBadRequest, want: oversized},
		{name: "legacy replace", stored: oversized, password: &valid, status: http.StatusOK, want: valid},
		{name: "legacy clear", stored: oversized, password: &empty, status: http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			env, client, token := newAuthedTestEnv(t)
			peer := &db.BGPPeer{Address: "192.0.2.1", RemoteAS: 65001, HoldTime: 90, Password: test.stored, Description: "original"}

			if err := env.DB.CreateBGPPeer(t.Context(), peer); err != nil {
				t.Fatal(err)
			}

			params := server.UpdateBGPPeerParams{
				Address:     peer.Address,
				RemoteAS:    peer.RemoteAS,
				HoldTime:    peer.HoldTime,
				Password:    test.password,
				Description: "updated",
			}
			url := fmt.Sprintf("%s/api/v1/networking/bgp/peers/%d", env.Server.URL, peer.ID)

			code, response, err := apiDo[UpdateBGPPeerResponse](client, http.MethodPut, url, token, params)
			if err != nil {
				t.Fatal(err)
			}

			if code != test.status {
				t.Fatalf("status = %d, want %d", code, test.status)
			}

			stored, err := env.DB.GetBGPPeer(t.Context(), peer.ID)
			if err != nil {
				t.Fatal(err)
			}

			if stored.Password != test.want {
				t.Fatal("unexpected stored password")
			}

			wantDescription := params.Description
			if test.status == http.StatusBadRequest {
				wantDescription = peer.Description

				if response.Error != "password must not exceed 80 bytes" {
					t.Fatalf("unexpected validation error: %q", response.Error)
				}
			}

			if stored.Description != wantDescription {
				t.Fatalf("description = %q, want %q", stored.Description, wantDescription)
			}
		})
	}
}
