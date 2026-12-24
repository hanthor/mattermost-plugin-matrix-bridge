package main

import (
	"encoding/json"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/store/kvstore"
)

// Deleting anything in Matrix that became a post deletes the post.
func TestARedactionDeletesWhateverBecameAPost(t *testing.T) {
	for _, eventType := range []string{"m.room.message", "m.sticker", pollStartUnstable, pollStartStable, "m.room.encrypted"} {
		for _, topLevel := range []bool{false, true} { // rooms before version 11 name the event outside the content
			hs := newFakeSynapse(t)
			hs.events = map[string]map[string]any{"$gone": {"type": eventType, "event_id": "$gone"}}
			p, api := newMirrorTestBridge(t, hs)
			require.NoError(t, p.kvstore.Set(kvstore.BuildChannelMappingKey("ch"), []byte("!room:example.com")))
			require.NoError(t, p.kvstore.Set(kvstore.BuildMatrixEventPostKey("$gone"), []byte("p1")))
			api.On("DeletePost", "p1").Return(nil).Once()
			ev := MatrixEvent{Type: "m.room.redaction", EventID: "$r", Sender: "@alice:example.com", Content: map[string]any{}}
			if topLevel {
				ev.Redacts = "$gone"
			} else {
				ev.Content["redacts"] = "$gone"
			}
			require.NoError(t, p.matrixToMattermostBridge.syncMatrixRedactionToMattermost(ev, "ch"), eventType)
			api.AssertCalled(t, "DeletePost", "p1")
		}
	}
}

func TestARedactedEncryptedReactionIsRemovedAsAReaction(t *testing.T) {
	hs := newFakeSynapse(t)
	hs.events = map[string]map[string]any{"$gone": {"type": "m.room.encrypted", "event_id": "$gone"}}
	p, api := newMirrorTestBridge(t, hs)
	require.NoError(t, p.kvstore.Set(kvstore.BuildChannelMappingKey("ch"), []byte("!room:example.com")))
	info, _ := json.Marshal(map[string]string{"post_id": "p1", "user_id": "mm-alice", "emoji_name": "tada"})
	require.NoError(t, p.kvstore.Set(kvstore.BuildMatrixReactionKey("$gone"), info))
	api.On("RemoveReaction", mock.MatchedBy(func(r *model.Reaction) bool { return r.PostId == "p1" && r.EmojiName == "tada" })).Return(nil).Once()

	ev := MatrixEvent{Type: "m.room.redaction", EventID: "$r", Sender: "@alice:example.com", Content: map[string]any{"redacts": "$gone"}}
	require.NoError(t, p.matrixToMattermostBridge.syncMatrixRedactionToMattermost(ev, "ch"))
	api.AssertExpectations(t)
}
