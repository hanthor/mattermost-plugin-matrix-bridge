package e2e

import (
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/tidwall/gjson"
)

const callsPluginID = "com.mattermost.calls"

// TestRealMattermostCall runs the Mattermost Calls plugin that ships with the
// server: a person starts a call the way the web client does, and Matrix hears
// that it began and ended. TestCalls covers the same with hand-made posts; this
// one notices when the plugin changes what it posts.
func TestRealMattermostCall(t *testing.T) {
	h := NewHarness(t)
	alice := h.NewMatrixUser("alice")
	channel := h.CreateChannel("real-call", "Real Call")
	roomID := h.CreateMappedRoom(alice, channel.Id, "Real Call")

	h.Mattermost.InstallPrepackaged(t, h.Admin, callsPluginID, "calls")

	ws := newMMClient(t, h.Mattermost.URL, h.Admin.AuthToken)
	ws.ws.SendMessage("custom_"+callsPluginID+"_join", map[string]any{"channelID": channel.Id})

	post := WaitForPost(t, h.Admin, channel.Id, "the Calls plugin's post", func(p *model.Post) bool { return p.Type == "custom_calls" })
	assert.Equal(t, h.AdminUser.Id, post.UserId)
	notice := WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool {
		return containsFold(ev.Get("content.body").Str, "started a call in Mattermost")
	})
	assert.Equal(t, h.GhostUserID(h.AdminUser.Id), notice.Get("sender").Str)

	ws.ws.SendMessage("custom_"+callsPluginID+"_leave", nil)
	WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool {
		return containsFold(ev.Get("content.m\\.new_content.body").Str, "Call ended")
	})
}
