package main

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/matrix"
	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/store/kvstore"
)

func TestABurstInOneChannelKeepsItsOrder(t *testing.T) {
	const burst = 400
	posts := make([]*model.Post, burst)
	for i := range posts {
		posts[i] = oldPost(fmt.Sprintf("p%03d", i), "mm-ada", fmt.Sprintf("message %03d", i), 0)
	}
	p, hs, api := historyFixture(t, posts...)
	api.On("GetProfileImage", mock.Anything).Return([]byte{}, nil).Maybe()
	p.configuration.MatrixServerURL = "https://example.com"
	p.matrixClient = matrix.NewClientWithLoggerAndRateLimit(hs.server.URL, "as-token", "remote", matrix.NewTestLogger(t), matrix.GetRateLimitConfigByMode(matrix.RateLimitDisabled))
	p.matrixClient.SetServerDomain("example.com")
	p.mattermostToMatrixBridge.matrixClient = p.matrixClient
	p.eventQueue = NewEventQueue(4, 1000, p.logger, nil) // not running yet: Matrix is slow
	for _, post := range posts {
		p.sendOutbound(outboxOpPost, post, nil, historyChannel)
	}
	require.Eventually(t, func() bool { return p.eventQueue.Depth() == burst }, 5*time.Second, 10*time.Millisecond,
		"the whole burst waits in the queue")
	p.eventQueue.Start()
	defer p.eventQueue.Stop()

	require.Eventually(t, func() bool { return p.OutboundPending() == 0 }, 30*time.Second, 50*time.Millisecond)
	sent := hs.messages()
	require.Len(t, sent, burst)
	for i, m := range sent {
		require.Equal(t, fmt.Sprintf("message %03d", i), m.Body)
	}
}

// lookOnDelete looks at the bridge at the moment an entry is being removed.
type lookOnDelete struct {
	kvstore.KVStore
	look func(key string)
}

func (k *lookOnDelete) Delete(key string) error {
	k.look(key)
	return k.KVStore.Delete(key)
}

func TestAChangeThatIsJustDoneIsNotTakenForALeftover(t *testing.T) {
	p, _ := outboxFixture(t)
	var out, in bool
	p.kvstore = &lookOnDelete{KVStore: p.kvstore, look: func(key string) {
		if _, busy := p.outbox.inflight.Load(key); busy {
			out = true
		}
		if _, busy := p.inbox.inflight.Load(key); busy {
			in = true
		}
	}}
	p.outbox.inflight.Store("outbox_1", struct{}{})
	p.finishOutbound("c", "outbox_1")
	event := MatrixEvent{EventID: "$e", RoomID: "!r:hs"}
	p.inbox.inflight.Store(inboxKey(inboxKeyPrefix, "$e"), struct{}{})
	p.completeInbound(event)

	assert.True(t, out, "a change stays in flight until it has left the journal")
	assert.True(t, in, "an event stays in flight until it has left the journal")
	_, busy := p.outbox.inflight.Load("outbox_1")
	assert.False(t, busy)
}

func TestLeftoverMatrixEventsAreReplayedOldestFirst(t *testing.T) {
	p := inboxPlugin(t)
	for i, id := range []string{"$c", "$a", "$b"} {
		e := MatrixEvent{EventID: id, RoomID: "!r:hs", Type: "m.room.message", Timestamp: int64(i + 1)}
		data, err := json.Marshal(inboxEntry{Event: e, Received: 1})
		require.NoError(t, err)
		require.NoError(t, p.kvstore.Set(inboxKey(inboxKeyPrefix, id), data))
	}
	p.replayInbox(0)

	var order []string
	for {
		task, ok := p.eventQueue.lane("!r:hs").pop()
		if !ok {
			break
		}
		order = append(order, task.Payload.(MatrixEvent).EventID)
	}
	assert.Equal(t, []string{"$c", "$a", "$b"}, order)
}
