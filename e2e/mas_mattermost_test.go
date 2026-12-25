package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/e2e/capabilities"
	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/mas"
)

// TestMASWithMattermostAsProvider runs the recipe in docs/MAS_SETUP.md for
// organisations whose people sign in to Mattermost: a real Mattermost is the
// identity provider (as an OAuth 2.0 provider, which MAS reads through the
// userinfo endpoint), and a person signs in to Matrix with their Mattermost
// account and lands on the mirror account the bridge made for them.
func TestMASWithMattermostAsProvider(t *testing.T) {
	stack := startMASStackWith(t, masStackOptions{Mattermost: true})
	client := stack.Client()
	ctx := context.Background()
	masAdmin := mas.New("http://"+stack.hosts["mas:8080"], masAdminID, masAdminPass)

	// The bridge makes an account for each new person. It is off while the test
	// does the same by hand for Ada, or the two would compete for the name.
	_, err := stack.MMAdmin.DisablePlugin(ctx, PluginID)
	require.NoError(t, err)
	ada, _, err := stack.MMAdmin.CreateUser(ctx, &model.User{Username: "ada", Email: "ada@example.com", Password: dexUserPass})
	require.NoError(t, err)

	t.Run("the bridge makes the account and tells MAS who owns it", func(t *testing.T) {
		status, body := registerAsAppservice(t, client, stack.SynapseBase, "ada")
		require.Equal(t, http.StatusOK, status, body)

		masID, created, err := masAdmin.EnsureUser(ctx, "ada", "Ada")
		require.NoError(t, err)
		assert.True(t, created)
		// The subject is the person's Mattermost user ID: the id the userinfo endpoint returns.
		require.NoError(t, masAdmin.LinkUpstream(ctx, masID, masProviderID, ada.Id, "ada@example.com"))
	})
	_, err = stack.MMAdmin.EnablePlugin(ctx, PluginID)
	require.NoError(t, err)

	t.Run("signing in with a Mattermost account lands on the mirror account", func(t *testing.T) {
		loginToken := walkMatrixSSO(t, stack, "ada@example.com")

		body, _ := json.Marshal(map[string]any{"type": "m.login.token", "token": loginToken})
		res, err := client.Post(stack.MASBase+"/_matrix/client/v3/login", "application/json", bytes.NewReader(body))
		require.NoError(t, err)
		login := readBody(t, res)
		require.Equal(t, http.StatusOK, res.StatusCode, login)
		assert.Equal(t, "@ada:"+masServerName, gjson.Get(login, "user_id").Str)
		capabilities.Verify(t, "mirror.sso_mattermost", gjson.Get(login, "user_id").Str == "@ada:"+masServerName)
	})

	t.Run("nobody has to do any of that by hand", func(t *testing.T) {
		// Grace only ever joins a bridged channel. The bridge, set up with MAS
		// admin access, makes the account and links it.
		grace, _, err := stack.MMAdmin.CreateUser(ctx, &model.User{Username: "grace", Email: "grace@example.com", Password: dexUserPass})
		require.NoError(t, err)
		team := stack.mm.CreateTeam(t, ctx, stack.MMAdmin, "mas")
		_, _, err = stack.MMAdmin.AddTeamMember(ctx, team.Id, grace.Id)
		require.NoError(t, err)
		channel, _, err := stack.MMAdmin.CreateChannel(ctx, &model.Channel{TeamId: team.Id, Name: "sso", DisplayName: "SSO", Type: model.ChannelTypeOpen})
		require.NoError(t, err)
		_, _, err = stack.MMAdmin.AddChannelMember(ctx, channel.Id, grace.Id)
		require.NoError(t, err)
		graceClient := model.NewAPIv4Client(stack.mm.URL)
		_, _, err = graceClient.Login(ctx, "grace", dexUserPass)
		require.NoError(t, err)
		_, _, err = graceClient.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "Hello from Grace"})
		require.NoError(t, err)

		WaitFor(t, bridgeTimeout, "the bridge to make and link @grace", func() bool {
			return stack.mm.QuerySQL(t, "SELECT count(*) FROM pluginkeyvaluestore WHERE pkey = 'mirror_account_"+grace.Id+"' AND convert_from(pvalue, 'UTF8') LIKE '%mas_mattermost_linked%'") == "1"
		})
		loginToken := walkMatrixSSO(t, stack, "grace@example.com")
		body, _ := json.Marshal(map[string]any{"type": "m.login.token", "token": loginToken})
		res, err := client.Post(stack.MASBase+"/_matrix/client/v3/login", "application/json", bytes.NewReader(body))
		require.NoError(t, err)
		assert.Equal(t, "@grace:"+masServerName, gjson.Get(readBody(t, res), "user_id").Str)
	})
}
