package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/matrix"
	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/store/kvstore"
)

const (
	callTestRoom    = "!room:example.com"
	callTestChannel = "ch1"
)

type recordedRequest struct {
	Method string
	Path   string
	Body   map[string]any
}

// recordingHomeserver accepts every request and remembers the writes.
type recordingHomeserver struct {
	mu       sync.Mutex
	requests []recordedRequest
	server   *httptest.Server
	counter  int
	state    map[string]string // event type -> content served for GET .../state/<type>/
	denied   string            // PUTs whose path contains this get M_FORBIDDEN
}

func newRecordingHomeserver(t *testing.T) *recordingHomeserver {
	t.Helper()
	h := &recordingHomeserver{}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		path := r.URL.Path
		if h.denied != "" && r.Method == http.MethodPut && strings.Contains(path, h.denied) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errcode":"M_FORBIDDEN","error":"no"}`))
			return
		}
		for eventType, content := range h.state {
			if r.Method == http.MethodGet && strings.Contains(path, "/state/"+eventType) {
				_, _ = w.Write([]byte(content))
				return
			}
		}
		if r.Method == http.MethodPut {
			h.requests = append(h.requests, recordedRequest{Method: r.Method, Path: path, Body: body})
			h.counter++
			_ = json.NewEncoder(w).Encode(map[string]string{"event_id": "$event" + string(rune('0'+h.counter))})
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(h.server.Close)
	return h
}

func (h *recordingHomeserver) puts(contains string) []recordedRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []recordedRequest
	for _, r := range h.requests {
		if strings.Contains(r.Path, contains) {
			out = append(out, r)
		}
	}
	return out
}

func newCallsTestPlugin(t *testing.T, hs *recordingHomeserver, mode string) (*Plugin, *plugintest.API) {
	t.Helper()
	p, api := newAppServiceTestPlugin(t, true)

	// Replace the default GetConfig expectation with one that has a site URL.
	kept := api.ExpectedCalls[:0]
	for _, c := range api.ExpectedCalls {
		if c.Method != "GetConfig" {
			kept = append(kept, c)
		}
	}
	api.ExpectedCalls = kept
	site := "https://chat.example.com"
	api.On("GetConfig").Return(&model.Config{ServiceSettings: model.ServiceSettings{SiteURL: &site}}).Maybe()

	p.configuration.MatrixServerURL = hs.server.URL
	p.configuration.MatrixServerDomain = "example.com"
	p.configuration.CallsMode = mode
	p.matrixClient = matrix.NewClientWithLoggerAndRateLimit(hs.server.URL, "as-token", "remote", matrix.NewTestLogger(t), matrix.TestRateLimitConfig())
	p.matrixClient.SetServerDomain("example.com")
	p.metrics = NewMetrics()
	p.initBridges()

	// The channel is bridged to the room.
	require.NoError(t, p.kvstore.Set(kvstore.BuildChannelMappingKey(callTestChannel), []byte(callTestRoom)))
	require.NoError(t, p.kvstore.Set(kvstore.BuildRoomMappingKey(callTestRoom), []byte(callTestChannel)))

	api.On("GetChannel", callTestChannel).Return(&model.Channel{Id: callTestChannel, TeamId: "team1", Name: "town", DisplayName: "Town"}, nil).Maybe()
	api.On("GetTeam", "team1").Return(&model.Team{Id: "team1", Name: "acme"}, nil).Maybe()
	return p, api
}

// seedGhost gives a Mattermost user a ghost that is already in the room.
func seedGhost(t *testing.T, p *Plugin, api *plugintest.API, u *model.User) string {
	t.Helper()
	ghost := "@_mattermost_" + u.Id + ":example.com"
	require.NoError(t, p.kvstore.Set(kvstore.BuildGhostUserKey(u.Id), []byte(ghost)))
	require.NoError(t, p.kvstore.Set(kvstore.BuildGhostRoomKey(u.Id, callTestRoom), []byte("joined")))
	api.On("GetUser", u.Id).Return(u, nil).Maybe()
	return ghost
}

func callPost(id string, props map[string]any) *model.Post {
	return &model.Post{Id: id, UserId: "mm-ada", ChannelId: callTestChannel, Type: callPostType, Props: props}
}

func TestMattermostCallIsAnnouncedAndEnded(t *testing.T) {
	hs := newRecordingHomeserver(t)
	p, api := newCallsTestPlugin(t, hs, "")
	ada := &model.User{Id: "mm-ada", Username: "ada", FirstName: "Ada", LastName: "Admin"}
	dave := &model.User{Id: "mm-dave", Username: "dave", FirstName: "Dave", LastName: "Diaz"}
	ghost := seedGhost(t, p, api, ada)
	api.On("GetUser", dave.Id).Return(dave, nil).Maybe()
	bridge := p.mattermostToMatrixBridge

	// The call starts.
	start := callPost("call1", map[string]any{"start_at": float64(1_000_000), "end_at": float64(0), "participants": []any{"mm-ada"}})
	require.NoError(t, bridge.SyncPostToMatrix(start, callTestChannel))

	notices := hs.puts("/send/m.room.message/")
	require.Len(t, notices, 1)
	assert.Equal(t, "m.notice", notices[0].Body["msgtype"])
	body, _ := notices[0].Body["body"].(string)
	assert.Contains(t, body, "Ada Admin started a call in Mattermost")
	assert.Contains(t, body, "https://chat.example.com/acme/channels/town?join_call=true")
	assert.Contains(t, notices[0].Body["formatted_body"], `<a href="https://chat.example.com/acme/channels/town?join_call=true">Join the call</a>`)

	states := hs.puts("/state/" + callStateEventType + "/call1")
	require.Len(t, states, 1)
	assert.Equal(t, "call1", states[0].Body["post_id"])
	assert.Equal(t, []any{"Ada Admin"}, states[0].Body["participants"])
	_ = ghost

	// Someone joins: the state follows, no new notice.
	joined := callPost("call1", map[string]any{"start_at": float64(1_000_000), "end_at": float64(0), "participants": []any{"mm-ada", "mm-dave"}})
	require.NoError(t, bridge.SyncPostToMatrix(joined, callTestChannel))
	assert.Len(t, hs.puts("/send/m.room.message/"), 1, "participant changes do not repeat the announcement")
	states = hs.puts("/state/" + callStateEventType + "/call1")
	require.Len(t, states, 2)
	assert.Equal(t, []any{"Ada Admin", "Dave Diaz"}, states[1].Body["participants"])

	// An unchanged update does nothing.
	require.NoError(t, bridge.SyncPostToMatrix(joined, callTestChannel))
	assert.Len(t, hs.puts("/state/"+callStateEventType+"/call1"), 2)

	// The call ends: the notice is edited and the state cleared.
	ended := callPost("call1", map[string]any{"start_at": float64(1_000_000), "end_at": float64(1_000_000 + 12*60_000), "participants": []any{"mm-ada", "mm-dave"}})
	require.NoError(t, bridge.SyncPostToMatrix(ended, callTestChannel))
	edits := hs.puts("/send/m.room.message/")
	require.Len(t, edits, 2)
	relates, _ := edits[1].Body["m.relates_to"].(map[string]any)
	assert.Equal(t, "m.replace", relates["rel_type"])
	newContent, _ := edits[1].Body["m.new_content"].(map[string]any)
	assert.Equal(t, "📞 Call ended · 12 min · 2 participant(s)", newContent["body"])
	states = hs.puts("/state/" + callStateEventType + "/call1")
	require.Len(t, states, 3)
	assert.Empty(t, states[2].Body, "state is cleared when the call ends")

	// A late update after the end does nothing more.
	require.NoError(t, bridge.SyncPostToMatrix(ended, callTestChannel))
	assert.Len(t, hs.puts("/send/m.room.message/"), 2)
}

func TestCallThatEndedBeforeTheBridgeSawItIsIgnored(t *testing.T) {
	hs := newRecordingHomeserver(t)
	p, api := newCallsTestPlugin(t, hs, "")
	seedGhost(t, p, api, &model.User{Id: "mm-ada", Username: "ada"})
	ended := callPost("old", map[string]any{"start_at": float64(1), "end_at": float64(2)})
	require.NoError(t, p.mattermostToMatrixBridge.SyncPostToMatrix(ended, callTestChannel))
	assert.Empty(t, hs.puts("/send/"))
}

func TestCallsCanBeSwitchedOff(t *testing.T) {
	hs := newRecordingHomeserver(t)
	p, api := newCallsTestPlugin(t, hs, callsModeOff)
	seedGhost(t, p, api, &model.User{Id: "mm-ada", Username: "ada"})
	require.NoError(t, p.mattermostToMatrixBridge.SyncPostToMatrix(callPost("c", map[string]any{"start_at": float64(1)}), callTestChannel))
	assert.Empty(t, hs.puts("/send/"))

	event := MatrixEvent{Type: callMemberEventRTC, RoomID: callTestRoom, Sender: "@alice:example.com", StateKey: strPtr("k"), Content: map[string]any{"x": 1}}
	require.NoError(t, p.handleMatrixCallEvent(event, callTestChannel))
	api.AssertNotCalled(t, "CreatePost", mock.Anything)
}

func strPtr(s string) *string { return &s }

func newInboundCallTest(t *testing.T) (*Plugin, *plugintest.API, *[]*model.Post, *[]*model.Post) {
	t.Helper()
	hs := newRecordingHomeserver(t)
	p, api := newCallsTestPlugin(t, hs, "")
	p.configuration.ElementURL = "https://chat.example.com"

	alice := &model.User{Id: "mm-alice", Username: "matrix_alice", FirstName: "Alice", LastName: "Anders"}
	bob := &model.User{Id: "mm-bob", Username: "matrix_bob", FirstName: "Bob", LastName: "Brandt"}
	for matrixID, u := range map[string]*model.User{"@alice:example.com": alice, "@bob:example.com": bob} {
		require.NoError(t, p.kvstore.Set(kvstore.BuildMatrixUserKey(matrixID), []byte(u.Id)))
		api.On("GetUser", u.Id).Return(u, nil).Maybe()
	}

	api.On("GetTeamMember", mock.Anything, mock.Anything).Return(&model.TeamMember{}, nil).Maybe()

	var created, updated []*model.Post
	api.On("CreatePost", mock.Anything).Run(func(args mock.Arguments) {
		post := args.Get(0).(*model.Post).Clone()
		post.Id = "card1"
		created = append(created, post)
	}).Return(&model.Post{Id: "card1"}, nil).Maybe()
	api.On("GetPost", "card1").Return(func(string) *model.Post {
		if len(updated) > 0 {
			return updated[len(updated)-1].Clone()
		}
		if len(created) > 0 {
			return created[0].Clone()
		}
		return &model.Post{Id: "card1"}
	}, nil).Maybe()
	api.On("UpdatePost", mock.Anything).Run(func(args mock.Arguments) {
		updated = append(updated, args.Get(0).(*model.Post).Clone())
	}).Return(func(post *model.Post) *model.Post { return post }, nil).Maybe()
	return p, api, &created, &updated
}

func memberEvent(typ, user, key string, content map[string]any, ts int64) MatrixEvent {
	return MatrixEvent{Type: typ, RoomID: callTestRoom, Sender: user, StateKey: &key, Content: content, Timestamp: ts}
}

func TestMatrixCallIsShownAsACardAndEnds(t *testing.T) {
	p, _, created, updated := newInboundCallTest(t)
	now := time.Now().UnixMilli()

	// Alice joins an Element Call: a card appears.
	require.NoError(t, p.handleMatrixCallEvent(memberEvent(callMemberEventRTC, "@alice:example.com", "_@alice:example.com_D1", map[string]any{"application": "m.call"}, now), callTestChannel))
	require.Len(t, *created, 1)
	card := (*created)[0]
	assert.Equal(t, matrixCallPostType, card.Type)
	assert.Equal(t, "mm-alice", card.UserId, "posted as the Matrix user's Mattermost account")
	assert.Equal(t, true, card.Props["from_matrix"], "the card must not be relayed back to Matrix")
	assert.Equal(t, []string{"Alice Anders"}, card.Props["participants"])
	assert.Equal(t, "https://chat.example.com/#/room/!room:example.com", card.Props["join_url"])
	assert.Contains(t, card.Message, "Alice Anders started a call in Matrix")

	// Bob joins through the legacy event type: the same card is updated.
	require.NoError(t, p.handleMatrixCallEvent(memberEvent(callMemberEventLegacy, "@bob:example.com", "_@bob:example.com_D2", map[string]any{"application": "m.call"}, now+1000), callTestChannel))
	assert.Len(t, *created, 1, "one card per call")
	require.Len(t, *updated, 1)
	assert.Equal(t, []string{"Alice Anders", "Bob Brandt"}, (*updated)[0].Props["participants"])

	// Alice leaves: still running. Bob leaves: the call ends.
	require.NoError(t, p.handleMatrixCallEvent(memberEvent(callMemberEventRTC, "@alice:example.com", "_@alice:example.com_D1", map[string]any{}, now+2000), callTestChannel))
	require.NoError(t, p.handleMatrixCallEvent(memberEvent(callMemberEventLegacy, "@bob:example.com", "_@bob:example.com_D2", map[string]any{}, now+3000), callTestChannel))
	last := (*updated)[len(*updated)-1]
	assert.Greater(t, propInt64(last.Props, "end_at"), int64(0))
	assert.Contains(t, last.Message, "Call ended")
	assert.Equal(t, []string{"Alice Anders", "Bob Brandt"}, last.Props["participants"], "the card keeps who was in the call")

	// A new call in the same room gets a new card.
	*created = nil
	require.NoError(t, p.handleMatrixCallEvent(memberEvent(callMemberEventRTC, "@bob:example.com", "_@bob:example.com_D3", map[string]any{"application": "m.call"}, now+60_000), callTestChannel))
	assert.Len(t, *created, 1)
}

func TestMatrixCallMembershipExpires(t *testing.T) {
	p, _, created, updated := newInboundCallTest(t)
	now := time.Now().UnixMilli()

	// Membership that expired in the past does not start a call.
	expired := memberEvent(callMemberEventLegacy, "@alice:example.com", "k1", map[string]any{"expires": float64(1000)}, now-60_000)
	require.NoError(t, p.handleMatrixCallEvent(expired, callTestChannel))
	assert.Empty(t, *created)

	// A live one does, and the sweep ends it once it lapses.
	live := memberEvent(callMemberEventLegacy, "@alice:example.com", "k1", map[string]any{"expires": float64(2000)}, now)
	require.NoError(t, p.handleMatrixCallEvent(live, callTestChannel))
	require.Len(t, *created, 1)

	var rec matrixCallRecord
	require.True(t, loadJSON(p.kvstore, matrixCallKeyPrefix+callTestRoom, &rec))
	m := rec.Members["k1"]
	m.Expires = now - 1
	rec.Members["k1"] = m
	require.NoError(t, storeJSON(p.kvstore, matrixCallKeyPrefix+callTestRoom, &rec))

	p.sweepCalls()
	require.NotEmpty(t, *updated)
	assert.Contains(t, (*updated)[len(*updated)-1].Message, "Call ended")
}

func TestStartCallJoinableFromBothSides(t *testing.T) {
	hs := newRecordingHomeserver(t)
	p, api := newCallsTestPlugin(t, hs, callsModeElementCall)
	p.configuration.ElementCallURL = "https://call.example.com/room?roomId={room_id}&name={display_name}"
	ada := &model.User{Id: "mm-ada", Username: "ada", FirstName: "Ada", LastName: "Admin"}
	seedGhost(t, p, api, ada)

	var posts []*model.Post
	api.On("CreatePost", mock.Anything).Run(func(args mock.Arguments) {
		posts = append(posts, args.Get(0).(*model.Post).Clone())
	}).Return(&model.Post{Id: "card1"}, nil).Maybe()

	hs.state = map[string]string{"m.room.join_rules": `{"join_rule":"public"}`}

	personalURL, note, err := p.StartCall("mm-ada", callTestChannel, "")
	require.NoError(t, err)
	assert.Empty(t, note, "everybody can join")
	assert.Equal(t, "https://call.example.com/room?roomId=%21room%3Aexample.com&name=Ada%20Admin", personalURL, "the starter's own link")
	joinURL := "https://call.example.com/room?roomId=%21room%3Aexample.com&name=" // what everybody else gets

	widgets := hs.puts("/state/" + widgetStateEventType + "/" + callWidgetID(callTestChannel))
	require.Len(t, widgets, 1, "Element gets a widget for the call")
	assert.Equal(t, joinURL, widgets[0].Body["url"])
	notices := hs.puts("/send/m.room.message/")
	require.Len(t, notices, 1)
	assert.Contains(t, notices[0].Body["body"], joinURL)

	require.Len(t, posts, 1, "Mattermost gets a card with a join button")
	assert.Equal(t, matrixCallPostType, posts[0].Type)
	assert.Equal(t, joinURL, posts[0].Props["join_url"])
	assert.Equal(t, joinURL+"{display_name}", posts[0].Props["join_template"], "the card fills in who looks at it")
	assert.Contains(t, posts[0].Message, "[Join the call]("+joinURL+")", "the mobile apps show only the message")
	assert.Equal(t, "Town", posts[0].Props["title"], "defaults to the channel name")

	// One call per room: asking again returns the running one.
	again, _, err := p.StartCall("mm-ada", callTestChannel, "Another")
	require.NoError(t, err)
	assert.Equal(t, personalURL, again)
	assert.Len(t, posts, 1)
	assert.Len(t, hs.puts("/send/m.room.message/"), 1)
}

func TestStartCallRightAfterTheLastPersonLeft(t *testing.T) {
	hs := newRecordingHomeserver(t)
	p, api := newCallsTestPlugin(t, hs, callsModeElementCall)
	p.configuration.ElementCallURL = "https://call.example.com"
	seedGhost(t, p, api, &model.User{Id: "mm-ada", Username: "ada"})
	require.NoError(t, p.kvstore.Set(kvstore.BuildMatrixUserKey("@alice:example.com"), []byte("mm-alice")))
	api.On("GetUser", "mm-alice").Return(&model.User{Id: "mm-alice", Username: "alice"}, nil).Maybe()
	api.On("GetTeamMember", mock.Anything, mock.Anything).Return(&model.TeamMember{}, nil).Maybe()
	var cards []*model.Post
	api.On("CreatePost", mock.Anything).Return(func(post *model.Post) *model.Post {
		post = post.Clone()
		post.Id = fmt.Sprintf("card%d", len(cards)+1)
		cards = append(cards, post)
		return post
	}, nil)
	api.On("GetPost", "card1").Return(&model.Post{Id: "card1"}, nil).Maybe()
	api.On("GetPost", "card2").Return(&model.Post{Id: "card2"}, nil).Maybe()
	ended := map[string]bool{}
	api.On("UpdatePost", mock.Anything).Run(func(args mock.Arguments) {
		post := args.Get(0).(*model.Post)
		ended[post.Id] = strings.Contains(post.Message, "Call ended")
	}).Return(&model.Post{}, nil).Maybe()

	content := map[string]any{"application": "m.call"}
	hs.state = map[string]string{"m.room.join_rules": `{"join_rule":"public"}`, callMemberEventRTC: `{"application":"m.call"}`}
	now := time.Now().UnixMilli()
	require.NoError(t, p.handleMatrixCallEvent(memberEvent(callMemberEventRTC, "@alice:example.com", "_@alice:example.com_D1", content, now), callTestChannel))
	require.Len(t, cards, 1)

	_, _, err := p.StartCall("mm-ada", callTestChannel, "Weekly sync")
	require.NoError(t, err)
	require.Len(t, cards, 1, "Alice is still in the call: it is the one to join")

	// Alice left, but the bridge has not handled that yet.
	hs.mu.Lock()
	hs.state[callMemberEventRTC] = `{}`
	hs.mu.Unlock()
	_, _, err = p.StartCall("mm-ada", callTestChannel, "Weekly sync")
	require.NoError(t, err)
	require.Len(t, cards, 2, "a new call")
	assert.True(t, ended["card1"])
	assert.Len(t, hs.puts("/send/m.room.message/"), 1, "the new call is announced")

	require.NoError(t, p.handleMatrixCallEvent(memberEvent(callMemberEventRTC, "@alice:example.com", "_@alice:example.com_D1", map[string]any{}, now+1), callTestChannel))
	assert.False(t, ended["card2"], "the end of the old call does not end the new one")
}

func TestStartCallExplainsWhatIsMissing(t *testing.T) {
	hs := newRecordingHomeserver(t)
	p, api := newCallsTestPlugin(t, hs, callsModePresence)
	api.On("GetUser", "mm-ada").Return(&model.User{Id: "mm-ada", Username: "ada"}, nil).Maybe()
	_, _, err := p.StartCall("mm-ada", callTestChannel, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not configured")

	p.configuration.CallsMode = callsModeElementCall
	p.configuration.ElementCallURL = "javascript:alert({room_id})"
	_, _, err = p.StartCall("mm-ada", callTestChannel, "")
	require.Error(t, err)

	p.configuration.ElementCallURL = "https://call.example.com/{room_id}"
	require.NoError(t, p.kvstore.Delete(kvstore.BuildChannelMappingKey(callTestChannel)))
	_, _, err = p.StartCall("mm-ada", callTestChannel, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not bridged")
}

func TestCallJoinTemplate(t *testing.T) {
	const room = "!a:b"
	full := "/room/#/Ops%20%26%20Dev?roomId=%21a%3Ab&viaServers=hs.example&displayName={display_name}"
	for configured, want := range map[string]string{
		"https://call.example.com":                "https://call.example.com" + full,
		" https://call.example.com/ ":             "https://call.example.com" + full,
		"https://call.example.com/room/":          "https://call.example.com" + full,
		"https://example.com/call":                "https://example.com/call" + full,
		"https://c.example/r?id={room_id}":        "https://c.example/r?id=%21a%3Ab",
		"https://c.example/{room_name}#{user_id}": "https://c.example/Ops%20%26%20Dev#{user_id}",
		"https://c.example/fixed?x=1":             "https://c.example/fixed?x=1",
	} {
		got, err := callJoinTemplate(configured, room, "Ops & Dev", "hs.example")
		require.NoError(t, err, configured)
		assert.Equal(t, want, got, configured)
	}
	for _, bad := range []string{"ftp://x.example", "javascript:alert(1)", "//no-scheme.example", "not a url", ""} {
		_, err := callJoinTemplate(bad, room, "x", "y")
		assert.Error(t, err, bad)
	}
	assert.Equal(t, "https://c.example/?n=Ada%20%26%20Bob&u=u1", personalCallURL("https://c.example/?n={display_name}&u={user_id}", "Ada & Bob", "u1"))
}

// Joining a call writes a state event, which only moderators may do in a room
// with the usual settings.
func TestStartCallLetsEverybodyInTheRoomJoin(t *testing.T) {
	start := func(t *testing.T, levels, joinRule, denied string) (*recordingHomeserver, string) {
		hs := newRecordingHomeserver(t)
		p, api := newCallsTestPlugin(t, hs, callsModeElementCall)
		p.configuration.ElementCallURL = "https://call.example.com"
		seedGhost(t, p, api, &model.User{Id: "mm-ada", Username: "ada"})
		api.On("CreatePost", mock.Anything).Return(&model.Post{Id: "card1"}, nil).Maybe()
		hs.state = map[string]string{"m.room.power_levels": levels, "m.room.join_rules": `{"join_rule":"` + joinRule + `"}`}
		hs.denied = denied
		_, note, err := p.StartCall("mm-ada", callTestChannel, "")
		require.NoError(t, err)
		return hs, note
	}
	const powerLevels = "/state/m.room.power_levels"

	t.Run("opens the permission when nobody chose a level", func(t *testing.T) {
		hs, note := start(t, `{"state_default":50,"ban":77,"events":{"m.room.name":50}}`, "public", "")
		puts := hs.puts(powerLevels)
		require.Len(t, puts, 1)
		assert.Equal(t, map[string]any{"m.room.name": 50.0, callMemberEventLegacy: 0.0, callMemberEventRTC: 0.0}, puts[0].Body["events"])
		assert.Equal(t, 77.0, puts[0].Body["ban"], "the rest is kept")
		assert.Empty(t, note)
	})
	t.Run("changes nothing when everybody can join already", func(t *testing.T) {
		hs, note := start(t, `{"events":{"org.matrix.msc3401.call.member":0}}`, "knock", "")
		assert.Empty(t, hs.puts(powerLevels))
		assert.Empty(t, note)
	})
	t.Run("respects a level somebody chose", func(t *testing.T) {
		hs, note := start(t, `{"events":{"org.matrix.msc3401.call.member":50}}`, "public", "")
		assert.Empty(t, hs.puts(powerLevels))
		assert.Contains(t, note, "Only moderators")
	})
	t.Run("says what to do when the bridge may not change it", func(t *testing.T) {
		hs, note := start(t, `{"state_default":50}`, "public", powerLevels)
		assert.Contains(t, note, "Roles & Permissions")
		notices := hs.puts("/send/m.room.message/")
		require.Len(t, notices, 2, "the room is told too, then the call is announced")
		assert.Contains(t, notices[0].Body["body"], "Only moderators can join calls")
	})
	t.Run("says who can join a private room", func(t *testing.T) {
		_, note := start(t, `{"state_default":0}`, "invite", "")
		assert.Contains(t, note, "The Matrix room is private")
	})
}

func TestFormatCallDuration(t *testing.T) {
	assert.Equal(t, "1 min", formatCallDuration(1000, 2000))
	assert.Equal(t, "12 min", formatCallDuration(1000, 1000+12*60_000))
	assert.Equal(t, "1 h", formatCallDuration(1000, 1000+60*60_000))
	assert.Equal(t, "1 h 5 min", formatCallDuration(1000, 1000+65*60_000))
	assert.Equal(t, "", formatCallDuration(0, 5000))
}

func TestCallPostWorkIsSerialized(t *testing.T) {
	var inside, overlaps int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := lockCallPost("post1")
			defer unlock()
			if atomic.AddInt32(&inside, 1) > 1 {
				atomic.AddInt32(&overlaps, 1)
			}
			time.Sleep(2 * time.Millisecond)
			atomic.AddInt32(&inside, -1)
		}()
	}
	wg.Wait()
	assert.Zero(t, overlaps, "two workers handled the same call post at once")
	callPostLocksMu.Lock()
	defer callPostLocksMu.Unlock()
	assert.Empty(t, callPostLocks, "locks are released when unused")
}

func TestCallRecordingIsRelayedInTheCallsThread(t *testing.T) {
	hs := newRecordingHomeserver(t)
	p, api := newCallsTestPlugin(t, hs, "")
	ada := &model.User{Id: "mm-ada", Username: "ada", FirstName: "Ada", LastName: "Admin"}
	seedGhost(t, p, api, ada)
	bridge := p.mattermostToMatrixBridge
	bridge.fileTracker = NewPendingFileTracker()
	bridge.postTracker = NewPostTracker(100)

	start := callPost("call1", map[string]any{"start_at": float64(1_000_000), "end_at": float64(0), "participants": []any{"mm-ada"}})
	require.NoError(t, bridge.SyncPostToMatrix(start, callTestChannel))
	notices := hs.puts("/send/m.room.message/")
	require.Len(t, notices, 1)

	api.On("GetPost", "call1").Return(start, nil).Maybe()
	api.On("GetProfileImage", mock.Anything).Return(nil, &model.AppError{Message: "none"}).Maybe()
	api.On("UpdatePost", mock.Anything).Return(func(post *model.Post) *model.Post { return post }, nil).Maybe()
	allowAnyGetPost(api)

	for _, tc := range []struct {
		name, postType, want string
	}{
		{"recording", callRecordingPostType, "🎙️ Call recording"},
		{"transcript", callTranscriptionPostType, "📝 Call transcript"},
	} {
		before := len(hs.puts("/send/m.room.message/"))
		rec := &model.Post{
			Id: "rec-" + tc.name, UserId: "mm-ada", ChannelId: callTestChannel, RootId: "call1",
			Type: tc.postType, Props: model.StringInterface{"call_post_id": "call1"},
		}
		require.NoError(t, bridge.SyncPostToMatrix(rec, callTestChannel), tc.name)
		sent := hs.puts("/send/m.room.message/")
		require.Len(t, sent, before+1, tc.name)
		last := sent[len(sent)-1]
		assert.Equal(t, tc.want, last.Body["body"], tc.name)
		relates, _ := last.Body["m.relates_to"].(map[string]any)
		assert.Equal(t, "m.thread", relates["rel_type"], "%s is threaded under the call's announcement", tc.name)
		assert.NotEmpty(t, relates["event_id"], tc.name)
	}
}
