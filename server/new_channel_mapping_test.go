package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/matrix"
	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/store/kvstore"
)

// lateMapping is a store in which an administrator maps a channel at the last
// moment before the bridge saves its own mapping.
type lateMapping struct {
	kvstore.KVStore
	key, room string
}

func (l *lateMapping) Set(key string, value []byte) error {
	if key == l.key {
		_ = l.KVStore.Set(key, []byte(l.room))
	}
	return l.KVStore.Set(key, value)
}

func (l *lateMapping) SetIfAbsent(key string, value []byte) (bool, error) {
	if key == l.key {
		_ = l.KVStore.Set(key, []byte(l.room))
	}
	return l.KVStore.SetIfAbsent(key, value)
}

func TestTheAutomaticRoomDoesNotReplaceAMappingMadeMeanwhile(t *testing.T) {
	left := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/createRoom") {
			_, _ = w.Write([]byte(`{"room_id":"!automatic:example.com"}`))
			return
		}
		if strings.Contains(r.URL.Path, "/directory/room/") {
			_, _ = w.Write([]byte(`{"room_id":"!automatic:example.com"}`))
			return
		}
		left = left || strings.Contains(r.URL.Path, "!automatic:example.com/leave")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	key := kvstore.BuildChannelMappingKey("ch1")
	p := &Plugin{
		kvstore:       &lateMapping{KVStore: NewMemoryKVStore(), key: key, room: "!chosen:example.com"},
		matrixClient:  matrix.NewClientWithLoggerAndRateLimit(server.URL, "token", "bot", matrix.NewTestLogger(t), matrix.TestRateLimitConfig()),
		logger:        &localTestLogger{t: t},
		configuration: &configuration{EnableSync: true, MatrixServerURL: server.URL},
	}
	p.ChannelHasBeenCreated(nil, &model.Channel{Id: "ch1", Type: model.ChannelTypeOpen, Name: "town", DisplayName: "Town"})

	room, err := p.kvstore.Get(key)
	require.NoError(t, err)
	assert.Equal(t, "!chosen:example.com", string(room))
	bridged, err := p.kvstore.ListKeysWithPrefix(0, 10, kvstore.BuildRoomMappingKey(""))
	require.NoError(t, err)
	assert.Empty(t, bridged, "the unused room is not bridged")
	assert.True(t, left, "the bot leaves the unused room")
}
