// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upflink

import (
	"context"
	"errors"
	"fmt"

	"github.com/ellanetworks/core/internal/models"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const errorDomain = "upf.ellanetworks.com"

var (
	ErrDisconnected       = errors.New("UPF control connection unavailable")
	ErrEnrollmentRequired = errors.New("a UPF invitation is required for this key")
	ErrInvalidInvitation  = errors.New("invalid, expired or already used UPF invitation")
	ErrOutcomeUnknown     = errors.New("UPF command sent but no reply received")
	ErrSessionDeleted     = errors.New("UPF session was already deleted")
	ErrNotAllowed         = errors.New("UPF name is not in this core's allowed-upfs")
)

var knownErrors = []struct {
	err    error
	reason string
	code   codes.Code
}{
	{models.ErrSessionNotFound, "SESSION_NOT_FOUND", codes.NotFound},
	{models.ErrNetworkInstanceUnavailable, "NETWORK_INSTANCE_UNAVAILABLE", codes.FailedPrecondition},
	{models.ErrDatapathCapacity, "DATAPATH_CAPACITY", codes.ResourceExhausted},
	{models.ErrSessionUnrecoverable, "SESSION_UNRECOVERABLE", codes.Aborted},
	{models.ErrUsageOutcomeUnknown, "USAGE_OUTCOME_UNKNOWN", codes.Unknown},
	{ErrSessionDeleted, "SESSION_DELETED", codes.FailedPrecondition},
	{ErrDisconnected, "NOT_ASSOCIATED", codes.FailedPrecondition},
	{ErrInvalidInvitation, "INVALID_INVITATION", codes.PermissionDenied},
	{ErrEnrollmentRequired, "ENROLLMENT_REQUIRED", codes.FailedPrecondition},
	{ErrNotAllowed, "NOT_ALLOWED", codes.PermissionDenied},
}

func reasonOf(err error) (string, codes.Code, bool) {
	for _, k := range knownErrors {
		if errors.Is(err, k.err) {
			return k.reason, k.code, true
		}
	}

	return "", codes.Unknown, false
}

func errorForReason(reason, message string) error {
	for _, k := range knownErrors {
		if k.reason == reason {
			if message == "" || message == k.err.Error() {
				return k.err
			}

			return fmt.Errorf("%w: %s", k.err, message)
		}
	}

	return errors.New(message)
}

func toStatus(err error) error {
	if err == nil {
		return nil
	}

	if _, ok := status.FromError(err); ok {
		return err
	}

	if reason, code, ok := reasonOf(err); ok {
		st, detailErr := status.New(code, err.Error()).WithDetails(&errdetails.ErrorInfo{Reason: reason, Domain: errorDomain})
		if detailErr != nil {
			return status.Error(code, err.Error())
		}

		return st.Err()
	}

	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, err.Error())
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, err.Error())
	default:
		return status.Error(codes.Unknown, err.Error())
	}
}

func fromStatus(err error, mutating bool) error {
	if err == nil {
		return nil
	}

	st := status.Convert(err)
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.GetDomain() == errorDomain {
			return errorForReason(info.GetReason(), st.Message())
		}
	}

	switch st.Code() {
	case codes.DeadlineExceeded, codes.Canceled:
		if mutating {
			return errors.Join(ErrOutcomeUnknown, err)
		}
	case codes.Unavailable:
		if mutating {
			return errors.Join(ErrOutcomeUnknown, ErrDisconnected, err)
		}

		return errors.Join(ErrDisconnected, err)
	}

	return err
}
