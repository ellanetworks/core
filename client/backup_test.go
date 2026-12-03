// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package client_test

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ellanetworks/core/client"
)

func TestCreateBackup_Success(t *testing.T) {
	tmpDir := t.TempDir()
	tmpPath := filepath.Join(tmpDir, "ella_core.backup")

	fake := &fakeRequester{
		response: &client.RequestResponse{
			StatusCode: 200,
			Headers:    http.Header{},
			Result:     []byte(`{"message": "Backup created successfully"}`),
			Body:       io.NopCloser(strings.NewReader("backup data")),
		},
		err: nil,
	}
	clientObj := &client.Client{
		Requester: fake,
	}

	createBackupOpts := &client.CreateBackupParams{
		Path: tmpPath,
	}

	ctx := context.Background()

	err := clientObj.CreateBackup(ctx, createBackupOpts)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
}

func TestRestoreBackup_Success(t *testing.T) {
	tmpDir := t.TempDir()
	tmpPath := filepath.Join(tmpDir, "ella_core.backup")

	err := os.WriteFile(tmpPath, []byte("backup data"), 0o644)
	if err != nil {
		t.Fatalf("failed to write temp backup file: %v", err)
	}

	fake := &fakeRequester{
		response: &client.RequestResponse{
			StatusCode: 200,
			Headers:    http.Header{},
			Result:     []byte(`{"message": "Backup restored successfully"}`),
			Body:       io.NopCloser(strings.NewReader("")),
		},
		err: nil,
	}
	clientObj := &client.Client{
		Requester: fake,
	}

	restoreBackupOpts := &client.RestoreBackupParams{
		Path: tmpPath,
	}

	ctx := context.Background()

	err = clientObj.RestoreBackup(ctx, restoreBackupOpts)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
}

func TestRestoreBackup_ServerError(t *testing.T) {
	tmpPath := filepath.Join(t.TempDir(), "ella_core.backup")

	if err := os.WriteFile(tmpPath, []byte("backup data"), 0o644); err != nil {
		t.Fatalf("failed to write temp backup file: %v", err)
	}

	clientObj := &client.Client{
		Requester: &fakeRequester{
			response: &client.RequestResponse{
				StatusCode: 409,
				Headers:    http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"error":"the backup's encryption key is not configured"}`)),
			},
		},
	}

	err := clientObj.RestoreBackup(context.Background(), &client.RestoreBackupParams{Path: tmpPath})
	if err == nil || !strings.Contains(err.Error(), "409") || !strings.Contains(err.Error(), "encryption key is not configured") {
		t.Fatalf("expected the 409 and its message, got: %v", err)
	}
}

func TestCreateBackup_ServerError(t *testing.T) {
	tmpPath := filepath.Join(t.TempDir(), "ella_core.backup")

	clientObj := &client.Client{
		Requester: &fakeRequester{
			response: &client.RequestResponse{
				StatusCode: 503,
				Headers:    http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"error":"The encryption keys are locked"}`)),
			},
		},
	}

	err := clientObj.CreateBackup(context.Background(), &client.CreateBackupParams{Path: tmpPath})
	if err == nil || !strings.Contains(err.Error(), "503") || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("expected the 503 and its message, got: %v", err)
	}

	if _, statErr := os.Stat(tmpPath); statErr == nil {
		t.Fatal("the error response was written as a backup file")
	}
}
