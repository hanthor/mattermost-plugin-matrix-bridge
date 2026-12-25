package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/e2e/capabilities"
)

// TestCompanyLoginForBothSides is the recommended set-up of docs/MAS_SETUP.md
// from start to finish: one OpenID Connect provider signs people in to
// Mattermost and, through Matrix Authentication Service, to Matrix. Only the
// bridge makes and links accounts here; the test just signs in on both sides,
// the way a person does.
func TestCompanyLoginForBothSides(t *testing.T) {
	stack := startMASStackWith(t, masStackOptions{CompanyLogin: true})
	ctx := context.Background()

	license, _, err := stack.MMAdmin.GetOldClientLicense(ctx, "")
	require.NoError(t, err)
	if license["OpenId"] != "true" {
		require.NotEqual(t, defaultMattermostImage, envOr("E2E_MATTERMOST_IMAGE", defaultMattermostImage), "this edition had OpenID Connect sign-in; docs/MAS_SETUP.md says so")
		t.Skip("this Mattermost edition has no OpenID Connect sign-in")
	}

	team := stack.mm.CreateTeam(t, ctx, stack.MMAdmin, "company")
	channel, _, err := stack.MMAdmin.CreateChannel(ctx, &model.Channel{TeamId: team.Id, Name: "sso", DisplayName: "SSO", Type: model.ChannelTypeOpen})
	require.NoError(t, err)

	signedIn := false
	var ada *model.User
	var adaMM *model.Client4
	var adaToken, room string

	t.Run("the company login makes a Mattermost account", func(t *testing.T) {
		adaMM, ada = signInToMattermost(t, stack, "ada@example.com")
		assert.Equal(t, "ada", ada.Username)
		assert.Equal(t, "openid", ada.AuthService)
	})
	require.NotNil(t, ada)

	t.Run("a message from Mattermost arrives from the person's own Matrix account", func(t *testing.T) {
		_, _, err := stack.MMAdmin.AddTeamMember(ctx, team.Id, ada.Id)
		require.NoError(t, err)
		_, _, err = stack.MMAdmin.AddChannelMember(ctx, channel.Id, ada.Id)
		require.NoError(t, err)
		_, _, err = adaMM.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "Typed in Mattermost"})
		require.NoError(t, err)
		WaitFor(t, bridgeTimeout, "the bridge to make Ada's account and link it to her company login", func() bool {
			return strings.Contains(mirrorRecord(t, stack, ada.Id), `"mas_linked":true`)
		})
	})

	t.Run("the same company login leads to that account in Matrix", func(t *testing.T) {
		userID, token := signInToMatrix(t, stack, "ada@example.com")
		require.Equal(t, "@ada:"+masServerName, userID)
		adaToken, signedIn = token, true

		WaitFor(t, bridgeTimeout, "Ada to find the channel's room and her message in it", func() bool {
			room = roomWithMessage(t, stack, adaToken, "Typed in Mattermost", userID)
			return room != ""
		})
	})
	require.True(t, signedIn, "Ada did not get in to Matrix")

	t.Run("a message from Matrix is her own post in Mattermost", func(t *testing.T) {
		sendText(t, stack.Client(), stack.SynapseBase, room, adaToken, "", "Typed in Element")
		post := WaitForPostWithMessage(t, stack.MMAdmin, channel.Id, "Typed in Element")
		assert.Equal(t, ada.Id, post.UserId, "posted by the one person, not a second account")
		capabilities.Verify(t, "mirror.sso_provider", post.UserId == ada.Id)
	})

	t.Run("someone who had a password account moves to the company login", func(t *testing.T) {
		bob, _, err := stack.MMAdmin.CreateUser(ctx, &model.User{Username: "bob", Email: "bob@example.com", Password: dexUserPass})
		require.NoError(t, err)
		_, _, err = stack.MMAdmin.AddTeamMember(ctx, team.Id, bob.Id)
		require.NoError(t, err)
		_, _, err = stack.MMAdmin.AddChannelMember(ctx, channel.Id, bob.Id)
		require.NoError(t, err)
		WaitFor(t, bridgeTimeout, "the bridge to make Bob's account", func() bool { return mirrorRecord(t, stack, bob.Id) != "" })

		browser := stack.Client()
		bobPage := model.NewAPIv4Client(stack.MMBase)
		bobPage.HTTPClient = browser
		link, _, err := bobPage.SwitchAccountType(ctx, &model.SwitchRequest{
			CurrentService: "email", NewService: "openid", Email: "bob@example.com", Password: dexUserPass,
		})
		require.NoError(t, err)
		// While Bob is at the company's sign-in page something in Mattermost reads
		// his account, which puts it in the cache. Mattermost goes on serving that
		// copy after the move (seen in 12.1); the bridge must not fall for it.
		time.Sleep(time.Second)
		_, _, err = stack.MMAdmin.GetUser(ctx, bob.Id, "")
		require.NoError(t, err)

		signInAt(t, stack, browser, link, "bob@example.com")
		bobMM, moved := signInToMattermost(t, stack, "bob@example.com")
		require.Equal(t, bob.Id, moved.Id, "still the same Mattermost account")
		stored, _, err := stack.MMAdmin.GetUserByEmail(ctx, "bob@example.com", "") // not from the cache
		require.NoError(t, err)
		require.Equal(t, "openid", stored.AuthService)

		_, _, err = bobMM.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "Bob after the move"})
		require.NoError(t, err)
		WaitFor(t, bridgeTimeout, "the bridge to link Bob's company login", func() bool {
			return strings.Contains(mirrorRecord(t, stack, bob.Id), `"mas_linked":true`)
		})
		userID, _ := signInToMatrix(t, stack, "bob@example.com")
		assert.Equal(t, "@bob:"+masServerName, userID)
	})
}

// mirrorRecord is what the bridge stored about a person's Matrix account.
func mirrorRecord(t *testing.T, s *masStack, userID string) string {
	t.Helper()
	return s.mm.QuerySQL(t, "SELECT coalesce(max(convert_from(pvalue, 'UTF8')), '') FROM pluginkeyvaluestore WHERE pkey = 'mirror_account_"+userID+"'")
}

// signInAt opens a Mattermost sign-in link, signs in at Dex and comes back.
func signInAt(t *testing.T, s *masStack, browser *http.Client, link, email string) {
	t.Helper()
	back := walkDexLogin(t, browser, link, email, s.MMBase+"/signup/openid/complete")
	res, err := browser.Get(back)
	require.NoError(t, err)
	body := readBody(t, res)
	require.Less(t, res.StatusCode, 400, "%s: %s", back, truncateForLog(body))
	require.NotContains(t, res.Header.Get("Location"), "/error", "Mattermost refused the sign-in")
}

// signInToMattermost signs a person in through Dex and returns their session.
func signInToMattermost(t *testing.T, s *masStack, email string) (*model.Client4, *model.User) {
	t.Helper()
	browser := s.Client()
	signInAt(t, s, browser, s.MMBase+"/oauth/openid/login", email)
	site, err := url.Parse(s.MMBase)
	require.NoError(t, err)
	cl := model.NewAPIv4Client(s.mm.URL)
	for _, c := range browser.Jar.Cookies(site) {
		if c.Name == model.SessionCookieToken {
			cl.SetToken(c.Value)
		}
	}
	require.NotEmpty(t, cl.AuthToken, "Mattermost started no session")
	me, _, err := cl.GetMe(context.Background(), "")
	require.NoError(t, err)
	return cl, me
}

// signInToMatrix signs a person in through MAS and Dex, the way Element does.
func signInToMatrix(t *testing.T, s *masStack, email string) (userID, token string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"type": "m.login.token", "token": walkMatrixSSO(t, s, email)})
	res, err := s.Client().Post(s.MASBase+"/_matrix/client/v3/login", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	login := readBody(t, res)
	require.Equal(t, http.StatusOK, res.StatusCode, login)
	return gjson.Get(login, "user_id").Str, gjson.Get(login, "access_token").Str
}

// roomWithMessage finds the joined room in which sender wrote text. (A repeated
// first sync would not do: Synapse answers it from its cache.)
func roomWithMessage(t *testing.T, s *masStack, token, text, sender string) string {
	t.Helper()
	get := func(path string) gjson.Result {
		req, err := http.NewRequest(http.MethodGet, s.SynapseBase+"/_matrix/client/v3"+path, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := s.Client().Do(req)
		require.NoError(t, err)
		return gjson.Parse(readBody(t, res))
	}
	for _, room := range get("/joined_rooms").Get("joined_rooms").Array() {
		for _, ev := range get("/rooms/" + url.PathEscape(room.Str) + "/messages?dir=b&limit=50").Get("chunk").Array() {
			if ev.Get("content.body").Str == text && ev.Get("sender").Str == sender {
				return room.Str
			}
		}
	}
	return ""
}
