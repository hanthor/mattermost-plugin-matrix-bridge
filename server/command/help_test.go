package command

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHelpNamesEveryCommand(t *testing.T) {
	documented := map[string]bool{"help": true}
	for _, s := range helpSections {
		for _, e := range s.entries {
			documented[strings.Fields(e.usage)[0]] = true
		}
	}
	registered := map[string]bool{}
	for _, sub := range buildMatrixAutocompleteData().SubCommands {
		registered[sub.Trigger] = true
		assert.True(t, documented[sub.Trigger], "/matrix %s is missing from the help", sub.Trigger)
	}
	for name := range documented {
		assert.True(t, registered[name], "/matrix %s is in the help but not offered while typing", name)
	}
}

func TestHelpShowsPeopleWhatTheyCanUse(t *testing.T) {
	everyone, manager, admin := helpText(forEveryone), helpText(forChannelManagers), helpText(forSystemAdmins)
	assert.Contains(t, everyone, "/matrix link")
	assert.NotContains(t, everyone, "/matrix create")
	assert.Contains(t, manager, "/matrix create")
	assert.NotContains(t, manager, "/matrix doctor")
	assert.Contains(t, admin, "/matrix doctor")
}

func TestAMistypedCommandGetsASuggestion(t *testing.T) {
	assert.Contains(t, unknownSubcommand("stauts"), "`/matrix status`?")
	assert.Contains(t, unknownSubcommand("Craete"), "`/matrix create`?")
	nonsense := unknownSubcommand("weather")
	assert.NotContains(t, nonsense, "Did you mean")
	assert.Contains(t, nonsense, "/matrix help")
}
