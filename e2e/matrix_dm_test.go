package e2e

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/matrix-org/complement/client"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/e2e/capabilities"
)

// TestMatrixDirectMessages: a person on Matrix and one in Mattermost can hold a
// private conversation, started from either side, once the Mattermost person
// agreed to it.
func TestMatrixDirectMessages(t *testing.T) {
	h := NewHarnessWithOptions(t, HarnessOptions{DirectMessages: true})
	ctx := context.Background()
	alice := h.NewMatrixUser("alice")
	carol, carolClient := h.CreateMattermostUser("carol")
	carolGhost := h.GhostUserID(carol.Id)
	lobby := h.CreateChannel("lobby", "Lobby")
	_, _, err := h.Admin.AddChannelMember(ctx, lobby.Id, carol.Id)
	require.NoError(t, err)

	run := func(cmd string) string {
		resp, _, err := carolClient.ExecuteCommand(ctx, lobby.Id, cmd)
		require.NoError(t, err)
		return resp.Text
	}
	conversations := func() []*model.Channel {
		channels, _, err := carolClient.GetChannelsForTeamForUser(ctx, h.Team.Id, carol.Id, false, "")
		require.NoError(t, err)
		var out []*model.Channel
		for _, ch := range channels {
			if strings.HasSuffix(ch.DisplayName, "(Matrix)") {
				out = append(out, ch)
			}
		}
		return out
	}

	var room string
	t.Run("an invitation waits for consent and is announced", func(t *testing.T) {
		room = alice.MustCreateRoom(t, map[string]any{"preset": "trusted_private_chat", "is_direct": true, "invite": []string{carolGhost}})
		SendMatrixText(t, alice, room, "Hello Carol, from Matrix")
		WaitFor(t, bridgeTimeout, "the notice about the invitation", func() bool {
			channels, _, err := carolClient.GetChannelsForUserWithLastDeleteAt(ctx, carol.Id, 0)
			require.NoError(t, err)
			for _, ch := range channels {
				if ch.Type != model.ChannelTypeDirect {
					continue
				}
				posts, _, err := carolClient.GetPostsForChannel(ctx, ch.Id, 0, 10, "", false, false)
				require.NoError(t, err)
				for _, p := range posts.Posts {
					if strings.Contains(p.Message, alice.UserID) && strings.Contains(p.Message, "/matrix dm on") {
						return true
					}
				}
			}
			return false
		})
		assert.Empty(t, conversations(), "nothing opens before Carol agrees")
	})

	var channel *model.Channel
	t.Run("accepting opens the conversation with what was already written", func(t *testing.T) {
		assert.Contains(t, run("/matrix dm on"), "waiting for you from Matrix")
		found := conversations()
		require.Len(t, found, 1)
		channel = found[0]
		assert.Equal(t, model.ChannelTypePrivate, channel.Type)
		post := WaitForPostWithMessage(t, carolClient, channel.Id, "Hello Carol, from Matrix")
		author, _, err := h.Admin.GetUser(ctx, post.UserId, "")
		require.NoError(t, err)
		assert.True(t, author.IsRemote())
		members, _, err := h.Admin.GetChannelMembers(ctx, channel.Id, 0, 10, "")
		require.NoError(t, err)
		assert.Len(t, members, 2, "only the two people")
	})

	t.Run("messages, edits and reactions go both ways", func(t *testing.T) {
		post, _, err := carolClient.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "Hello Alice, from Mattermost"})
		require.NoError(t, err)
		ev := WaitForMatrixMessage(t, alice, room, "Hello Alice, from Mattermost")
		assert.Equal(t, carolGhost, ev.Get("sender").Str)
		_, _, err = carolClient.SaveReaction(ctx, &model.Reaction{UserId: carol.Id, PostId: post.Id, EmojiName: "wave"})
		require.NoError(t, err)
		WaitForMatrixEvent(t, alice, room, func(ev gjson.Result) bool {
			return ev.Get("type").Str == "m.reaction" && ev.Get("sender").Str == carolGhost
		})
		SendMatrixText(t, alice, room, "Lunch?")
		WaitForPostWithMessage(t, carolClient, channel.Id, "Lunch?")
		assert.Equal(t, 1, CountPostsWithMessage(t, carolClient, channel.Id, "Hello Carol, from Matrix"), "nothing arrives twice")
		assert.Equal(t, 1, CountMatrixMessages(t, alice, room, "Hello Alice, from Mattermost"))
		capabilities.Verify(t, "rooms.dm.in", true)
	})

	t.Run("the room is left as the two people set it up", func(t *testing.T) {
		time.Sleep(3 * time.Second)
		_, named := roomState(t, alice, room, "m.room.name", "")
		assert.False(t, named)
		assert.Equal(t, 0, CountMatrixMessages(t, alice, room, "bridged"))
	})

	t.Run("a Mattermost person can start one", func(t *testing.T) {
		bob := h.NewMatrixUser("bob")
		assert.Contains(t, run("/matrix dm "+bob.UserID), "Invited")
		var invited string
		WaitFor(t, bridgeTimeout, "Bob's invitation", func() bool {
			res, _ := bob.MustSync(t, client.SyncReq{})
			res.Get("rooms.invite").ForEach(func(k, _ gjson.Result) bool { invited = k.Str; return false })
			return invited != ""
		})
		bob.MustJoinRoom(t, invited, nil)
		found := conversations()
		require.Len(t, found, 2)
		for _, ch := range found {
			if ch.Id == channel.Id {
				continue
			}
			_, _, err := carolClient.CreatePost(ctx, &model.Post{ChannelId: ch.Id, Message: "Hi Bob"})
			require.NoError(t, err)
			ev := WaitForMatrixMessage(t, bob, invited, "Hi Bob")
			assert.Equal(t, carolGhost, ev.Get("sender").Str)
			SendMatrixText(t, bob, invited, "Hi Carol")
			WaitForPostWithMessage(t, carolClient, ch.Id, "Hi Carol")
		}
		capabilities.Verify(t, "rooms.dm.start", true)
	})

	t.Run("turning direct messages off ends it for both sides", func(t *testing.T) {
		run("/matrix dm off")
		WaitForMatrixEvent(t, alice, room, func(ev gjson.Result) bool {
			return ev.Get("type").Str == "m.room.member" && ev.Get("state_key").Str == carolGhost && ev.Get("content.membership").Str == "leave"
		})
	})
}

// TestGroupConversationFromMatrix: with a third person the conversation is a
// channel of its own, and everyone in Mattermost joins only by agreeing.
func TestGroupConversationFromMatrix(t *testing.T) {
	h := NewHarnessWithOptions(t, HarnessOptions{DirectMessages: true})
	ctx := context.Background()
	alice := h.NewMatrixUser("alice")
	carol, carolClient := h.CreateMattermostUser("carol")
	dave, daveClient := h.CreateMattermostUser("dave")
	lobby := h.CreateChannel("lobby", "Lobby")
	agree := func(user *model.User, cl *model.Client4) {
		_, _, err := h.Admin.AddChannelMember(ctx, lobby.Id, user.Id)
		require.NoError(t, err)
		_, _, err = cl.ExecuteCommand(ctx, lobby.Id, "/matrix dm on")
		require.NoError(t, err)
	}
	agree(carol, carolClient)

	room := alice.MustCreateRoom(t, map[string]any{"preset": "trusted_private_chat", "is_direct": true,
		"invite": []string{h.GhostUserID(carol.Id), h.GhostUserID(dave.Id)}})
	SendMatrixText(t, alice, room, "Hello both")
	group := func(cl *model.Client4, userID string) *model.Channel {
		channels, _, err := cl.GetChannelsForTeamForUser(ctx, h.Team.Id, userID, false, "")
		require.NoError(t, err)
		for _, ch := range channels {
			if strings.HasPrefix(ch.DisplayName, "Group with") {
				return ch
			}
		}
		return nil
	}
	var channel *model.Channel
	WaitFor(t, bridgeTimeout, "the group's channel", func() bool { channel = group(carolClient, carol.Id); return channel != nil })
	WaitForPostWithMessage(t, carolClient, channel.Id, "Hello both")
	assert.Nil(t, group(daveClient, dave.Id), "Dave has not agreed")

	agree(dave, daveClient)
	WaitFor(t, bridgeTimeout, "Dave in the group", func() bool { return group(daveClient, dave.Id) != nil })
	_, _, err := daveClient.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "Dave is here"})
	require.NoError(t, err)
	ev := WaitForMatrixMessage(t, alice, room, "Dave is here")
	assert.Equal(t, h.GhostUserID(dave.Id), ev.Get("sender").Str)
}
