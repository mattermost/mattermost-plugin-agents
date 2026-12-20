// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import "errors"

var (
	ErrValidation      = errors.New("validation error")
	ErrNotFound        = errors.New("routine not found")
	ErrForbidden       = errors.New("forbidden")
	ErrDisabled        = errors.New("routines are disabled")
	ErrStaleUpdate     = errors.New("routine was changed by another update")
	ErrLimitExceeded   = errors.New("routine limit exceeded")
	ErrNotClaimed      = errors.New("routine fire not claimed")
	ErrAlreadyRunning  = errors.New("routine is already running")
	ErrNotRunning      = errors.New("routine is not running")
	ErrChannelDeferred = errors.New("channel delivery is not available yet")
)
