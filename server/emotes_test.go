package main

import (
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
)

func TestEmotes(t *testing.T) {
	post := &model.Post{}
	setEmote(post, "waves")
	assert.Equal(t, model.PostTypeMe, post.Type)
	assert.Equal(t, "*waves*", post.Message)
	assert.Equal(t, "waves", post.GetProp("message"))
	assert.Equal(t, "m.emote", matrixMsgType(post))
	assert.Equal(t, "waves", postMessageText(post))

	// An edited action may have lost its asterisks.
	assert.Equal(t, "waves twice", postMessageText(&model.Post{Type: model.PostTypeMe, Message: "waves twice"}))
	// Only actions lose them.
	italic := &model.Post{Message: "*waves*"}
	assert.Equal(t, "m.text", matrixMsgType(italic))
	assert.Equal(t, "*waves*", postMessageText(italic))

	assert.True(t, isMatrixEmote(map[string]any{"msgtype": "m.emote"}))
	assert.False(t, isMatrixEmote(map[string]any{"msgtype": "m.text"}))
	assert.False(t, isMatrixEmote(nil))
}

func TestMatrixTablesAndStrikethroughBecomeMarkdown(t *testing.T) {
	logger := &testLogger{t: t}
	assert.Equal(t, "a ~~struck~~ word", convertHTMLToMarkdown(logger, "a <del>struck</del> word"))
	table := convertHTMLToMarkdown(logger, "<table><thead><tr><th>City</th><th>Rain</th></tr></thead><tbody><tr><td>Cork</td><td>Yes</td></tr></tbody></table>")
	assert.Regexp(t, `(?s)^\| City +\| Rain +\|\n\|-+\|-+\|\n\| Cork +\| Yes +\|$`, table)
}
