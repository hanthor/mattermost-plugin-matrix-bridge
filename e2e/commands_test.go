package e2e

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/matrix-org/complement/client"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// run executes a slash command as cl and returns the answer.
func run(t *testing.T, cl *model.Client4, channelID, command string) string {
	t.Helper()
	resp, _, err := cl.ExecuteCommand(context.Background(), channelID, command)
	require.NoError(t, err, command)
	require.NotNil(t, resp, command)
	return resp.Text
}

// TestCommands runs the slash commands that no other test covers, as each kind
// of person who can type them.
func TestCommands(t *testing.T) {
	h := NewHarness(t)
	ctx := context.Background()

	alice := h.NewMatrixUser("alice")
	channel := h.CreateChannel("commands", "Commands")
	roomID := h.CreateMappedRoom(alice, channel.Id, "Commands")
	carol, carolClient := h.CreateMattermostUser("carol")
	_, _, err := h.Admin.AddChannelMember(ctx, channel.Id, carol.Id)
	require.NoError(t, err)

	t.Run("help shows people what they can use", func(t *testing.T) {
		for _, command := range []string{"/matrix", "/matrix help"} {
			everyone := run(t, carolClient, channel.Id, command)
			assert.Contains(t, everyone, "/matrix link")
			assert.NotContains(t, everyone, "/matrix doctor", "%s must not offer what is refused", command)
			assert.Contains(t, run(t, h.Admin, channel.Id, command), "/matrix doctor")
		}
	})

	t.Run("a mistyped command gets a suggestion", func(t *testing.T) {
		assert.Contains(t, run(t, carolClient, channel.Id, "/matrix staus"), "Did you mean `/matrix status`?")
	})

	t.Run("ordinary people cannot run administrative commands", func(t *testing.T) {
		before := run(t, h.Admin, channel.Id, "/matrix list")
		for _, command := range []string{
			"doctor", "retry", "metrics", "history", "history confirm", "history from-matrix confirm", "backfill all",
			"map_user @carol " + alice.UserID, "welcome confirm", "erase carol confirm", "migrate", "migrate ghosts-to-mirror confirm",
			"migrate-team report", "migrate-team readonly confirm", "encryption-verify confirm", "encryption-backup-key",
		} {
			answer := run(t, carolClient, channel.Id, "/matrix "+command)
			assert.Regexp(t, `(?i)only |administrator|permission|must be`, answer, "/matrix %s must be refused", command)
			assert.NotContains(t, answer, "✅", "/matrix %s must be refused", command)
		}
		assert.Equal(t, before, run(t, h.Admin, channel.Id, "/matrix list"), "nothing changed")
	})

	t.Run("metrics counts what crossed", func(t *testing.T) {
		SendMatrixText(t, alice, roomID, "Count this")
		WaitForPostWithMessage(t, h.Admin, channel.Id, "Count this")
		WaitFor(t, bridgeTimeout, "the counter", func() bool {
			return regexp.MustCompile(`From Matrix: [1-9]`).MatchString(run(t, h.Admin, channel.Id, "/matrix metrics"))
		})
	})

	t.Run("join visits a room without connecting it", func(t *testing.T) {
		visited := alice.MustCreateRoom(t, map[string]interface{}{"preset": "public_chat", "name": "Visited"})
		answer := run(t, h.Admin, channel.Id, "/matrix join "+visited)
		require.Contains(t, answer, "Successfully joined", answer)
		alice.MustSyncUntil(t, client.SyncReq{}, client.SyncJoinedTo(h.BridgeBotUserID(), visited))
		assert.NotContains(t, run(t, h.Admin, channel.Id, "/matrix list"), visited)
	})

	for _, tc := range []struct{ name, alias, byAlias string }{
		{"an alias", "imported-room", "alias"}, {"a room ID", "", "id"},
	} {
		t.Run("join with create_channel brings a room here by "+tc.name, func(t *testing.T) {
			options := map[string]interface{}{"preset": "public_chat", "name": "Imported"}
			if tc.alias != "" {
				options["room_alias_name"] = tc.alias
			}
			imported := alice.MustCreateRoom(t, options)
			identifier := imported
			if tc.alias != "" {
				identifier = "#" + tc.alias + ":" + h.ServerName
			}
			answer := run(t, h.Admin, channel.Id, "/matrix join "+identifier+" create_channel=true")
			require.Contains(t, answer, "Created Mattermost channel", answer)
			name := regexp.MustCompile(`channel\*\* ~(\S+)`).FindStringSubmatch(answer)
			require.Len(t, name, 2, answer)
			created, _, err := h.Admin.GetChannelByName(ctx, name[1], h.Team.Id, "")
			require.NoError(t, err)

			// Creating a channel normally makes a room for it; this one has a room.
			time.Sleep(3 * time.Second)
			SendMatrixText(t, alice, imported, "Hello, new channel")
			WaitForPostWithMessage(t, h.Admin, created.Id, "Hello, new channel")
			_, _, err = h.Admin.CreatePost(ctx, &model.Post{ChannelId: created.Id, Message: "Hello, old room"})
			require.NoError(t, err)
			WaitForMatrixMessage(t, alice, imported, "Hello, old room")
			assert.Equal(t, 1, CountPostsWithMessage(t, h.Admin, created.Id, "Hello, new channel"))
		})
	}

	t.Run("a room that is already bridged cannot be taken by another channel", func(t *testing.T) {
		// Mattermost lets every member manage a public channel by default, so
		// Carol may run these commands, but not on someone else's room.
		mine := h.CreateChannel("mine", "Mine")
		h.WaitForChannelRoom(mine)
		_, _, err := h.Admin.AddChannelMember(ctx, mine.Id, carol.Id)
		require.NoError(t, err)
		for _, command := range []string{"/matrix map " + roomID, "/matrix join " + roomID + " create_channel=true"} {
			assert.Contains(t, run(t, carolClient, mine.Id, command), "already bridged to **Commands**", command)
		}
		SendMatrixText(t, alice, roomID, "Still where it belongs")
		WaitForPostWithMessage(t, h.Admin, channel.Id, "Still where it belongs")
	})

	t.Run("create uses the given name", func(t *testing.T) {
		fresh := h.CreateChannel("named", "Named")
		first := h.WaitForChannelRoom(fresh)
		require.NotContains(t, run(t, h.Admin, fresh.Id, "/matrix unmap"), "❌")
		answer := run(t, h.Admin, fresh.Id, `/matrix create "A Better Name"`)
		require.NotContains(t, answer, "❌", answer)
		var room string
		WaitFor(t, bridgeTimeout, "the new room", func() bool {
			m := regexp.MustCompile(`![A-Za-z0-9_\-=/+]+(:[a-z0-9.]+)?`).FindString(roomOf(t, h, fresh.Id))
			room = m
			return m != "" && m != first
		})
		state, ok := roomState(t, h.BotClient(), room, "m.room.name", "")
		require.True(t, ok)
		assert.Contains(t, state.Get("name").Str, "A Better Name")
	})

	t.Run("map_user sends someone's messages from the account an administrator names", func(t *testing.T) {
		dora, doraClient := h.CreateMattermostUser("dora")
		doraMatrix := h.NewMatrixUser("dora-matrix")
		doraMatrix.MustJoinRoom(t, roomID, nil)
		assert.Contains(t, run(t, h.Admin, channel.Id, "/matrix map_user @dora not-an-id"), "❌")
		assert.Contains(t, run(t, h.Admin, channel.Id, "/matrix map_user @nobody-here "+doraMatrix.UserID), "❌")
		answer := run(t, h.Admin, channel.Id, "/matrix map_user @dora "+doraMatrix.UserID)
		require.NotContains(t, answer, "❌", answer)
		_, _, err := h.Admin.AddChannelMember(ctx, channel.Id, dora.Id)
		require.NoError(t, err)
		_, _, err = doraClient.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "Dora, mapped by hand"})
		require.NoError(t, err)
		ev := WaitForMatrixMessage(t, alice, roomID, "Dora, mapped by hand")
		// Complement's registration covers every account, so the bridge may.
		assert.Equal(t, doraMatrix.UserID, ev.Get("sender").Str)

		SendMatrixText(t, doraMatrix, roomID, "Dora, from Matrix")
		post := WaitForPostWithMessage(t, h.Admin, channel.Id, "Dora, from Matrix")
		assert.Equal(t, dora.Id, post.UserId)
		assert.Equal(t, 1, CountPostsWithMessage(t, h.Admin, channel.Id, "Dora, mapped by hand"), "no echo")
	})

	t.Run("retry replays what was set aside", func(t *testing.T) {
		assert.Contains(t, run(t, h.Admin, channel.Id, "/matrix retry"), "Nothing is waiting")

		// Set an event aside the way the bridge does when every attempt failed.
		event := fmt.Sprintf(`{"event":{"type":"m.room.message","event_id":"$set-aside","sender":"%s","room_id":"%s","origin_server_ts":%d,"content":{"msgtype":"m.text","body":"Delivered at last"}},"received":1,"error":"test","failed_at":1}`,
			alice.UserID, roomID, time.Now().UnixMilli())
		h.Mattermost.ExecSQL(t, fmt.Sprintf("INSERT INTO pluginkeyvaluestore (pluginid, pkey, pvalue, expireat) VALUES ('%s', '%s', convert_to('%s', 'UTF8'), 0)",
			PluginID, "deadletter_$set-aside", event))
		assert.Contains(t, run(t, h.Admin, channel.Id, "/matrix retry"), "queued again")
		WaitForPostWithMessage(t, h.Admin, channel.Id, "Delivered at last")
		assert.Contains(t, run(t, h.Admin, channel.Id, "/matrix retry"), "Nothing is waiting")
	})

	t.Run("unmap stops both directions", func(t *testing.T) {
		require.NotContains(t, run(t, h.Admin, channel.Id, "/matrix unmap"), "❌")
		_, _, err := h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "Only here now"})
		require.NoError(t, err)
		SendMatrixText(t, alice, roomID, "Only there now")
		time.Sleep(5 * time.Second)
		assert.Zero(t, CountMatrixMessages(t, alice, roomID, "Only here now"))
		assert.Zero(t, CountPostsWithMessage(t, h.Admin, channel.Id, "Only there now"))
	})
}

// TestBotCommands talks to the bridge bot from Matrix through a whole life of a
// linked account.
func TestBotCommands(t *testing.T) {
	h := NewHarness(t)
	ctx := context.Background()
	alice := h.NewMatrixUser("alice")
	channel := h.CreateChannel("bot", "Bot")
	roomID := h.CreateMappedRoom(alice, channel.Id, "Bot")
	carol, carolClient := h.CreateMattermostUser("carol")
	_, _, err := h.Admin.AddChannelMember(ctx, channel.Id, carol.Id)
	require.NoError(t, err)

	dm := alice.MustCreateRoom(t, map[string]interface{}{"preset": "private_chat", "is_direct": true, "invite": []string{h.BridgeBotUserID()}})
	ask := func(text, answer string) {
		t.Helper()
		sent := SendMatrixText(t, alice, dm, text)
		after := false
		WaitFor(t, bridgeTimeout, fmt.Sprintf("the bot to answer %q with %q", text, answer), func() bool {
			after = false
			return timelineHas(t, alice, dm, func(ev gjson.Result) bool {
				after = after || ev.Get("event_id").Str == sent
				return after && ev.Get("sender").Str == h.BridgeBotUserID() && strings.Contains(ev.Get("content.body").Str, answer)
			})
		})
	}
	sender := func(message string) string {
		t.Helper()
		_, _, err := carolClient.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: message})
		require.NoError(t, err)
		return WaitForMatrixMessage(t, alice, roomID, message).Get("sender").Str
	}

	ask("!mattermost help", "!mattermost link")
	ask("!mattermost help rooms", "link-room")
	ask("!mattermost nonsense", "Unknown command")
	ask("!mattermost whoami", "not linked")
	ask("!mattermost logout", "not linked")
	ask("!mattermost unlink", "not linked")
	ask("!mattermost link WRONGCODE", "unknown or expired code")

	code := linkCodePattern.FindStringSubmatch(run(t, carolClient, channel.Id, "/matrix link"))
	require.Len(t, code, 2)
	ask("!mattermost link "+code[1], "Linked to Mattermost user @carol")
	ask("!mattermost whoami", "carol")
	assert.Equal(t, h.GhostUserID(carol.Id), sender("before login"))

	ask("!mattermost login not-a-token", "rejected")
	ask("!mattermost login "+alice.AccessToken, "Double puppeting enabled")
	assert.Equal(t, alice.UserID, sender("after login"))
	ask("!mattermost logout", "Token removed")
	assert.Equal(t, h.GhostUserID(carol.Id), sender("after logout"))
	ask("!mattermost unlink", "Unlinked")
	ask("!mattermost whoami", "not linked")

	require.Contains(t, run(t, carolClient, channel.Id, "/matrix unlink"), "not linked")
}

// roomOf is what the bridge's panel API says the channel's room is.
func roomOf(t *testing.T, h *Harness, channelID string) string {
	t.Helper()
	status, body := pluginAPI(t, h, h.Admin, http.MethodGet, "/channels/"+channelID)
	if status != http.StatusOK {
		return ""
	}
	id, _ := body["room_id"].(string)
	return id
}
