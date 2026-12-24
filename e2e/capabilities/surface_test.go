package capabilities

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The capability matrix says which features exist. These tests look at it from
// the other end: everything a person can type or an administrator can set must
// be used by an end-to-end test, or be listed below with the reason.

var settingsWithoutE2E = map[string]string{
	"bridge_status":         "a panel in the System Console, not a value",
	"registration_download": "a button in the System Console, not a value",
	"homeserver_config":     "a help text in the System Console, not a value",
}

func e2eSource(t *testing.T) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "*.go"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	var all strings.Builder
	for _, f := range files {
		data, err := os.ReadFile(f)
		require.NoError(t, err)
		all.Write(data)
	}
	return all.String()
}

func read(t *testing.T, parts ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, parts...)...))
	require.NoError(t, err)
	return string(data)
}

func TestEverySettingIsUsedByAnE2ETest(t *testing.T) {
	var manifest struct {
		SettingsSchema struct {
			Settings []struct{ Key string }
		} `json:"settings_schema"`
	}
	require.NoError(t, json.Unmarshal([]byte(read(t, "plugin.json")), &manifest))
	require.NotEmpty(t, manifest.SettingsSchema.Settings)
	source := e2eSource(t)
	var missing []string
	for _, s := range manifest.SettingsSchema.Settings {
		if settingsWithoutE2E[s.Key] == "" && !strings.Contains(source, `"`+s.Key+`"`) {
			missing = append(missing, s.Key)
		}
	}
	assert.Empty(t, missing, "settings no end-to-end test sets")
}

func TestEveryCommandIsUsedByAnE2ETest(t *testing.T) {
	source := e2eSource(t)
	for _, tc := range []struct {
		prefix, pattern string
		files           [][]string
	}{
		{"/matrix", `matrixData\.AddCommand\(model\.NewAutocompleteData\("([a-z_-]+)"|Cmd := model\.NewAutocompleteData\("([a-z_-]+)"|invite := model\.NewAutocompleteData\("([a-z_-]+)"`, [][]string{{"server", "command", "command.go"}}},
		{"!mattermost", `(?m)^\tcase (".*"):$`, [][]string{{"server", "bot_commands.go"}, {"server", "bot_rooms.go"}}},
	} {
		names := map[string]bool{}
		for _, f := range tc.files {
			for _, m := range regexp.MustCompile(tc.pattern).FindAllStringSubmatch(read(t, f...), -1) {
				for _, name := range strings.Split(strings.Join(m[1:], ""), ",") {
					names[strings.Trim(name, ` "`)] = true
				}
			}
		}
		require.Greater(t, len(names), 8, "the %s commands were not found; did the source move?", tc.prefix)
		var missing []string
		for name := range names {
			if !regexp.MustCompile(regexp.QuoteMeta(tc.prefix+" "+name) + `[^a-z_-]`).MatchString(source) {
				missing = append(missing, name)
			}
		}
		sort.Strings(missing)
		assert.Empty(t, missing, "%s commands no end-to-end test runs", tc.prefix)
	}
}
