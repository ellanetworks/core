// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server_test

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

type InitializeResponseResult struct {
	Message string `json:"message"`
	Token   string `json:"token"`
}

type InitializeResponse struct {
	Result InitializeResponseResult `json:"result"`
	Error  string                   `json:"error,omitempty"`
}

type InitializeParams struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func initialize(url string, client *http.Client, data *InitializeParams) (int, *InitializeResponse, error) {
	return apiDo[InitializeResponse](client, "POST", url+"/api/v1/init", "", data)
}

func TestInitializeInvalidInput(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "db.sqlite3")

	env, err := setupServer(dbPath)
	if err != nil {
		t.Fatalf("couldn't create test server: %s", err)
	}
	defer env.Server.Close()

	client := newTestClient(env.Server)

	tests := []struct {
		email    string
		password string
		error    string
	}{
		{
			email:    strings.Repeat("a", 257),
			password: Password,
			error:    "Invalid email format",
		},
		{
			email:    "abcdef",
			password: Password,
			error:    "Invalid email format",
		},
		{
			email:    "abcdef@",
			password: Password,
			error:    "Invalid email format",
		},
		{
			email:    "abcdef@gmail.",
			password: Password,
			error:    "Invalid email format",
		},
		{
			email:    strings.Repeat("a", 250) + "@ellanetworks.com",
			password: Password,
			error:    "Invalid email format",
		},
		{
			email:    "abcd@ef@ellanetworks.com",
			password: Password,
			error:    "Invalid email format",
		},
		{
			email:    "admin@ellanetworks.com",
			password: strings.Repeat("a", 73),
			error:    "password must be at most 72 bytes",
		},
	}

	for _, tt := range tests {
		t.Run(tt.email, func(t *testing.T) {
			initializeParams := &InitializeParams{
				Email:    tt.email,
				Password: tt.password,
			}

			statusCode, response, err := initialize(env.Server.URL, client, initializeParams)
			if err != nil {
				t.Fatalf("couldn't create user: %s", err)
			}

			if statusCode != http.StatusBadRequest {
				t.Fatalf("expected status %d, got %d", http.StatusBadRequest, statusCode)
			}

			if response.Error != tt.error {
				t.Fatalf("expected error %q, got %q", tt.error, response.Error)
			}
		})
	}
}
