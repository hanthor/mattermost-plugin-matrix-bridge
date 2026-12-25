package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/matrix-org/complement/client"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

const defaultMailpitImage = "axllent/mailpit:v1.27"

// TestSettings changes, while the bridge runs, the settings no other test
// touches and checks what each does.
func TestSettings(t *testing.T) {
	h := NewHarness(t)
	ctx := context.Background()
	alice := h.NewMatrixUser("alice")
	channel := h.CreateChannel("settings", "Settings")
	roomID := h.CreateMappedRoom(alice, channel.Id, "Settings")

	t.Run("matrix_username_prefix names the accounts of new Matrix people", func(t *testing.T) {
		h.SetBridgeSetting("matrix_username_prefix", "mx")
		newcomer := h.NewMatrixUser("newcomer")
		newcomer.MustJoinRoom(t, roomID, nil)
		SendMatrixText(t, newcomer, roomID, "Who am I here?")
		post := WaitForPostWithMessage(t, h.Admin, channel.Id, "Who am I here?")
		author, _, err := h.Admin.GetUser(ctx, post.UserId, "")
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(author.Username, "mx:"), author.Username)
	})

	t.Run("enable_sync off stops both directions and on resumes them", func(t *testing.T) {
		h.SetBridgeSetting("enable_sync", false)
		_, _, err := h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "While it is off, here"})
		require.NoError(t, err)
		SendMatrixText(t, alice, roomID, "While it is off, there")
		time.Sleep(5 * time.Second)
		assert.Zero(t, CountMatrixMessages(t, alice, roomID, "While it is off, here"))
		assert.Zero(t, CountPostsWithMessage(t, h.Admin, channel.Id, "While it is off, there"))

		h.SetBridgeSetting("enable_sync", true)
		_, _, err = h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "Back on, here"})
		require.NoError(t, err)
		WaitForMatrixMessage(t, alice, roomID, "Back on, here")
		SendMatrixText(t, alice, roomID, "Back on, there")
		WaitForPostWithMessage(t, h.Admin, channel.Id, "Back on, there")
	})

	t.Run("history_include_bots brings what bots posted", func(t *testing.T) {
		past := h.CreateChannel("bot-history", "Bot History")
		h.WaitForChannelRoom(past)
		require.NotContains(t, run(t, h.Admin, past.Id, "/matrix unmap"), "❌")
		bot, _, err := h.Admin.CreateBot(ctx, &model.Bot{Username: "builder", DisplayName: "Builder"})
		require.NoError(t, err)
		_, _, err = h.Admin.AddTeamMember(ctx, h.Team.Id, bot.UserId)
		require.NoError(t, err)
		_, _, err = h.Admin.AddChannelMember(ctx, past.Id, bot.UserId)
		require.NoError(t, err)
		token, _, err := h.Admin.CreateUserAccessToken(ctx, bot.UserId, "e2e", 0)
		require.NoError(t, err)
		botClient := model.NewAPIv4Client(h.Mattermost.URL)
		botClient.SetToken(token.Token)
		_, _, err = botClient.CreatePost(ctx, &model.Post{ChannelId: past.Id, Message: "Build 7 passed"})
		require.NoError(t, err)
		_, _, err = h.Admin.CreatePost(ctx, &model.Post{ChannelId: past.Id, Message: "Thanks, builder"})
		require.NoError(t, err)
		require.NotContains(t, run(t, h.Admin, past.Id, "/me applauds"), "❌")
		room := h.CreateMappedRoom(alice, past.Id, "Bot History")

		assert.Contains(t, run(t, h.Admin, past.Id, "/matrix history"), "2 messages", "bots are left out by default")
		h.SetBridgeSetting("history_include_bots", true)
		assert.Contains(t, run(t, h.Admin, past.Id, "/matrix history"), "3 messages")
		run(t, h.Admin, past.Id, "/matrix history confirm")
		ev := WaitForMatrixMessage(t, alice, room, "Build 7 passed")
		assert.Equal(t, h.GhostUserID(bot.UserId), ev.Get("sender").Str)
		assert.Equal(t, "m.emote", WaitForMatrixMessage(t, alice, room, "applauds").Get("content.msgtype").Str)
	})
}

// TestMirrorSettings covers the settings that only matter in mirror mode.
func TestMirrorSettings(t *testing.T) {
	h := NewHarnessWithOptions(t, HarnessOptions{MirrorMode: true})
	ctx := context.Background()
	mailbox := startMailbox(t, h)

	channel := h.CreateChannel("mirror-settings", "Mirror Settings")
	alice := h.NewMatrixUser("alice")
	roomID := h.CreateMappedRoom(alice, channel.Id, "Mirror Settings")
	join := func(name string) *model.User {
		user, _ := h.CreateMattermostUser(name)
		_, _, err := h.Admin.PatchUser(ctx, user.Id, &model.UserPatch{FirstName: model.NewPointer(strings.ToUpper(name)), LastName: model.NewPointer("Example")})
		require.NoError(t, err)
		_, _, err = h.Admin.AddChannelMember(ctx, channel.Id, user.Id)
		require.NoError(t, err)
		alice.MustSyncUntil(t, client.SyncReq{}, client.SyncJoinedTo("@"+name+":"+h.ServerName, roomID))
		return user
	}
	login := func(name, password string) int {
		res := h.Deployment.UnauthenticatedClient(t, HSName).Do(t, http.MethodPost, []string{"_matrix", "client", "v3", "login"}, withJSON(t, map[string]any{
			"type": "m.login.password", "password": password, "identifier": map[string]any{"type": "m.id.user", "user": name},
		}))
		_ = res.Body.Close()
		return res.StatusCode
	}

	t.Run("mirror_mode_password gives accounts that password", func(t *testing.T) {
		join("carol")
		assert.Equal(t, http.StatusForbidden, login("carol", "Shared-Password-1!"), "without the setting an account has no password")
		h.SetBridgeSetting("mirror_mode_password", "Shared-Password-1!")
		join("dave")
		assert.Equal(t, http.StatusOK, login("dave", "Shared-Password-1!"))
		h.SetBridgeSetting("mirror_mode_password", "")
	})

	t.Run("welcome_email also writes to people by email", func(t *testing.T) {
		h.SetBridgeSetting("welcome_email", true)
		answer := run(t, h.Admin, channel.Id, "/matrix welcome confirm")
		require.NotContains(t, answer, "❌", answer)
		carol, _, err := h.Admin.GetUserByUsername(ctx, "carol", "")
		require.NoError(t, err)
		WaitFor(t, bridgeTimeout, "the email to Carol", func() bool {
			text := mailbox(carol.Email)
			return strings.Contains(text, "@carol:"+h.ServerName)
		})
	})
}

// startMailbox runs a mail server next to Mattermost, points Mattermost at it
// and returns a function that reads all mail sent to an address.
func startMailbox(t *testing.T, h *Harness) func(address string) string {
	t.Helper()
	ctx := context.Background()
	mail, err := testcontainers.Run(ctx, envOr("E2E_MAILPIT_IMAGE", defaultMailpitImage),
		testcontainers.WithExposedPorts("8025/tcp"),
		network.WithNetworkName([]string{"mail"}, h.Deployment.Network()),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/api/v1/messages").WithPort("8025/tcp").WithStartupTimeout(time.Minute)),
	)
	require.NoError(t, err, "start the mail server")
	t.Cleanup(func() { _ = mail.Terminate(context.Background()) })
	base := "http://" + mappedAddr(t, mail, "8025/tcp")

	patch := &model.Config{}
	patch.EmailSettings.SMTPServer = model.NewPointer("mail")
	patch.EmailSettings.SMTPPort = model.NewPointer("1025")
	patch.EmailSettings.SendEmailNotifications = model.NewPointer(true)
	patch.EmailSettings.FeedbackEmail = model.NewPointer("bridge@example.com")
	_, _, err = h.Admin.PatchConfig(ctx, patch)
	require.NoError(t, err)

	get := func(path string, into any) bool {
		res, err := http.Get(base + path)
		if err != nil {
			return false
		}
		defer func() { _ = res.Body.Close() }()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode == http.StatusOK && json.Unmarshal(raw, into) == nil
	}
	return func(address string) string {
		var list struct {
			Messages []struct{ ID string }
		}
		if !get(fmt.Sprintf("/api/v1/search?query=to:%s", address), &list) {
			return ""
		}
		var all strings.Builder
		for _, m := range list.Messages {
			var full struct{ Text, HTML, Subject string }
			if get("/api/v1/message/"+m.ID, &full) {
				all.WriteString(full.Subject + "\n" + full.Text + "\n" + full.HTML + "\n")
			}
		}
		return all.String()
	}
}
