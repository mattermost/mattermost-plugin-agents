// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/postrun"
	"github.com/stretchr/testify/require"
)

// memKV is an in-memory plugin KV store for post leases.
type memKV struct {
	mu   sync.Mutex
	data map[string]any
}

func (k *memKV) KVCompareAndSetWithExpiry(key string, oldValue, newValue any, _ time.Duration) (bool, error) {
	return k.KVCompareAndSet(key, oldValue, newValue)
}

func (k *memKV) KVCompareAndSet(key string, oldValue, newValue any) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.data == nil {
		k.data = map[string]any{}
	}
	current, held := k.data[key]
	switch {
	case oldValue == nil && held, oldValue != nil && current != oldValue:
		return false, nil
	case newValue == nil:
		delete(k.data, key)
	default:
		k.data[key] = newValue
	}
	return true, nil
}

func (k *memKV) LogWarn(string, ...any) {}

// acquireTestRun acquires postID for a run of c whose leases live in memory,
// for tests of a Conversations without a plugin KV store.
func acquireTestRun(t *testing.T, c *Conversations, postID string) *postrun.Run {
	t.Helper()
	run, err := postrun.New(&memKV{}, c.streamingService).Acquire(context.Background(), postID)
	require.NoError(t, err)
	return run
}
