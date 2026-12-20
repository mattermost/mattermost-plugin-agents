// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import (
	"errors"
	"fmt"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
)

// FireLeases marks a claimed fire as alive on some node. The running node
// renews the lease while the turn runs; a running row without a lease belongs
// to a node that stopped, so the stale-run sweep can finalize it.
type FireLeases interface {
	Renew(routineID string, claimedAt int64, ttl time.Duration) error
	Release(routineID string, claimedAt int64) error
	Held(routineID string, claimedAt int64) (bool, error)
}

// KVClient is the plugin KV surface KVFireLeases needs.
type KVClient interface {
	KVGet(key string, value any) error
	KVSetWithExpiry(key string, value any, ttl time.Duration) error
	KVDelete(key string) error
}

// KVFireLeases stores fire leases in the plugin KV store with an expiry.
type KVFireLeases struct {
	KV KVClient
}

const fireLeaseKeyPrefix = "routine_lease_"

func fireLeaseKey(routineID string, claimedAt int64) string {
	return fmt.Sprintf("%s%s_%d", fireLeaseKeyPrefix, routineID, claimedAt)
}

// Renew implements FireLeases.
func (l KVFireLeases) Renew(routineID string, claimedAt int64, ttl time.Duration) error {
	return l.KV.KVSetWithExpiry(fireLeaseKey(routineID, claimedAt), true, ttl)
}

// Release implements FireLeases.
func (l KVFireLeases) Release(routineID string, claimedAt int64) error {
	return l.KV.KVDelete(fireLeaseKey(routineID, claimedAt))
}

// Held implements FireLeases.
func (l KVFireLeases) Held(routineID string, claimedAt int64) (bool, error) {
	var held bool
	if err := l.KV.KVGet(fireLeaseKey(routineID, claimedAt), &held); err != nil {
		if errors.Is(err, mmapi.ErrKVNotFound) {
			return false, nil
		}
		return false, err
	}
	return held, nil
}
