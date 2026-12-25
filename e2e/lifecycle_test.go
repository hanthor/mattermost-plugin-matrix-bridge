package e2e

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/matrix-org/complement/b"
	"github.com/matrix-org/complement/client"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/e2e/capabilities"
)

// TestChannelLifecycle follows channels through what happens to them in
// Mattermost: private from the start, bots and guests in them, archived and
// restored, and edits deep in a conversation.
func TestChannelLifecycle(t *testing.T) {
	h := NewHarness(t)
	ctx := context.Background()
	alice := h.NewMatrixUser("alice")
	channel := h.CreateChannel("lifecycle", "Lifecycle")
	roomID := h.CreateMappedRoom(alice, channel.Id, "Lifecycle")

	t.Run("a private channel gets a room strangers cannot enter", func(t *testing.T) {
		private, _, err := h.Admin.CreateChannel(ctx, &model.Channel{TeamId: h.Team.Id, Name: "secret", DisplayName: "Secret", Type: model.ChannelTypePrivate})
		require.NoError(t, err)
		room := h.WaitForChannelRoom(private)
		res := alice.JoinRoom(t, room, nil)
		_ = res.Body.Close()
		assert.Equal(t, 403, res.StatusCode, "a stranger cannot join")

		answer := run(t, h.Admin, private.Id, "/matrix invite "+alice.UserID)
		require.NotContains(t, answer, "❌", answer)
		alice.MustSyncUntil(t, client.SyncReq{}, client.SyncInvitedTo(alice.UserID, room))
		alice.MustJoinRoom(t, room, nil)
		SendMatrixText(t, alice, room, "I was invited")
		WaitForPostWithMessage(t, h.Admin, private.Id, "I was invited")
		_, _, err = h.Admin.CreatePost(ctx, &model.Post{ChannelId: private.Id, Message: "Welcome to the secret"})
		require.NoError(t, err)
		WaitForMatrixMessage(t, alice, room, "Welcome to the secret")
	})

	t.Run("edits and deletions inside a thread, both ways", func(t *testing.T) {
		root, _, err := h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "A long conversation"})
		require.NoError(t, err)
		rootEvent := WaitForMatrixMessage(t, alice, roomID, "A long conversation").Get("event_id").Str

		reply, _, err := h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, RootId: root.Id, Message: "a repyl"})
		require.NoError(t, err)
		replyEvent := WaitForMatrixMessage(t, alice, roomID, "a repyl").Get("event_id").Str
		_, _, err = h.Admin.PatchPost(ctx, reply.Id, &model.PostPatch{Message: model.NewPointer("a reply")})
		require.NoError(t, err)
		WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool {
			return ev.Get("content.m\\.relates_to.event_id").Str == replyEvent && ev.Get("content.m\\.new_content.body").Str == "a reply"
		})

		relates := map[string]interface{}{"rel_type": "m.thread", "event_id": rootEvent}
		fromAlice := alice.SendEventSynced(t, roomID, b.Event{Type: "m.room.message", Content: map[string]interface{}{"msgtype": "m.text", "body": "mine too", "m.relates_to": relates}})
		post := WaitForPostWithMessage(t, h.Admin, channel.Id, "mine too")
		assert.Equal(t, root.Id, post.RootId)
		alice.SendEventSynced(t, roomID, b.Event{Type: "m.room.message", Content: map[string]interface{}{
			"msgtype": "m.text", "body": "* mine as well", "m.new_content": map[string]interface{}{"msgtype": "m.text", "body": "mine as well"},
			"m.relates_to": map[string]interface{}{"rel_type": "m.replace", "event_id": fromAlice},
		}})
		WaitFor(t, bridgeTimeout, "the edited reply", func() bool {
			p, _, err := h.Admin.GetPost(ctx, post.Id, "")
			return err == nil && p.Message == "mine as well" && p.RootId == root.Id
		})

		_, err = h.Admin.DeletePost(ctx, reply.Id)
		require.NoError(t, err)
		WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool {
			return ev.Get("type").Str == "m.room.redaction" && ev.Get("redacts").Str == replyEvent
		})
	})

	t.Run("an edit or deletion right after posting is kept", func(t *testing.T) {
		for i := 0; i < 10; i++ {
			first, final := fmt.Sprintf("quick %d frist", i), fmt.Sprintf("quick %d first", i)
			post, _, err := h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: first})
			require.NoError(t, err)
			time.Sleep(time.Duration(i) * 30 * time.Millisecond) // before, during and after the send
			_, _, err = h.Admin.PatchPost(ctx, post.Id, &model.PostPatch{Message: &final})
			require.NoError(t, err)
			event := WaitForMatrixMessage(t, alice, roomID, first).Get("event_id").Str
			WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool {
				return ev.Get("content.m\\.relates_to.event_id").Str == event && ev.Get("content.m\\.new_content.body").Str == final
			})
			WaitFor(t, bridgeTimeout, "the edit to stand, with the Matrix event ID on the post", func() bool {
				now, _, err := h.Admin.GetPost(ctx, post.Id, "")
				return err == nil && now.Message == final && now.GetProp("matrix_event_id_hs1") == event
			})
			if i%3 == 0 {
				_, err = h.Admin.DeletePost(ctx, post.Id)
				require.NoError(t, err)
				WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool {
					return ev.Get("type").Str == "m.room.redaction" && ev.Get("redacts").Str == event
				})
			}
		}
	})

	t.Run("a bot account posts as itself", func(t *testing.T) {
		bot, _, err := h.Admin.CreateBot(ctx, &model.Bot{Username: "weather", DisplayName: "Weather"})
		require.NoError(t, err)
		_, _, err = h.Admin.AddTeamMember(ctx, h.Team.Id, bot.UserId)
		require.NoError(t, err)
		_, _, err = h.Admin.AddChannelMember(ctx, channel.Id, bot.UserId)
		require.NoError(t, err)
		token, _, err := h.Admin.CreateUserAccessToken(ctx, bot.UserId, "e2e", 0)
		require.NoError(t, err)
		cl := model.NewAPIv4Client(h.Mattermost.URL)
		cl.SetToken(token.Token)
		_, _, err = cl.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "Rain expected"})
		require.NoError(t, err)
		ev := WaitForMatrixMessage(t, alice, roomID, "Rain expected")
		assert.Equal(t, h.GhostUserID(bot.UserId), ev.Get("sender").Str)
	})

	t.Run("someone who leaves the team leaves the room", func(t *testing.T) {
		erin, _ := h.CreateMattermostUser("erin")
		_, _, err := h.Admin.AddChannelMember(ctx, channel.Id, erin.Id)
		require.NoError(t, err)
		alice.MustSyncUntil(t, client.SyncReq{}, client.SyncJoinedTo(h.GhostUserID(erin.Id), roomID))
		_, err = h.Admin.RemoveTeamMember(ctx, h.Team.Id, erin.Id)
		require.NoError(t, err)
		alice.MustSyncUntil(t, client.SyncReq{}, client.SyncLeftFrom(h.GhostUserID(erin.Id), roomID))
	})

	t.Run("/me crosses as an emote, both ways", func(t *testing.T) {
		_, _, err := h.Admin.ExecuteCommand(ctx, channel.Id, "/me opens the window")
		require.NoError(t, err)
		ev := WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool { return strings.Contains(ev.Get("content.body").Str, "opens the window") })
		assert.Equal(t, "m.emote", ev.Get("content.msgtype").Str)
		assert.Equal(t, "opens the window", ev.Get("content.body").Str)
		capabilities.Verify(t, "messages.emotes", ev.Get("content.msgtype").Str == "m.emote")
		alice.SendEventSynced(t, roomID, b.Event{Type: "m.room.message", Content: map[string]interface{}{"msgtype": "m.emote", "body": "closes it again"}})
		post := WaitForPost(t, h.Admin, channel.Id, "the emote", func(p *model.Post) bool { return strings.Contains(p.Message, "closes it again") })
		assert.Equal(t, model.PostTypeMe, post.Type)
		assert.Equal(t, "*closes it again*", post.Message)
		capabilities.Verify(t, "messages.emotes.in", post.Type == model.PostTypeMe)
	})

	t.Run("a channel that is archived and restored can be bridged again", func(t *testing.T) {
		shelf := h.CreateChannel("shelf", "Shelf")
		h.WaitForChannelRoom(shelf)
		_, err := h.Admin.DeleteChannel(ctx, shelf.Id)
		require.NoError(t, err)
		time.Sleep(3 * time.Second)
		_, _, err = h.Admin.RestoreChannel(ctx, shelf.Id)
		require.NoError(t, err)
		_, _, err = h.Admin.AddChannelMember(ctx, shelf.Id, h.AdminUser.Id)
		require.NoError(t, err)
		room := h.CreateMappedRoom(alice, shelf.Id, "Shelf again")
		_, _, err = h.Admin.CreatePost(ctx, &model.Post{ChannelId: shelf.Id, Message: "Off the shelf"})
		require.NoError(t, err)
		WaitForMatrixMessage(t, alice, room, "Off the shelf")
		SendMatrixText(t, alice, room, "Good to be back")
		WaitForPostWithMessage(t, h.Admin, shelf.Id, "Good to be back")
	})
}
