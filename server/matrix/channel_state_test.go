package matrix

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func channelStateClient(t *testing.T, single, all string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/state") {
			_, _ = w.Write([]byte(all))
			return
		}
		assert.Equal(t, "event", r.URL.Query().Get("format"))
		_, _ = w.Write([]byte(single))
	}))
	t.Cleanup(srv.Close)
	c := NewClientWithLoggerAndRateLimit(srv.URL, "as-token", "remote", NewTestLogger(t), TestRateLimitConfig())
	c.SetServerDomain("example.com")
	return c
}

// Anyone can make a room, write the bridge's state event into it and invite the
// bot. That must not connect the room to a channel.
func TestAChannelNamedByAnyoneButTheBridgeIsIgnored(t *testing.T) {
	const byBot, byMallory = `"sender":"@_mattermost_bridge:example.com"`, `"sender":"@mallory:example.com"`
	event := func(sender string) string {
		return `{"type":"com.mattermost.bridge.channel","state_key":"",` + sender + `,"content":{"mattermost_channel_id":"secret"}}`
	}
	contentOnly := `{"mattermost_channel_id":"secret"}`

	for name, tc := range map[string]struct{ single, all, want string }{
		"written by the bridge":                         {event(byBot), "", "secret"},
		"written by someone else":                       {event(byMallory), "", ""},
		"the bot's name on another server":              {event(`"sender":"@_mattermost_bridge:evil.example"`), "", ""},
		"content only, state written by the bridge":     {contentOnly, "[" + event(byBot) + "]", "secret"},
		"content only, state written by someone else":   {contentOnly, "[" + event(byMallory) + "]", ""},
		"content only, and nothing in the state to see": {contentOnly, "[]", ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := channelStateClient(t, tc.single, tc.all).GetMattermostChannelID("!room:example.com")
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
