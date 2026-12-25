package e2e

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMapRightAfterCreatingAChannel maps channels while the bridge is still
// making a room for each of them: the room somebody chose must win.
func TestMapRightAfterCreatingAChannel(t *testing.T) {
	h := NewHarness(t)
	alice := h.NewMatrixUser("alice")
	chosen := map[string]string{}
	for i := range 20 {
		roomID := alice.MustCreateRoom(t, map[string]any{"preset": "public_chat"})
		channel := h.CreateChannel(fmt.Sprintf("at-once-%d", i), fmt.Sprintf("At once %d", i))
		h.MapChannelToRoom(channel.Id, roomID)
		chosen[channel.Id] = roomID
	}
	// A message goes through once the room the bridge made is dealt with.
	for channelID, roomID := range chosen {
		h.WaitForBridgeBot(alice, roomID)
		_, _, err := h.Admin.CreatePost(context.Background(), &model.Post{ChannelId: channelID, Message: "for the chosen room"})
		require.NoError(t, err)
	}
	for _, roomID := range chosen {
		assert.True(t, TryFor(bridgeTimeout, func() bool {
			for _, text := range roomTexts(t, alice, roomID) {
				if text == "for the chosen room" {
					return true
				}
			}
			return false
		}), "the message is in the chosen room")
	}
	status, body := pluginAPI(t, h, h.Admin, http.MethodGet, "/admin/status")
	require.Equal(t, http.StatusOK, status)
	mapped := map[string]string{}
	for _, m := range body["mappings"].([]any) {
		mapped[m.(map[string]any)["channel_id"].(string)] = m.(map[string]any)["room"].(string)
	}
	for channelID, roomID := range chosen {
		assert.Equal(t, roomID, mapped[channelID])
	}
}
