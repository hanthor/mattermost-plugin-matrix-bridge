package main

import (
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/store/kvstore"
)

func TestNewRoomPostsHoldsOnlyWhileARoomIsBeingCreated(t *testing.T) {
	var held newRoomPosts
	assert.False(t, held.hold("ch", "early"), "no room is being created")

	held.begin("ch")
	assert.True(t, held.hold("ch", "one"))
	assert.True(t, held.hold("ch", "two"))
	assert.False(t, held.hold("other", "x"), "only that channel waits")
	assert.Equal(t, []string{"one", "two"}, held.end("ch"), "in the order they were posted")

	assert.False(t, held.hold("ch", "late"))
	assert.Empty(t, held.end("ch"))
}

// A message posted while a new channel's room is still being created reaches
// the room once it exists; one deleted in the meantime does not.
func TestPostsMadeWhileTheRoomIsCreatedAreNotLost(t *testing.T) {
	hs := newRecordingHomeserver(t)
	p, api := newCallsTestPlugin(t, hs, "")
	seedGhost(t, p, api, &model.User{Id: "mm-ada", Username: "ada"})
	p.mattermostToMatrixBridge.fileTracker = NewPendingFileTracker()
	p.mattermostToMatrixBridge.postTracker = NewPostTracker(100)
	api.On("GetProfileImage", "mm-ada").Return(nil, &model.AppError{Message: "none"}).Maybe()
	api.On("UpdatePost", mock.Anything).Return(func(post *model.Post) *model.Post { return post }, nil).Maybe()
	mapping := kvstore.BuildChannelMappingKey(callTestChannel)
	require.NoError(t, p.kvstore.Delete(mapping), "the channel has no room yet")

	first := &model.Post{Id: "first", UserId: "mm-ada", ChannelId: callTestChannel, Message: "hello, new channel"}
	regretted := &model.Post{Id: "regretted", UserId: "mm-ada", ChannelId: callTestChannel, Message: "oops"}
	returnPost(api, first)
	returnPost(api, &model.Post{Id: "regretted", UserId: "mm-ada", ChannelId: callTestChannel, Message: "oops", DeleteAt: 1})

	p.newRoomPosts.begin(callTestChannel)
	p.MessageHasBeenPosted(nil, first)
	p.MessageHasBeenPosted(nil, regretted)
	assert.Empty(t, hs.puts("/send/m.room.message/"))

	require.NoError(t, p.kvstore.Set(mapping, []byte(callTestRoom)))
	p.releaseNewRoomPosts(callTestChannel)
	sent := hs.puts("/send/m.room.message/")
	require.Len(t, sent, 1)
	assert.Equal(t, "hello, new channel", sent[0].Body["body"])
}

// A reaction made before the channel is bridged is history: it must not go out
// as a new one when the channel is mapped a moment later.
func TestReactionsInAnUnbridgedChannelAreNotQueued(t *testing.T) {
	hs := newRecordingHomeserver(t)
	p, _ := newCallsTestPlugin(t, hs, "")
	var queued []string
	p.reactionBatcher = NewBatcher(time.Hour, func(_ string, items []any) {
		for _, item := range items {
			queued = append(queued, item.(reactionBatchItem).reaction.EmojiName)
		}
	})
	mapping := kvstore.BuildChannelMappingKey(callTestChannel)
	require.NoError(t, p.kvstore.Delete(mapping))

	p.queueReaction(&model.Reaction{PostId: "a", EmojiName: "before"}, callTestChannel)
	p.newRoomPosts.begin(callTestChannel)
	p.queueReaction(&model.Reaction{PostId: "b", EmojiName: "while-creating"}, callTestChannel)
	p.newRoomPosts.end(callTestChannel)
	require.NoError(t, p.kvstore.Set(mapping, []byte(callTestRoom)))
	p.queueReaction(&model.Reaction{PostId: "c", EmojiName: "bridged"}, callTestChannel)

	p.reactionBatcher.FlushAll()
	assert.ElementsMatch(t, []string{"while-creating", "bridged"}, queued)
}
