// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUPFInvitationSingleUse(t *testing.T) {
	d := newStandaloneDB(t)
	ctx := t.Context()
	digest := bytes.Repeat([]byte{3}, 32)
	key := strings.Repeat("a", 64)
	other := strings.Repeat("b", 64)

	expires := time.Now().Add(time.Hour)
	if err := d.CreateUPFInvitation(ctx, "edge", digest, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}

	if err := d.RedeemUPFInvitation(ctx, "edge", key, "", digest); !errors.Is(err, ErrUPFInvitationInvalid) {
		t.Fatal("expired invitation", err)
	}

	if err := d.CreateUPFInvitation(ctx, "edge", digest, expires); err != nil {
		t.Fatal(err)
	}

	if err := d.CreateUPFInvitation(ctx, "edge", bytes.Repeat([]byte{2}, 32), expires); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("duplicate invitation: %v", err)
	}

	if err := d.RedeemUPFInvitation(ctx, "different-name", key, "", digest); !errors.Is(err, ErrUPFInvitationInvalid) {
		t.Fatal("name mismatch", err)
	}

	if err := d.RedeemUPFInvitation(ctx, "edge", "invalid-pin", "", digest); err == nil {
		t.Fatal("invalid pin saved")
	}

	var wg sync.WaitGroup

	results := make(chan error, 2)

	for _, pin := range []string{key, other} {
		wg.Go(func() { results <- d.RedeemUPFInvitation(ctx, "edge", pin, "", digest) })
	}

	wg.Wait()
	close(results)

	var accepted, denied int

	for err := range results {
		switch {
		case err == nil:
			accepted++
		case errors.Is(err, ErrUPFInvitationInvalid):
			denied++
		default:
			t.Fatal(err)
		}
	}

	if accepted != 1 || denied != 1 {
		t.Fatalf("accepted=%d denied=%d", accepted, denied)
	}

	if err := d.CreateUPFInvitation(ctx, "edge", digest, expires); !errors.Is(err, ErrAlreadyExists) {
		t.Fatal("invited already enrolled name", err)
	}
}
