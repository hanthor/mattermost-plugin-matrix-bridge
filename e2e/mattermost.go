package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	defaultMattermostImage = "mattermost/mattermost-enterprise-edition:12.1.0"
	defaultPostgresImage   = "postgres:16-alpine"

	adminUsername = "admin"
	adminPassword = "E2e-Admin-Password-1!"
	adminEmail    = "admin@example.com"
)

// MattermostOptions controls how the Mattermost container is started.
type MattermostOptions struct {
	// Network is the Docker network to attach to (the Complement network).
	Network string
	// Alias is the DNS alias other containers use to reach Mattermost.
	Alias string
	// Env adds or overrides server settings (MM_... environment variables).
	Env map[string]string
}

// MattermostServer is a running Mattermost container.
type MattermostServer struct {
	// URL is the base URL reachable from the test host.
	URL string
	// InternalURL is the base URL reachable from other containers.
	InternalURL string

	pg testcontainers.Container
	mm testcontainers.Container
}

// ExecSQL runs a statement against Mattermost's database, for set-up the API
// does not allow (such as backdating posts).
func (m *MattermostServer) ExecSQL(t *testing.T, statement string) {
	t.Helper()
	code, out, err := m.pg.Exec(context.Background(), []string{"psql", "-U", "mmuser", "-d", "mattermost", "-v", "ON_ERROR_STOP=1", "-c", statement})
	require.NoError(t, err, "run SQL")
	data, _ := io.ReadAll(out)
	require.Zero(t, code, "SQL failed: %s", data)
}

// QuerySQL runs a query and returns its single value, for reading what the
// plugin stored in the key-value table.
func (m *MattermostServer) QuerySQL(t *testing.T, query string) string {
	t.Helper()
	code, out, err := m.pg.Exec(context.Background(), []string{"psql", "-U", "mmuser", "-d", "mattermost", "-v", "ON_ERROR_STOP=1", "-t", "-A", "-c", query}, tcexec.Multiplexed())
	require.NoError(t, err, "run SQL")
	data, _ := io.ReadAll(out)
	require.Zero(t, code, "SQL failed: %s", data)
	return strings.TrimSpace(string(data))
}

// BridgeConfig is the plugin configuration applied after installation.
type BridgeConfig struct {
	MatrixServerURL    string
	MatrixServerDomain string
	ASToken            string
	HSToken            string
	// MirrorMode enables mirror mode; AdminToken is a Matrix admin token for
	// /matrix claim.
	MirrorMode bool
	AdminToken string
	// CallsMode and ElementCallURL configure call bridging.
	CallsMode      string
	ElementCallURL string
	// Encryption turns on bridging of end-to-end encrypted rooms.
	Encryption bool
	// DirectMessages allows opt-in bridging of direct and group messages.
	DirectMessages bool
	// EncryptDirectRooms makes the rooms created for them start encrypted.
	EncryptDirectRooms bool
	// EncryptionKeyBackup backs the bridge's room keys up to the homeserver.
	EncryptionKeyBackup bool
	// MASURL is the Matrix Authentication Service address; the SSO token
	// route is only served when it is set.
	MASURL string
	// MASAdminID, MASAdminSecret and MASProviderID let the bridge make accounts
	// in MAS and tell it who owns them.
	MASAdminID, MASAdminSecret, MASProviderID string
}

// StartMattermost starts Postgres and Mattermost on the given network.
//
// The Enterprise image runs unlicensed (Team Edition feature set) unless
// E2E_MM_LICENSE provides a license, which additionally enables Shared
// Channels.
func StartMattermost(t *testing.T, ctx context.Context, opts MattermostOptions) *MattermostServer {
	t.Helper()

	pgImage := envOr("E2E_POSTGRES_IMAGE", defaultPostgresImage)
	mmImage := envOr("E2E_MATTERMOST_IMAGE", defaultMattermostImage)
	dbAlias := opts.Alias + "-db"

	pg, err := testcontainers.Run(ctx, pgImage,
		testcontainers.WithEnv(map[string]string{
			"POSTGRES_USER":     "mmuser",
			"POSTGRES_PASSWORD": "mmpass",
			"POSTGRES_DB":       "mattermost",
		}),
		network.WithNetworkName([]string{dbAlias}, opts.Network),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(2*time.Minute),
		),
	)
	require.NoError(t, err, "start postgres")
	t.Cleanup(func() { _ = pg.Terminate(context.Background()) })

	env := map[string]string{
		"MM_SQLSETTINGS_DRIVERNAME": "postgres",
		"MM_SQLSETTINGS_DATASOURCE": fmt.Sprintf("postgres://mmuser:mmpass@%s:5432/mattermost?sslmode=disable&connect_timeout=10", dbAlias),
		// Plugins need a site URL; this is the in-network address Synapse uses too.
		"MM_SERVICESETTINGS_SITEURL":                    fmt.Sprintf("http://%s:8065", opts.Alias),
		"MM_SERVICESETTINGS_LISTENADDRESS":              ":8065",
		"MM_SERVICESETTINGS_ENABLELOCALMODE":            "false",
		"MM_SERVICESETTINGS_ENABLEDEVELOPER":            "true",
		"MM_SERVICESETTINGS_ENABLETESTING":              "true",
		"MM_SERVICESETTINGS_ENABLEUSERACCESSTOKENS":     "true",
		"MM_SERVICESETTINGS_ENABLEBOTACCOUNTCREATION":   "true",
		"MM_SERVICESETTINGS_ALLOWCORSFROM":              "*",
		"MM_SERVICESETTINGS_ENABLEONBOARDINGFLOW":       "false",
		"MM_TEAMSETTINGS_ENABLEOPENSERVER":              "true",
		"MM_TEAMSETTINGS_MAXUSERSPERTEAM":               "1000",
		"MM_PLUGINSETTINGS_ENABLE":                      "true",
		"MM_PLUGINSETTINGS_ENABLEUPLOADS":               "true",
		"MM_PLUGINSETTINGS_AUTOMATICPREPACKAGEDPLUGINS": "false",
		"MM_LOGSETTINGS_CONSOLELEVEL":                   "INFO",
		"MM_LOGSETTINGS_ENABLEFILE":                     "false",
		"MM_EMAILSETTINGS_REQUIREEMAILVERIFICATION":     "false",
		"MM_FILESETTINGS_ENABLEFILEATTACHMENTS":         "true",
	}
	if license := os.Getenv("E2E_MM_LICENSE"); license != "" {
		env["MM_LICENSE"] = license
		env["MM_CONNECTEDWORKSPACESSETTINGS_ENABLESHAREDCHANNELS"] = "true"
		env["MM_CONNECTEDWORKSPACESSETTINGS_ENABLEREMOTECLUSTERSERVICE"] = "true"
	}

	for k, v := range opts.Env {
		env[k] = v
	}

	mm, err := testcontainers.Run(ctx, mmImage,
		testcontainers.WithEnv(env),
		testcontainers.WithExposedPorts("8065/tcp"),
		network.WithNetworkName([]string{opts.Alias}, opts.Network),
		testcontainers.WithWaitStrategy(
			wait.ForHTTP("/api/v4/system/ping").WithPort("8065/tcp").WithStartupTimeout(4*time.Minute),
		),
	)
	require.NoError(t, err, "start mattermost")
	t.Cleanup(func() {
		if t.Failed() {
			dumpContainerLogs(t, mm, "mattermost")
		}
		_ = mm.Terminate(context.Background())
	})

	host, err := mm.Host(ctx)
	require.NoError(t, err)
	port, err := mm.MappedPort(ctx, "8065/tcp")
	require.NoError(t, err)

	return &MattermostServer{
		URL:         fmt.Sprintf("http://%s:%s", host, port.Port()),
		InternalURL: fmt.Sprintf("http://%s:8065", opts.Alias),
		pg:          pg,
		mm:          mm,
	}
}

// CreateAdmin creates the first user, who becomes system administrator, and
// returns a logged-in client.
func (m *MattermostServer) CreateAdmin(t *testing.T, ctx context.Context) (*model.Client4, *model.User) {
	t.Helper()
	cl := model.NewAPIv4Client(m.URL)
	user, _, err := cl.CreateUser(ctx, &model.User{
		Username: adminUsername,
		Email:    adminEmail,
		Password: adminPassword,
	})
	require.NoError(t, err, "create admin user")
	_, _, err = cl.Login(ctx, adminUsername, adminPassword)
	require.NoError(t, err, "login as admin")
	return cl, user
}

// CreateTeam creates an open team.
func (m *MattermostServer) CreateTeam(t *testing.T, ctx context.Context, admin *model.Client4, name string) *model.Team {
	t.Helper()
	team, _, err := admin.CreateTeam(ctx, &model.Team{
		Name:        name,
		DisplayName: "E2E",
		Type:        model.TeamOpen,
	})
	require.NoError(t, err, "create team")
	return team
}

// InstallBridge uploads the plugin bundle, configures and enables it.
func (m *MattermostServer) InstallBridge(t *testing.T, ctx context.Context, admin *model.Client4, cfg BridgeConfig) {
	t.Helper()

	bundle := findPluginBundle(t)
	f, err := os.Open(bundle)
	require.NoError(t, err, "open plugin bundle %s", bundle)
	defer func() { _ = f.Close() }()

	manifest, _, err := admin.UploadPluginForced(ctx, f)
	require.NoError(t, err, "upload plugin %s", bundle)
	require.Equal(t, PluginID, manifest.Id)

	patch := &model.Config{}
	// Off, but not through the environment, which a test could not change.
	patch.EmailSettings.SendEmailNotifications = model.NewPointer(false)
	patch.LogSettings.ConsoleLevel = model.NewPointer("DEBUG")
	patch.LogSettings.FileLevel = model.NewPointer("DEBUG")
	patch.PluginSettings.Plugins = map[string]map[string]any{PluginID: cfg.settings()}
	_, _, err = admin.PatchConfig(ctx, patch)
	require.NoError(t, err, "configure plugin")

	_, err = admin.EnablePlugin(ctx, PluginID)
	require.NoError(t, err, "enable plugin")
}

// InstallPrepackaged installs and enables a plugin that ships inside the
// Mattermost image, so tests run the version that goes with that server.
func (m *MattermostServer) InstallPrepackaged(t *testing.T, admin *model.Client4, pluginID, namePart string) {
	t.Helper()
	ctx := context.Background()
	inspect, err := m.mm.Inspect(ctx)
	require.NoError(t, err)
	dir := t.TempDir()
	// The image may have no shell, so copy the directory out of the container.
	out, err := exec.Command("docker", "cp", inspect.ID+":/mattermost/prepackaged_plugins/.", dir).CombinedOutput()
	require.NoError(t, err, "copy the prepackaged plugins: %s", out)
	bundles, err := filepath.Glob(filepath.Join(dir, "*"+namePart+"*.tar.gz"))
	require.NoError(t, err)
	if len(bundles) == 0 {
		t.Skipf("this Mattermost image does not ship %s", pluginID)
	}
	f, err := os.Open(bundles[0])
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	manifest, _, err := admin.UploadPluginForced(ctx, f)
	require.NoError(t, err, "upload %s", bundles[0])
	require.Equal(t, pluginID, manifest.Id)
	_, err = admin.EnablePlugin(ctx, pluginID)
	require.NoError(t, err, "enable %s", pluginID)
	t.Logf("running %s %s", manifest.Id, manifest.Version)
}

// settings is the plugin's configuration as Mattermost stores it.
func (cfg BridgeConfig) settings() map[string]any {
	settings := map[string]any{
		"matrix_server_url":      cfg.MatrixServerURL,
		"matrix_server_domain":   cfg.MatrixServerDomain,
		"matrix_as_token":        cfg.ASToken,
		"matrix_hs_token":        cfg.HSToken,
		"enable_sync":            true,
		"enable_encryption":      cfg.Encryption,
		"enable_direct_messages": cfg.DirectMessages,
		"encrypt_direct_rooms":   cfg.EncryptDirectRooms,
		"encryption_key_backup":  cfg.EncryptionKeyBackup,
		"rate_limiting_mode":     "disabled",
		"enable_mirror_mode":     cfg.MirrorMode,
		"matrix_admin_token":     cfg.AdminToken,
		"sync_user_profiles":     true,
		"calls_mode":             cfg.CallsMode,
		"element_call_url":       cfg.ElementCallURL,
	}
	if cfg.MASURL != "" {
		settings["mas_url"] = cfg.MASURL
		settings["mas_admin_client_id"] = cfg.MASAdminID
		settings["mas_admin_client_secret"] = cfg.MASAdminSecret
		settings["mas_upstream_provider_id"] = cfg.MASProviderID
	}
	return settings
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func dumpContainerLogs(t *testing.T, c testcontainers.Container, name string) {
	t.Helper()
	ctx := context.Background()

	// Prefer the server's own log file, filtered to the plugin, because the
	// docker log stream is not reliably complete at this point.
	if code, out, err := c.Exec(ctx, []string{"sh", "-c", "grep -F '" + PluginID + "' /mattermost/logs/mattermost.log | tail -n 400"}); err == nil && code == 0 {
		data, _ := io.ReadAll(out)
		if len(data) > 0 {
			t.Logf("=== %s plugin logs (from log file) ===\n%s", name, string(data))
			return
		}
	}

	reader, err := c.Logs(ctx)
	if err != nil {
		return
	}
	defer func() { _ = reader.Close() }()
	all, _ := io.ReadAll(reader)
	var pluginLines []string
	for _, line := range strings.Split(string(all), "\n") {
		if strings.Contains(line, PluginID) {
			pluginLines = append(pluginLines, line)
		}
	}
	if len(pluginLines) > 400 {
		pluginLines = pluginLines[len(pluginLines)-400:]
	}
	t.Logf("=== %s plugin logs (last %d lines) ===\n%s", name, len(pluginLines), strings.Join(pluginLines, "\n"))
}

// Reactions reads a post's reactions from the database. Do not poll
// GetReactions for a reaction that is about to arrive: Mattermost caches the
// list, and a read at the moment of the save can leave "none" in the cache
// although the reaction is stored (seen on 12.1.0 without the bridge, in about
// one of a hundred tries).
func (m *MattermostServer) Reactions(t *testing.T, postID string) ([]*model.Reaction, error) {
	t.Helper()
	raw := m.QuerySQL(t, "SELECT coalesce(json_agg(json_build_object('user_id', userid, 'emoji_name', emojiname)), '[]')::jsonb FROM reactions WHERE coalesce(deleteat, 0) = 0 AND postid = '"+postID+"'")
	var reactions []*model.Reaction
	err := json.Unmarshal([]byte(raw), &reactions)
	return reactions, err
}
