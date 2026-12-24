package command

import (
	"strings"

	"github.com/mattermost/mattermost/server/public/model"
)

// Who may run a command. The help shows people only what they can use.
const (
	forEveryone = iota
	forChannelManagers
	forSystemAdmins
)

type helpEntry struct {
	usage string // after "/matrix "
	text  string
}

type helpSection struct {
	title   string
	who     int
	entries []helpEntry
}

// helpSections is every subcommand, grouped by what someone wants to do. A test
// keeps it complete against the autocomplete list.
var helpSections = []helpSection{
	{"You and your messages", forEveryone, []helpEntry{
		{"link", "Use your own Matrix account: your messages there and here come from one person"},
		{"unlink", "Undo that"},
		{"dm on", "Allow private conversations with people on Matrix (`off`, `status`)"},
		{"dm @name:server.example", "Start a private conversation with someone on Matrix"},
		{"claim", "Take over the Matrix account made for you (mirror mode)"},
	}},
	{"This channel", forEveryone, []helpEntry{
		{"call [title]", "Start a call people on both sides can join"},
		{"status", "Is the bridge working, and is this channel encrypted?"},
		{"list", "Which channels are bridged to which rooms"},
		{"test", "Check the connection to Matrix"},
	}},
	{"Bridge this channel", forChannelManagers, []helpEntry{
		{"create [room name]", "Make a Matrix room for this channel"},
		{"map #room:server.example", "Connect this channel to a room that exists"},
		{"join #room:server.example create_channel=true", "Bring a Matrix room here as a new channel"},
		{"invite @name:server.example", "Invite someone on Matrix to this channel's room"},
		{"repair", "Make the room's members match the channel's"},
		{"unmap", "Stop bridging this channel"},
	}},
	{"Administration", forSystemAdmins, []helpEntry{
		{"doctor", "Check the whole setup and say what to fix. Start here when something is wrong"},
		{"retry", "Send changes again that could not be delivered"},
		{"history [confirm]", "Copy this channel's past messages to its room (`from-matrix` for the other way)"},
		{"backfill all", "Bring existing teams, channels and people to Matrix"},
		{"map_user @user @name:server.example", "Connect someone's accounts for them"},
		{"welcome [confirm]", "Tell people about their Matrix account"},
		{"erase username [confirm]", "Remove a person from the Matrix side"},
		{"migrate-team report", "Move a team to Matrix step by step"},
		{"migrate", "Rebuild the bridge's room mappings"},
		{"encryption-verify [confirm]", "Verify the bridge's encryption device"},
		{"encryption-backup-key", "Show the key of the encryption backup"},
		{"metrics", "Show the bridge's counters"},
	}},
}

// executeHelp lists the commands the person can use here.
func (c *Handler) executeHelp(args *model.CommandArgs) *model.CommandResponse {
	level := forEveryone
	switch {
	case c.isSystemAdmin(args.UserId):
		level = forSystemAdmins
	case c.canManageChannel(args.UserId, args.ChannelId):
		level = forChannelManagers
	}
	return &model.CommandResponse{ResponseType: model.CommandResponseTypeEphemeral, Text: helpText(level)}
}

func helpText(level int) string {
	var sb strings.Builder
	sb.WriteString("#### Matrix bridge\nMessages in bridged channels appear in Matrix, and the other way round. Nothing special is needed to take part.")
	for _, s := range helpSections {
		if s.who > level {
			continue
		}
		sb.WriteString("\n\n**" + s.title + "**")
		for _, e := range s.entries {
			sb.WriteString("\n- `/matrix " + e.usage + "`: " + e.text)
		}
	}
	return sb.String()
}

// unknownSubcommand answers a mistyped command, with the closest real one.
func unknownSubcommand(typed string) string {
	best, distance := "", 3 // more than two typos is a different word
	for _, sub := range buildMatrixAutocompleteData().SubCommands {
		if d := editDistance(strings.ToLower(typed), sub.Trigger); d < distance {
			best, distance = sub.Trigger, d
		}
	}
	text := "There is no `/matrix " + strings.ReplaceAll(typed, "`", "") + "` command."
	if best != "" {
		text += " Did you mean `/matrix " + best + "`?"
	}
	return text + " `/matrix help` lists them all."
}

// editDistance is the Levenshtein distance of two short words.
func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		diagonal := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			diagonal, row[j] = row[j], min(row[j]+1, row[j-1]+1, diagonal+cost)
		}
	}
	return row[len(b)]
}

func (c *Handler) isSystemAdmin(userID string) bool {
	return c.pluginAPI.HasPermissionTo(userID, model.PermissionManageSystem)
}

func (c *Handler) canManageChannel(userID, channelID string) bool {
	return c.pluginAPI.HasPermissionToChannel(userID, channelID, model.PermissionManagePublicChannelProperties) ||
		c.pluginAPI.HasPermissionToChannel(userID, channelID, model.PermissionManagePrivateChannelProperties)
}
