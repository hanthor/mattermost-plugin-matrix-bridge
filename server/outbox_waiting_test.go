package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func numberedPosts(n int) ([]*model.Post, []string) {
	var posts []*model.Post
	var texts []string
	for i := range n {
		text := fmt.Sprintf("message %03d", i)
		posts = append(posts, oldPost(fmt.Sprintf("p%03d", i), "mm-ada", text, 0))
		texts = append(texts, text)
	}
	return posts, texts
}

func sentTexts(hs *fakeSynapse) []string {
	var out []string
	for _, m := range hs.messages() {
		out = append(out, m.Body)
	}
	return out
}

// dueNow makes every waiting change due, as if its delay had passed.
func dueNow(p *Plugin) {
	w := &p.outbox.waiting
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, line := range w.lines {
		for _, change := range line.changes {
			change.nextAt = 0
		}
	}
}

func waitingCount(p *Plugin) int { return len(p.outbox.waiting.keys()) }

func TestChangesKeepTheirOrderThroughAnOutage(t *testing.T) {
	posts, want := numberedPosts(130) // more than two batches
	p, hs := outboxFixture(t, posts...)
	hs.setUnreachable(true)

	p.sendOutbound(outboxOpPost, posts[0], nil, historyChannel)
	require.Eventually(t, func() bool { return waitingCount(p) == 1 }, 20*time.Second, 10*time.Millisecond)
	for _, post := range posts[1:100] {
		p.sendOutbound(outboxOpPost, post, nil, historyChannel)
	}
	require.Eventually(t, func() bool { return waitingCount(p) == 100 }, 5*time.Second, 10*time.Millisecond, "newer messages wait without being tried")

	// A look while the homeserver is still away changes nothing.
	p.drainOutbox(false)
	assert.Empty(t, hs.messages())

	// It is back, and people write on before the bridge has caught up.
	hs.setUnreachable(false)
	for _, post := range posts[100:115] {
		p.sendOutbound(outboxOpPost, post, nil, historyChannel)
	}
	require.Eventually(t, func() bool { return waitingCount(p) == 115 }, 5*time.Second, 10*time.Millisecond)
	p.drainOutbox(false)
	for _, post := range posts[115:] {
		p.sendOutbound(outboxOpPost, post, nil, historyChannel)
	}
	require.Eventually(t, func() bool {
		p.drainOutbox(false)
		return len(hs.messages()) >= len(want) && p.OutboundPending() == 0
	}, 20*time.Second, 50*time.Millisecond)
	assert.Equal(t, want, sentTexts(hs))
	assert.Zero(t, waitingCount(p))
}

func TestWaitingChangesKeepTheirOrderThroughARestart(t *testing.T) {
	posts, want := numberedPosts(20)
	p, hs := outboxFixture(t, posts...)
	p.outbox.waiting.setLoading(true) // the journal has not been read yet
	start := time.Now().UnixMilli() - 1000
	for _, i := range []int{3, 1, 0, 2} {
		entry := outboxEntry{Op: outboxOpPost, Post: posts[i], ChannelID: historyChannel, Created: time.Now().Unix(), Attempts: 1, NextAt: time.Now().Unix() + int64(100-i)}
		require.NoError(t, p.journalOutbound(p.nextOutboxKey(start+int64(i), posts[i].Id), entry))
	}
	for _, post := range posts[4:] {
		p.sendOutbound(outboxOpPost, post, nil, historyChannel)
	}
	require.Eventually(t, func() bool { return waitingCount(p) == 16 }, 5*time.Second, 10*time.Millisecond)

	p.drainOutbox(true)

	require.Eventually(t, func() bool { return p.OutboundPending() == 0 }, 10*time.Second, 10*time.Millisecond)
	assert.Equal(t, want, sentTexts(hs))
}

func TestARefusedMessageDoesNotHoldUpItsChannel(t *testing.T) {
	posts, _ := numberedPosts(3)
	p, hs := outboxFixture(t, posts...)
	hs.refused = map[string]bool{"message 000": true}

	for _, post := range posts {
		p.sendOutbound(outboxOpPost, post, nil, historyChannel)
	}

	require.Eventually(t, func() bool { return len(hs.messages()) == 2 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, []string{"message 001", "message 002"}, sentTexts(hs))
	assert.Zero(t, waitingCount(p))
	assert.Equal(t, 1, p.OutboundPending(), "it is tried again on its own")
}

func TestAMessageTheHomeserverKeepsFailingOnHoldsUpItsChannelOnlyForAWhile(t *testing.T) {
	posts, _ := numberedPosts(2)
	p, hs := outboxFixture(t, posts...)
	p.eventQueue.MaxAttempts = 1
	hs.setDown(true) // up, but fails on every message
	p.sendOutbound(outboxOpPost, posts[0], nil, historyChannel)
	require.Eventually(t, func() bool { return waitingCount(p) == 1 }, 10*time.Second, 10*time.Millisecond)
	p.sendOutbound(outboxOpPost, posts[1], nil, historyChannel)
	require.Eventually(t, func() bool { return waitingCount(p) == 2 }, 5*time.Second, 10*time.Millisecond)

	p.drainOutbox(false)
	assert.Empty(t, p.outbox.waiting.next(historyChannel, 10), "the second waits for the first, which is not due")

	require.Eventually(t, func() bool {
		dueNow(p)
		p.drainOutbox(false)
		return waitingCount(p) == 0
	}, 20*time.Second, 50*time.Millisecond)
	assert.Equal(t, 2, p.OutboundPending(), "both stay in the outbox, on their own")
}

func TestAnAuthorIsToldOnceDuringAnOutageAndOldChangesAreSetAside(t *testing.T) {
	posts, _ := numberedPosts(2)
	p, hs, api := historyFixture(t, posts...)
	p.eventQueue = NewEventQueue(1, 5, p.logger, nil)
	hs.setUnreachable(true)
	told := 0
	api.On("SendEphemeralPost", "mm-ada", mock.Anything).Run(func(mock.Arguments) { told++ }).Return(&model.Post{})
	for i, age := range []time.Duration{time.Minute, 25 * time.Hour} {
		entry := outboxEntry{Op: outboxOpPost, Post: posts[i], ChannelID: historyChannel, Created: time.Now().Add(-age).Unix()}
		require.NoError(t, p.journalOutbound(p.nextOutboxKey(time.Now().Add(-age).UnixMilli(), posts[i].Id), entry))
	}

	p.drainOutbox(false)
	p.drainOutbox(false)

	assert.Equal(t, 1, told)
	assert.Equal(t, 1, p.OutboundPending())
	assert.Equal(t, 1, p.OutboundFailed())
}
