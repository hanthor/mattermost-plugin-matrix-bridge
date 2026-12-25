package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestChangesLeaveInTheOrderTheyWereMade(t *testing.T) {
	p := &Plugin{}
	released := make(chan string, 10)
	now := time.Now().UnixMilli()
	for _, n := range []int64{2, 1, 4, 3} {
		entry := outboxEntry{Op: outboxOpPost, ChannelID: "c", Post: &model.Post{Id: fmt.Sprint(n), CreateAt: now - 100 + n}}
		job := outboxJob{key: p.nextOutboxKey(madeAt(entry, now), "x"), entry: entry}
		p.outbox.order.hold(job, func(j outboxJob) { released <- j.entry.Post.Id })
	}
	for _, want := range []string{"1", "2", "3", "4"} {
		select {
		case got := <-released:
			require.Equal(t, want, got)
		case <-time.After(5 * time.Second):
			t.Fatal("a change was never released")
		}
	}
}

func TestMadeAtIgnoresOddTimes(t *testing.T) {
	const now = int64(1_000_000_000)
	post := func(created, updated int64) outboxEntry {
		return outboxEntry{Op: outboxOpPost, Post: &model.Post{CreateAt: created, UpdateAt: updated}}
	}
	assert.Equal(t, now-50, madeAt(post(now-50, 0), now))
	assert.Equal(t, now-10, madeAt(post(now-5000, now-10), now), "an edit counts from when it was made")
	assert.Equal(t, now, madeAt(post(5, 5), now), "imported from long ago")
	assert.Equal(t, now, madeAt(post(now+5000, 0), now), "from the future")
	assert.Equal(t, now, madeAt(outboxEntry{Op: outboxOpDelete, Post: &model.Post{CreateAt: now - 50}}, now))
}

func TestAnEditMadeWhileSendingIsNotUndone(t *testing.T) {
	api := &plugintest.API{}
	b := &MattermostToMatrixBridge{BridgeUtils: &BridgeUtils{API: api}}
	api.On("GetPost", "p").Return(&model.Post{Id: "p", Message: "edited"}, nil)
	api.On("UpdatePost", mock.MatchedBy(func(p *model.Post) bool {
		return p.Message == "edited" && p.GetProp("key") == "$event"
	})).Return(&model.Post{Id: "p"}, nil).Once()

	_, appErr := b.recordSentEvent(&model.Post{Id: "p", Message: "first"}, "key", "$event")
	require.Nil(t, appErr)
	api.AssertExpectations(t)

	stale := &model.Post{Id: "p", Message: "edited", EditAt: 5}
	assert.Equal(t, "$event", b.sentEventID(stale, "key"), "an edit without the event ID still finds the message")
}

func TestAnEditSavedJustBeforeOursIsPutBack(t *testing.T) {
	api := &plugintest.API{}
	b := &MattermostToMatrixBridge{BridgeUtils: &BridgeUtils{API: api}, postTracker: NewPostTracker(10)}
	stored := &model.Post{Id: "p", Message: "frist", UpdateAt: 100}
	edit := &model.Post{Id: "p", Message: "first", UpdateAt: 105, EditAt: 105}
	clock := int64(110)
	api.On("GetPost", "p").Return(func(string) *model.Post { return stored.Clone() }, nil)
	api.On("UpdatePost", mock.Anything).Return(func(p *model.Post) *model.Post {
		stored = p.Clone()
		stored.UpdateAt = clock
		clock += 10
		return stored.Clone()
	}, nil)

	// The bridge read the post at 100 and saved it at 110; the edit came at 105.
	_, appErr := b.recordSentEvent(&model.Post{Id: "p", Message: "frist"}, "key", "$event")
	require.Nil(t, appErr)
	require.Equal(t, "frist", stored.Message)
	b.repairRacedEdit(edit, "key")
	assert.Equal(t, "first", stored.Message)
	assert.Equal(t, "$event", stored.GetProp("key"))

	// An edit the bridge had already read, or a newer one, is left alone.
	stored.Message, stored.UpdateAt = "newest", 200
	stored.SetProps(model.StringInterface{"key": "$event"})
	b.repairRacedEdit(edit, "key")
	b.repairRacedEdit(&model.Post{Id: "p", Message: "x", UpdateAt: 199}, "key")
	assert.Equal(t, "newest", stored.Message)

	// The author's save came last and dropped the event ID.
	stored = &model.Post{Id: "p", Message: "first", UpdateAt: 300}
	b.repairRacedEdit(stored.Clone(), "key")
	assert.Equal(t, "first", stored.Message)
	assert.Equal(t, "$event", stored.GetProp("key"))
}
