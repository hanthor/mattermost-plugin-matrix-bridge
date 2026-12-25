package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
	"github.com/tidwall/gjson"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/e2e/capabilities"
)

// Pinned by digest; the versions are Element Call v0.30.2, lk-jwt-service
// 0.10.0 and LiveKit 1.14.1.
const (
	defaultElementCallImage = "ghcr.io/element-hq/element-call@sha256:fdc102ae93f25a5615dbb42bd5e79bdefff37266e7dd38ca05f77336ab227b6e"
	defaultLKJWTImage       = "ghcr.io/element-hq/lk-jwt-service@sha256:b821befeb148929825f1a9059253d9faa0764991f45c07a91db5ad21a81c2dde"
	defaultLiveKitImage     = "livekit/livekit-server@sha256:d5156d09b1053fd51a11d4cb568031185813044ea6a93a19363705fa270b1b3c"

	liveKitKey    = "devkey"
	liveKitSecret = "livekit-secret-for-the-end-to-end-tests"

	// The token service is an application service of the homeserver: that lets it
	// take people whose connection broke out of the call.
	lkJWTASToken = "as-token-of-the-call-token-service"
	lkJWTHSToken = "hs-token-of-the-call-token-service"
)

// startElementCall runs a real Element Call with its media server (LiveKit) and
// the service that hands Matrix users their media tokens (lk-jwt-service), all
// against the harness's homeserver. It returns Element Call's address, which a
// browser on the test host opens over localhost (a secure context, so camera
// and microphone work without TLS). The homeserver is restarted, so call it
// before creating Matrix clients.
func startElementCall(t *testing.T, h *Harness) string {
	t.Helper()
	ctx := context.Background()
	nw := h.Deployment.Network()

	run := func(name, image string, opts ...testcontainers.ContainerCustomizer) testcontainers.Container {
		c, err := testcontainers.Run(ctx, image, append(opts, network.WithNetworkName([]string{name}, nw))...)
		t.Cleanup(func() {
			if c == nil {
				return
			}
			if t.Failed() {
				dumpDockerLogs(t, c, name)
			}
			_ = c.Terminate(context.Background())
		})
		require.NoError(t, err, "start %s", name)
		return c
	}

	livekit := run("livekit", envOr("E2E_LIVEKIT_IMAGE", defaultLiveKitImage),
		testcontainers.WithEnv(map[string]string{"LIVEKIT_KEYS": liveKitKey + ": " + liveKitSecret}),
		testcontainers.WithCmd("--bind", "0.0.0.0"),
		testcontainers.WithExposedPorts("7880/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/").WithPort("7880/tcp").WithStartupTimeout(time.Minute)),
	)
	// The browser and the token service must reach LiveKit at the same address,
	// and media goes to the container directly, so use its address.
	inspect, err := livekit.Inspect(ctx)
	require.NoError(t, err)
	address := inspect.NetworkSettings.Networks[nw].IPAddress
	require.NotEmpty(t, address, "LiveKit's address on %s", nw)

	jwt := run("lk-jwt", envOr("E2E_LK_JWT_IMAGE", defaultLKJWTImage),
		testcontainers.WithEnv(map[string]string{
			"LIVEKIT_URL":                     fmt.Sprintf("ws://%s:7880", address),
			"LIVEKIT_KEY":                     liveKitKey,
			"LIVEKIT_SECRET":                  liveKitSecret,
			"LIVEKIT_JWT_BIND":                ":8080",
			"LIVEKIT_FULL_ACCESS_HOMESERVERS": "*",
			// Complement's homeservers use a certificate of their own CA.
			"LIVEKIT_INSECURE_SKIP_VERIFY_TLS": "YES_I_KNOW_WHAT_I_AM_DOING",
			// Notice people whose browser went away without leaving.
			"LIVEKIT_SANITY_CHECK_INTERVAL_SECONDS": "2",
			"LIVEKIT_AS_TOKEN":                      lkJWTASToken,
			"LIVEKIT_HS_TOKEN":                      lkJWTHSToken,
			"LIVEKIT_HS_SERVER_NAME":                HSName,
			"LIVEKIT_CS_API_URL_OVERRIDES":          HSName + "=http://" + HSName + ":8008",
		}),
		testcontainers.WithExposedPorts("8080/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/healthz").WithPort("8080/tcp").WithStartupTimeout(time.Minute)),
	)

	advertiseCallTransport(t, h, "http://"+mappedAddr(t, jwt, "8080/tcp"))

	homeserver := map[string]any{"base_url": h.Deployment.UnauthenticatedClient(t, HSName).BaseURL, "server_name": HSName}
	config, err := json.Marshal(map[string]any{"default_server_config": map[string]any{"m.homeserver": homeserver}})
	require.NoError(t, err)
	call := run("element-call", envOr("E2E_ELEMENT_CALL_IMAGE", defaultElementCallImage),
		testcontainers.WithFiles(testcontainers.ContainerFile{Reader: bytes.NewReader(config), ContainerFilePath: "/app/config.json", FileMode: 0o644}),
		testcontainers.WithExposedPorts("8080/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/config.json").WithPort("8080/tcp").WithStartupTimeout(time.Minute)),
	)
	return "http://" + mappedAddr(t, call, "8080/tcp")
}

// advertiseCallTransport configures Synapse the way Element Call's self-hosting
// guide asks: clients learn from the homeserver, not from its well-known file,
// which media service to use, and the token service is registered with it. Complement's image builds its configuration from a
// template, once, and leaves a marker file.
func advertiseCallTransport(t *testing.T, h *Harness, serviceURL string) {
	t.Helper()
	const template = "/conf/shared.yaml.j2"
	script := fmt.Sprintf(`set -e
sed -i 's/^experimental_features:$/&\n  msc4143_enabled: true/' %[1]s
grep -q msc4143_enabled %[1]s
printf '\nmatrix_rtc:\n  transports:\n    - type: livekit\n      livekit_service_url: %%s\n' '%[2]s' >> %[1]s
cat > /complement/appservice/call-token-service.yaml <<EOF
id: call-token-service
url: null
as_token: %[3]s
hs_token: %[4]s
sender_localpart: _call_token_service
rate_limited: false
namespaces: {users: [{exclusive: false, regex: "@.*"}], rooms: [], aliases: []}
EOF
rm -f /conf/workers_have_been_configured`, template, serviceURL, lkJWTASToken, lkJWTHSToken)
	out, err := exec.Command("docker", "exec", h.Deployment.ContainerID(t, HSName), "sh", "-c", script).CombinedOutput()
	require.NoError(t, err, "configure Synapse for calls: %s", out)
	h.Deployment.StopServer(t, HSName)
	h.Deployment.StartServer(t, HSName)
}

// TestElementCall holds a real call between the two sides: Carol opens it from
// the card in Mattermost, Alice from Element, and each must receive the other's
// sound and picture. TestCalls covers the bridge's side of calls without one.
//
// Like TestMattermostUI it needs Node.js and Playwright's Chromium on the test
// host, so it runs only when E2E_UI is set (see `make ui-tests`).
func TestElementCall(t *testing.T) {
	if os.Getenv("E2E_UI") == "" {
		t.Skip("set E2E_UI=1 to run the browser-level call test")
	}
	h := NewHarnessWithOptions(t, HarnessOptions{CallsMode: "element_call", ElementCallURL: "https://call.invalid"})
	ctx := context.Background()
	callURL := startElementCall(t, h)
	// Only the address: the bridge knows how Element Call names a room.
	h.SetBridgeSetting("element_call_url", callURL)
	homeserverURL := h.Deployment.UnauthenticatedClient(t, HSName).BaseURL

	alice := h.NewMatrixUser("alice")
	carol, carolClient, carolPassword := h.CreateMattermostUserWithPassword("carol")
	carol.FirstName, carol.LastName = "Carol", "Jones"
	_, _, err := h.Admin.UpdateUser(ctx, carol)
	require.NoError(t, err)

	channel := h.CreateChannel("calls", "Weekly calls")
	roomID := h.CreateMappedRoom(alice, channel.Id, "Weekly calls")
	_, _, err = h.Admin.AddChannelMember(ctx, channel.Id, carol.Id)
	require.NoError(t, err)

	start := func() string {
		resp, _, err := carolClient.ExecuteCommand(ctx, channel.Id, "/matrix call Weekly sync")
		require.NoError(t, err)
		require.Contains(t, resp.Text, callURL+"/room/#/Weekly%20calls?roomId=", resp.Text)
		return resp.Text
	}

	// The room has the usual settings: only moderators may write the record of
	// who is in a call, and Element Call drops everybody else. The bridge opens
	// that when it is a room admin.
	h.GrantBridgePower(alice, roomID, 100)
	require.NotContains(t, start(), "⚠️", "everybody can join")
	levels, ok := roomState(t, alice, roomID, "m.room.power_levels", "")
	require.True(t, ok)
	require.True(t, levels.Get(`events.org\.matrix\.msc3401\.call\.member`).Exists())

	scenario, err := json.Marshal(map[string]any{
		"mattermostURL": h.Mattermost.URL,
		"teamName":      h.Team.Name,
		"channelName":   channel.Name,
		"homeserverURL": homeserverURL,
		"elementURL":    startElement(t, ctx, h.Deployment.Network(), homeserverURL, HSName),
		"roomID":        roomID,
		"carol":         map[string]string{"username": carol.Username, "password": carolPassword, "displayName": "Carol Jones"},
		"alice":         map[string]string{"userID": alice.UserID, "token": alice.AccessToken, "deviceID": alice.DeviceID, "name": "user-1-alice"},
	})
	require.NoError(t, err)

	scriptDir, err := filepath.Abs("walkthrough")
	require.NoError(t, err)
	outDir := filepath.Join(envOr("UI_OUT_DIR", filepath.Join(scriptDir, "..", "..", "docs", "walkthrough-debug", "ui")), "call")
	require.NoError(t, os.MkdirAll(outDir, 0o755))
	cmd := exec.Command("node", filepath.Join(scriptDir, "element-call.mjs"))
	cmd.Dir = scriptDir
	cmd.Env = append(os.Environ(), "CALL_SCENARIO="+string(scenario), "UI_OUT_DIR="+outDir)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	runErr := cmd.Run()

	raw, err := os.ReadFile(filepath.Join(outDir, "results.json"))
	require.NoError(t, err, "the script writes results.json")
	var results []struct {
		Name    string `json:"name"`
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(raw, &results))
	for _, r := range results {
		t.Run(r.Name, func(t *testing.T) { assert.True(t, r.OK, r.Message) })
	}
	require.NoError(t, runErr, "the browser script failed")

	t.Run("the announcement in Matrix says the call ended", func(t *testing.T) {
		WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool {
			return containsFold(ev.Get(`content.m\.new_content.body`).Str, "Call ended") && ev.Get("sender").Str == h.GhostUserID(carol.Id)
		})
	})
	capabilities.Verify(t, "calls.join", true)
}
