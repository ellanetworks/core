// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ellanetworks/core/internal/encryption/keymanager"
)

type fakeClusterKeys struct {
	reply *keymanager.JoinReply
	err   error
	sent  []string
}

func (f *fakeClusterKeys) JoinReply(context.Context, *keymanager.JoinOffer) (*keymanager.JoinReply, error) {
	return f.reply, f.err
}

func (f *fakeClusterKeys) KeyFileFor(context.Context) (*keymanager.JoinReply, error) {
	if f.err != nil {
		return nil, f.err
	}

	return &keymanager.JoinReply{KeyFile: append([]byte(nil), f.reply.KeyFile...), Keys: f.reply.Keys}, nil
}

func (f *fakeClusterKeys) KeyFileSent(_ context.Context, nodeID string) {
	f.sent = append(f.sent, nodeID)
}

func postKeyFile(t *testing.T, peer string) *httptest.ResponseRecorder {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, keymanager.KeyFilePath, nil)
	if peer != "" {
		r = r.WithContext(context.WithValue(r.Context(), peerNodeIDCtxKey{}, peer))
	}

	w := httptest.NewRecorder()
	ClusterEncryptionKeyFile().ServeHTTP(w, r)

	return w
}

func TestTheKeyFileGoesToAPeerOnly(t *testing.T) {
	keys := &fakeClusterKeys{reply: &keymanager.JoinReply{KeyFile: []byte("key file\n"), Keys: []string{"fp"}}}
	SetClusterKeys(keys)
	t.Cleanup(func() { SetClusterKeys(nil) })

	if w := postKeyFile(t, ""); w.Code != http.StatusForbidden {
		t.Fatalf("status without a peer = %d, want 403", w.Code)
	}

	w := postKeyFile(t, "node-2")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body)
	}

	var got keymanager.JoinReply
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || string(got.KeyFile) != "key file\n" {
		t.Fatalf("reply = %+v, %v", got, err)
	}

	if len(keys.sent) != 1 || keys.sent[0] != "node-2" {
		t.Fatalf("sent to %v, want node-2", keys.sent)
	}
}

func TestTheKeyFileIsNotSentWhenItCannotBe(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{err: fmt.Errorf("%w: pkcs11", keymanager.ErrKeyRefused), want: http.StatusPreconditionFailed},
		{err: fmt.Errorf("%w: locked", keymanager.ErrKeyUnavailable), want: http.StatusServiceUnavailable},
	} {
		keys := &fakeClusterKeys{err: tc.err}
		SetClusterKeys(keys)

		if w := postKeyFile(t, "node-2"); w.Code != tc.want {
			t.Fatalf("%v: status = %d, want %d", tc.err, w.Code, tc.want)
		}

		if len(keys.sent) != 0 {
			t.Fatalf("%v: recorded a sent key file", tc.err)
		}
	}

	SetClusterKeys(nil)

	if w := postKeyFile(t, "node-2"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status without keys = %d, want 503", w.Code)
	}
}
