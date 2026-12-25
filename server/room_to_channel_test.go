package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/command"
)

func TestChannelNamesComeFromRoomNames(t *testing.T) {
	assert.Equal(t, "born-in-matrix", command.ChannelNameFor("Born in Matrix!", "!abc:hs"))
	assert.Equal(t, "matrix-abc", command.ChannelNameFor("", "!abc:hs"))
	assert.Equal(t, "matrix-abc", command.ChannelNameFor("???", "!abc:hs"))
	long := command.ChannelNameFor("a very long room name that goes on and on and on and on and on and on", "!x:hs")
	assert.LessOrEqual(t, len(long), 56)
	assert.GreaterOrEqual(t, len(command.ChannelNameFor("a", "!x:hs")), 2)
}
