package e2e

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/moby/moby/api/types/container"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
	"github.com/tidwall/gjson"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/e2e/capabilities"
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

// The service that starts a recorder container for each recorded call.
const defaultCallsOffloaderImage = "mattermost/calls-offloader@sha256:db81e4066501d72b3a523f25ecebe82f895b77469c1c79952841fba1b3f0bb72"

// TestCallRecording records a real call: Mattermost's own recorder joins it in a
// browser, and the video it uploads must reach the Matrix room in the thread of
// the call's announcement. The Calls plugin allows recordings without a license
// on a server in developer mode, which the test server is.
func TestCallRecording(t *testing.T) {
	h := NewHarness(t)
	ctx := context.Background()
	alice := h.NewMatrixUser("alice")
	channel := h.CreateChannel("recorded-call", "Recorded Call")
	roomID := h.CreateMappedRoom(alice, channel.Id, "Recorded Call")

	nw := h.Deployment.Network()
	offloader, err := testcontainers.Run(ctx, envOr("E2E_CALLS_OFFLOADER_IMAGE", defaultCallsOffloaderImage),
		testcontainers.WithEnv(map[string]string{
			"API_SECURITY_ALLOWSELFREGISTRATION": "true",
			"LOGGER_ENABLEFILE":                  "false",
			"JOBS_DOCKER_OUTPUTLOGS":             "true",
			"DOCKER_NETWORK":                     nw, // where the recorder reaches Mattermost
		}),
		testcontainers.WithExposedPorts("4545/tcp"),
		network.WithNetworkName([]string{"calls-offloader"}, nw),
		// It starts the recorders through the host's Docker.
		testcontainers.WithConfigModifier(func(c *container.Config) { c.User = "0:0" }),
		testcontainers.WithHostConfigModifier(func(c *container.HostConfig) {
			c.Binds = append(c.Binds, "/var/run/docker.sock:/var/run/docker.sock")
		}),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/version").WithPort("4545/tcp").WithStartupTimeout(time.Minute)),
	)
	t.Cleanup(func() {
		if offloader == nil {
			return
		}
		if t.Failed() {
			dumpDockerLogs(t, offloader, "calls-offloader")
		}
		_ = offloader.Terminate(context.Background())
	})
	require.NoError(t, err, "start calls-offloader")

	cfg, _, err := h.Admin.GetConfig(ctx)
	require.NoError(t, err)
	cfg.PluginSettings.Plugins[callsPluginID] = map[string]any{
		"enablerecordings": true,
		"jobserviceurl":    "http://calls-offloader:4545",
		"recordingquality": "low",
	}
	_, _, err = h.Admin.UpdateConfig(ctx, cfg)
	require.NoError(t, err)
	h.Mattermost.InstallPrepackaged(t, h.Admin, callsPluginID, "calls")

	record := func(action string) (int, string) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.Mattermost.URL+"/plugins/"+callsPluginID+"/calls/"+channel.Id+"/recording/"+action, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+h.Admin.AuthToken)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}

	ws := newMMClient(t, h.Mattermost.URL, h.Admin.AuthToken)
	// The Calls plugin drops a participant who sends no sound or picture after
	// about ten seconds, and ends the call once only the recorder is left. This
	// client has neither, so it keeps joining from new connections.
	joins := make(chan struct{})
	go func() {
		client := ws.ws
		for {
			client.SendMessage("custom_"+callsPluginID+"_join", map[string]any{"channelID": channel.Id})
			select {
			case <-joins:
				return
			case <-time.After(4 * time.Second):
			}
			next, err := model.NewWebSocketClient4("ws"+strings.TrimPrefix(h.Mattermost.URL, "http"), h.Admin.AuthToken)
			if err != nil {
				continue
			}
			next.Listen()
			go func() {
				for range next.EventChannel { //nolint:revive // only read so the connection keeps going
				}
			}()
			t.Cleanup(next.Close)
			client = next
		}
	}()
	stopJoining := sync.OnceFunc(func() { close(joins) })
	defer stopJoining()
	notice := WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool {
		return containsFold(ev.Get("content.body").Str, "started a call in Mattermost")
	})

	// The plugin fetches the recorder in the background once it is enabled.
	WaitFor(t, 3*time.Minute, "the recording to be accepted", func() bool {
		status, body := record("start")
		if status != http.StatusOK {
			t.Logf("start recording: %d %s", status, body)
			time.Sleep(3 * time.Second)
		}
		return status == http.StatusOK
	})
	// It runs once the recorder's browser has joined the call.
	WaitFor(t, 2*time.Minute, "the recorder to join the call", func() bool {
		for _, ev := range ws.Events("custom_" + callsPluginID + "_call_job_state") {
			state, _ := ev.GetData()["jobState"].(map[string]any)
			if reason, _ := state["err"].(string); reason != "" {
				t.Fatalf("the recorder failed: %s", reason)
			}
			if started, _ := state["start_at"].(float64); started > 0 {
				return true
			}
		}
		return false
	})
	time.Sleep(8 * time.Second) // something to record
	status, body := record("stop")
	require.Equal(t, http.StatusOK, status, body)
	stopJoining()

	WaitFor(t, 2*time.Minute, "the recording in the Matrix room", func() bool {
		found := false
		timelineHas(t, alice, roomID, func(ev gjson.Result) bool {
			if ev.Get("content.msgtype").Str != "m.video" {
				return false
			}
			found = true
			assert.Equal(t, "m.thread", ev.Get(`content.m\.relates_to.rel_type`).Str)
			assert.Equal(t, notice.Get("event_id").Str, ev.Get(`content.m\.relates_to.event_id`).Str, "in the thread of the call's announcement")
			assert.Greater(t, ev.Get("content.info.size").Int(), int64(10_000), "a real video")
			return true
		})
		return found
	})
	WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool {
		return containsFold(ev.Get("content.body").Str, "Call recording")
	})
	capabilities.Verify(t, "calls.recordings", true)
}
