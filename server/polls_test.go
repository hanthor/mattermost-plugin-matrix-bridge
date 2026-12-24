package main

import (
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/store/kvstore"
)

const pollRoom = "!room:example.com"

func pollContent(kind string, maxSelections float64) map[string]any {
	answer := func(id, text string) any { return map[string]any{"id": id, "org.matrix.msc1767.text": text} }
	return map[string]any{pollStartUnstable: map[string]any{
		"question": map[string]any{"org.matrix.msc1767.text": "Tabs or spaces?"}, "kind": "org.matrix.msc3381.poll." + kind,
		"max_selections": maxSelections, "answers": []any{answer("t", "Tabs"), answer("s", "Spaces"), answer("b", "Both")},
	}}
}

func voteEvent(sender string, ts int64, answers ...any) MatrixEvent {
	return MatrixEvent{Type: pollResponse, EventID: "$v" + sender, Sender: sender, RoomID: pollRoom, Timestamp: ts, Content: map[string]any{
		"m.relates_to": map[string]any{"rel_type": "m.reference", "event_id": "$poll"},
		pollResponse:   map[string]any{"answers": answers},
	}}
}

func endEvent(sender string) MatrixEvent {
	return MatrixEvent{Type: pollEnd, EventID: "$end", Sender: sender, RoomID: pollRoom, Timestamp: 99, Content: map[string]any{
		"m.relates_to": map[string]any{"rel_type": "m.reference", "event_id": "$poll"},
	}}
}

// pollFixture has one poll by @alice, posted in channel "ch".
func pollFixture(t *testing.T, content map[string]any) (*Plugin, *fakeSynapse, *plugintest.API, func() string) {
	t.Helper()
	hs := newFakeSynapse(t)
	remote := "remote"
	alice := &model.User{Id: "mm-alice", Username: "matrix:alice", RemoteId: &remote}
	p, api := newMirrorTestBridge(t, hs, &model.User{Id: "mm-ada", Username: "ada"}, alice)
	require.NoError(t, p.kvstore.Set(kvstore.BuildMatrixUserKey("@alice:example.com"), []byte("mm-alice")))
	require.NoError(t, p.kvstore.Set(kvstore.BuildChannelMappingKey("ch"), []byte(pollRoom)))
	api.On("GetProfileImage", mock.Anything).Return([]byte{}, nil).Maybe()
	api.On("GetChannel", "ch").Return(&model.Channel{Id: "ch"}, nil).Maybe()

	post := &model.Post{Id: "p1", ChannelId: "ch", Props: model.StringInterface{pollPostProp: true, p.historyEventKey(): "$poll"}}
	api.On("GetPost", "p1").Return(post, nil).Maybe()
	api.On("UpdatePost", mock.Anything).Return(post, nil).Maybe()

	st, ok := parsePoll(content)
	require.True(t, ok)
	st.EventID, st.PostID, st.Creator = "$poll", "p1", "@alice:example.com"
	require.NoError(t, p.savePoll(st))
	return p, hs, api, func() string { return post.Message }
}

func TestVotesFromMatrixAreCounted(t *testing.T) {
	p, _, _, text := pollFixture(t, pollContent("disclosed", 1))
	assert.Contains(t, text(), "react with the number")
	assert.NotContains(t, text(), " — ", "no tally before anyone voted")

	require.NoError(t, p.handlePollEvent(voteEvent("@bob:example.com", 10, "s"), "ch"))
	require.NoError(t, p.handlePollEvent(voteEvent("@eve:example.com", 10, "s", "t", "nonsense"), "ch"))
	assert.Contains(t, text(), "2. Spaces — 2 votes")
	assert.Contains(t, text(), "1. Tabs — 0 votes", "only one selection is allowed")

	// A changed vote replaces the earlier one, and one arriving late does not.
	require.NoError(t, p.handlePollEvent(voteEvent("@bob:example.com", 20, "t"), "ch"))
	require.NoError(t, p.handlePollEvent(voteEvent("@bob:example.com", 15, "b"), "ch"))
	assert.Contains(t, text(), "1. Tabs — 1 vote\n2. Spaces — 1 vote\n3. Both — 0 votes")
	assert.Contains(t, text(), "2 people voted")
}

func TestAnUndisclosedPollHidesItsResultsUntilItEnds(t *testing.T) {
	p, _, _, text := pollFixture(t, pollContent("undisclosed", 1))
	require.NoError(t, p.handlePollEvent(voteEvent("@bob:example.com", 10, "s"), "ch"))
	assert.NotContains(t, text(), "—")
	assert.Contains(t, text(), "Results are shown when the poll ends")

	require.NoError(t, p.handlePollEvent(endEvent("@bob:example.com"), "ch"))
	assert.NotContains(t, text(), "has ended", "only its author or a moderator ends a poll")
	require.NoError(t, p.handlePollEvent(endEvent("@alice:example.com"), "ch"))
	assert.Contains(t, text(), "2. Spaces — 1 vote 🏆")
	assert.Contains(t, text(), "The poll has ended. 1 person voted.")

	require.NoError(t, p.handlePollEvent(voteEvent("@eve:example.com", 100, "t"), "ch"))
	assert.Contains(t, text(), "1. Tabs — 0 votes", "votes after the end do not count")
}

func TestAModeratorCanEndAPoll(t *testing.T) {
	p, hs, _, text := pollFixture(t, pollContent("disclosed", 1))
	hs.levels = map[string]int{"@mod:example.com": 50}
	require.NoError(t, p.handlePollEvent(endEvent("@mod:example.com"), "ch"))
	assert.Contains(t, text(), "has ended")
}

func TestANumberReactionVotesInTheRoom(t *testing.T) {
	p, hs, api, text := pollFixture(t, pollContent("disclosed", 1))
	reactions := []*model.Reaction{}
	api.On("GetReactions", "p1").Return(func(string) []*model.Reaction { return reactions }, nil)
	react := func(emoji string, deleted int64) {
		r := &model.Reaction{UserId: "mm-ada", PostId: "p1", EmojiName: emoji, DeleteAt: deleted}
		require.NoError(t, p.runOutbound(outboxEntry{Op: outboxOpReaction, Reaction: r, ChannelID: "ch"}))
	}

	reactions = append(reactions, &model.Reaction{UserId: "mm-ada", EmojiName: "one", CreateAt: 1})
	react("one", 0)
	require.Len(t, hs.votes, 1)
	assert.Equal(t, "[t]", hs.votes[0].Body)
	assert.Equal(t, "@ada:example.com", hs.votes[0].UserID)
	assert.Equal(t, map[string]any{"rel_type": "m.reference", "event_id": "$poll"}, hs.votes[0].Content["m.relates_to"])
	assert.Contains(t, text(), "1. Tabs — 1 vote\n")

	// With one selection allowed, the latest number counts.
	reactions = append(reactions, &model.Reaction{UserId: "mm-ada", EmojiName: "two", CreateAt: 2})
	react("two", 0)
	assert.Equal(t, "[s]", hs.votes[1].Body)

	reactions = nil
	react("two", 5)
	assert.Equal(t, "[]", hs.votes[2].Body, "no numbers left takes the vote back")
	react("one", 5)
	assert.Len(t, hs.votes, 3, "nothing changed, nothing sent")
	assert.Empty(t, hs.reactions, "votes are not also sent as reactions")

	// Anything that is not an option is an ordinary reaction.
	react("nine", 0)
	react("tada", 0)
	assert.Len(t, hs.votes, 3)
	assert.Len(t, hs.reactions, 2)
}

func TestSeveralAnswersCanBeChosenWhenThePollAllowsIt(t *testing.T) {
	p, hs, api, _ := pollFixture(t, pollContent("disclosed", 2))
	api.On("GetReactions", "p1").Return([]*model.Reaction{
		{UserId: "mm-ada", EmojiName: "one", CreateAt: 1}, {UserId: "mm-ada", EmojiName: "three", CreateAt: 2},
		{UserId: "someone-else", EmojiName: "two", CreateAt: 3},
	}, nil)
	voted, err := p.votePoll(&model.Reaction{UserId: "mm-ada", PostId: "p1", EmojiName: "three"}, "ch")
	require.NoError(t, err)
	assert.True(t, voted)
	assert.Equal(t, "[t b]", hs.votes[0].Body)
}
