// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package client_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/ellanetworks/core/client"
)

func TestRotateEncryptionKeys_Success(t *testing.T) {
	fake := &fakeRequester{
		response: &client.RequestResponse{
			StatusCode: 200,
			Headers:    http.Header{},
			Result:     []byte(`{"message": "Encryption keys rotated"}`),
		},
	}
	clientObj := &client.Client{Requester: fake}

	if err := clientObj.RotateEncryptionKeys(context.Background()); err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	if fake.lastOpts.Path != "api/v1/encryption/rotate" || fake.lastOpts.Method != "POST" {
		t.Fatalf("unexpected request: %s %s", fake.lastOpts.Method, fake.lastOpts.Path)
	}
}

func TestRotateEncryptionKeys_Failure(t *testing.T) {
	fake := &fakeRequester{err: errors.New("409 conflict")}
	clientObj := &client.Client{Requester: fake}

	if err := clientObj.RotateEncryptionKeys(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
}
