package e2e

import (
	"os"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/require"
)

// TestUpgradeKeepsTheBridge uploads the plugin over a running one, the way an
// administrator upgrades it: the settings, the room and the accounts stay, and
// messages flow again in both directions. E2E_UPGRADE_BUNDLE names the bundle to
// upgrade to; by default the same one is installed again.
func TestUpgradeKeepsTheBridge(t *testing.T) {
	h := NewHarness(t)
	ctx := t.Context()
	alice := h.NewMatrixUser("alice")
	channel := h.CreateChannel("upgrade", "Upgrade")
	roomID := h.CreateMappedRoom(alice, channel.Id, "Upgrade")

	_, _, err := h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "before the upgrade"})
	require.NoError(t, err)
	before := WaitForMatrixMessage(t, alice, roomID, "before the upgrade")

	f, err := os.Open(envOr("E2E_UPGRADE_BUNDLE", findPluginBundle(t)))
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	manifest, _, err := h.Admin.UploadPluginForced(ctx, f)
	require.NoError(t, err)
	t.Logf("upgraded to %s", manifest.Version)

	// Matrix messages wait at the homeserver until the plugin is back.
	SendMatrixText(t, alice, roomID, "sent during the upgrade")
	WaitForPostWithMessage(t, h.Admin, channel.Id, "sent during the upgrade")

	_, _, err = h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "after the upgrade"})
	require.NoError(t, err)
	after := WaitForMatrixMessage(t, alice, roomID, "after the upgrade")
	require.Equal(t, before.Get("sender").Str, after.Get("sender").Str, "the same Matrix account")
}
