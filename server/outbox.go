package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/pkg/errors"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/matrix"
)

// Delivery from Mattermost to Matrix mirrors the inbound journal: what a
// person did in Mattermost (post, edit, delete, react) is written to the
// key-value store before it is sent and removed once the homeserver has it.
// Sends go through the event queue, one lane per channel, so a channel's
// changes reach the room in the order they were made. A change that could not be
// sent waits, and the newer ones of its channel wait behind it (see
// outbox_waiting.go); after a day it is set aside for /matrix retry.

const (
	outboxKeyPrefix     = "outbox_"
	outboxFailedPrefix  = "outboxfail_"
	outboxEvery         = 15 * time.Second
	outboxMaxAge        = 24 * time.Hour
	outboxMaxDelay      = 5 * time.Minute
	outboxOpPost        = "post"
	outboxOpDelete      = "delete"
	outboxOpReaction    = "reaction"
	outboxFailedMaxKept = 500
)

type outboxEntry struct {
	Op        string          `json:"op"`
	Post      *model.Post     `json:"post,omitempty"`
	Reaction  *model.Reaction `json:"reaction,omitempty"`
	ChannelID string          `json:"channel_id"`
	Created   int64           `json:"created"`
	Attempts  int             `json:"attempts"`
	NextAt    int64           `json:"next_at"`
	Error     string          `json:"error,omitempty"`
	// Blocked is how often the change failed for a passing reason while the
	// homeserver was up.
	Blocked int `json:"blocked,omitempty"`
	// Alone marks a change Matrix refused: it is tried again on its own schedule
	// and newer changes do not wait for it.
	Alone bool `json:"alone,omitempty"`
	// waited marks a change that comes out of the waiting line.
	waited bool
}

type outboxJob struct {
	key   string
	entry outboxEntry
	// unsaved: the change could not be journaled and exists only in memory.
	unsaved bool
}

type outboxState struct {
	inflight sync.Map
	seq      uint64
	mu       sync.Mutex
	stop     chan struct{}
	done     chan struct{}
	order    outboxOrder
	waiting  outboxWaiting
}

func (p *Plugin) nextOutboxKey(at int64, subject string) string {
	p.outbox.mu.Lock()
	defer p.outbox.mu.Unlock()
	p.outbox.seq++
	return inboxKey(outboxKeyPrefix, fmt.Sprintf("%020d_%06d_%s", at*int64(time.Millisecond), p.outbox.seq%1_000_000, subject))
}

// sendOutbound sends a change to Matrix reliably. Without a running queue (unit
// tests, before activation) it just sends.
func (p *Plugin) sendOutbound(op string, post *model.Post, reaction *model.Reaction, channelID string) {
	entry := outboxEntry{Op: op, Post: post, Reaction: reaction, ChannelID: channelID, Created: time.Now().Unix()}
	if p.eventQueue == nil {
		if err := p.runOutbound(entry); err != nil {
			p.logger.LogError("Failed to sync to Matrix", "error", err, "op", op, "channel_id", channelID)
		}
		return
	}
	subject := channelID
	if post != nil {
		subject = post.Id
	}
	at := madeAt(entry, time.Now().UnixMilli())
	job := outboxJob{key: p.nextOutboxKey(at, subject), entry: entry}
	// Marked before it is journaled, so the background pass never takes it for
	// one that was left behind.
	p.outbox.inflight.Store(job.key, struct{}{})
	if err := p.journalOutbound(job.key, entry); err != nil {
		job.unsaved = true
		p.logger.LogWarn("Could not journal an outgoing change", "error", err, "op", op)
	}
	p.outbox.order.hold(job, func(due outboxJob) {
		if err := p.queueOutbound(due); err != nil {
			p.logger.LogWarn("Event queue full; the change waits in the outbox and is sent shortly", "op", due.entry.Op, "channel_id", due.entry.ChannelID)
			p.waitOutbound(due)
		}
	})
}

// journalOutbound writes a change to the key-value store.
func (p *Plugin) journalOutbound(key string, e outboxEntry) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if p.kvstore == nil || len(data) > inboxMaxBytes {
		return errors.New("the change cannot be stored")
	}
	return p.kvstore.Set(key, data)
}

func (p *Plugin) queueOutbound(job outboxJob) error {
	p.outbox.inflight.Store(job.key, struct{}{})
	err := p.eventQueue.Enqueue(Task{
		Key:     job.entry.ChannelID,
		ID:      "outbound-" + job.key,
		Type:    "mattermost-" + job.entry.Op,
		Payload: job,
		Execute: func(ctx context.Context) error {
			if !job.entry.Alone && p.outbox.waiting.mustWait(job.entry.ChannelID) {
				p.waitOutbound(job)
				return nil
			}
			if err := p.runOutbound(job.entry); err != nil {
				return err
			}
			p.finishOutbound(job.entry.ChannelID, job.key)
			return nil
		},
	})
	if err != nil {
		p.outbox.inflight.Delete(job.key)
	}
	return err
}

func (p *Plugin) finishOutbound(channelID, key string) {
	// The journal first: the background pass sends an entry that is in the
	// journal and not in flight, which would send this one twice.
	if p.kvstore != nil {
		_ = p.kvstore.Delete(key)
	}
	p.outbox.waiting.remove(channelID, key)
	p.outbox.inflight.Delete(key)
}

// runOutbound performs one change against Matrix.
func (p *Plugin) runOutbound(e outboxEntry) error {
	bridge := p.mattermostToMatrixBridge
	if bridge == nil {
		return errors.New("the bridge is not ready")
	}
	switch e.Op {
	case outboxOpPost:
		post := e.Post
		if post == nil {
			return nil
		}
		if e.Attempts > 0 || e.waited {
			// The post may have gained its Matrix event ID (the earlier try got
			// through but its answer was lost) or been deleted since.
			fresh, appErr := p.API.GetPost(post.Id)
			if appErr != nil || fresh == nil || fresh.DeleteAt != 0 {
				return nil
			}
			post = fresh
		}
		p.stageAttachmentsForPost(post)
		return bridge.SyncPostToMatrix(post, e.ChannelID)
	case outboxOpDelete:
		if e.Post == nil {
			return nil
		}
		return bridge.deletePostFromMatrix(e.Post, e.ChannelID)
	case outboxOpReaction:
		if e.Reaction == nil {
			return nil
		}
		if voted, err := p.votePoll(e.Reaction, e.ChannelID); voted {
			return err
		}
		return bridge.SyncReactionToMatrix(e.Reaction, e.ChannelID)
	}
	return nil
}

// onOutboundFailed runs when an outgoing change was tried as often as it will be
// for now. It stays in the outbox. When the homeserver is down or has a passing
// problem, the change keeps its place at the head of its channel; when Matrix
// refuses it, the channel goes on without it.
func (p *Plugin) onOutboundFailed(job outboxJob, cause error) {
	defer p.outbox.inflight.Delete(job.key) // once the entry has its later time
	e := job.entry
	e.Attempts++
	e.Error = cause.Error()

	if time.Since(time.Unix(e.Created, 0)) > outboxMaxAge {
		p.setAsideOutbound(job.key, e)
		return
	}

	if !e.Alone && !matrix.IsRefusal(cause) && !p.homeserverAnswers() {
		p.outbox.waiting.setDown(true)
		e.NextAt = 0 // due as soon as the homeserver is back
		p.keepWaiting(job, e)
		p.logger.LogWarn("The Matrix server cannot be reached; changes wait in the outbox", "op", e.Op, "channel_id", e.ChannelID, "error", cause)
		return
	}

	failures := e.Attempts
	if !e.Alone && matrix.IsTemporary(cause) && e.Blocked < outboxMaxBlocked {
		e.Blocked++
		failures = e.Blocked
	} else {
		e.Alone = true
	}
	delay := min(time.Duration(5*(1<<min(failures, 6)))*time.Second, outboxMaxDelay)
	e.NextAt = time.Now().Add(delay).Unix()
	if e.Attempts == outboxTellAuthorAt && e.Op == outboxOpPost && e.Post != nil {
		p.tellAuthorNotDelivered(e.Post)
	}
	p.logger.LogWarn("Could not send a change to Matrix; it stays in the outbox", "op", e.Op, "channel_id", e.ChannelID, "attempts", e.Attempts, "retry_in", delay.String(), "holds_up_channel", !e.Alone, "error", cause)

	if !e.Alone {
		p.keepWaiting(job, e)
		return
	}
	if err := p.journalOutbound(job.key, e); err != nil {
		p.logger.LogError("Could not keep an outgoing change for a later retry", "op", e.Op, "error", err)
	}
	p.outbox.waiting.remove(e.ChannelID, job.key)
}

// setAsideOutbound moves a change that never got through to the failed list.
func (p *Plugin) setAsideOutbound(key string, e outboxEntry) {
	defer p.outbox.waiting.remove(e.ChannelID, key)
	_ = p.kvstore.Delete(key)
	if keys, err := p.kvstore.ListKeysWithPrefix(0, outboxFailedMaxKept+1, outboxFailedPrefix); err == nil && len(keys) > outboxFailedMaxKept {
		p.logger.LogError("Failed-delivery list is full; dropping a change", "op", e.Op, "channel_id", e.ChannelID)
		return
	}
	if data, err := json.Marshal(e); err == nil && len(data) <= inboxMaxBytes {
		_ = p.kvstore.Set(outboxFailedPrefix+key[len(outboxKeyPrefix):], data)
	}
	p.logger.LogError("A Mattermost change never reached Matrix and was set aside; /matrix retry sends it again", "op", e.Op, "channel_id", e.ChannelID, "error", e.Error)
}

// OutboundFailed is how many changes were set aside.
func (p *Plugin) OutboundFailed() int { return p.countKeys(outboxFailedPrefix) }

// OutboundPending is how many changes wait in the outbox.
func (p *Plugin) OutboundPending() int { return p.countKeys(outboxKeyPrefix) }

func (p *Plugin) countKeys(prefix string) int {
	if p.kvstore == nil {
		return 0
	}
	n := 0
	for page := 0; ; page++ {
		keys, err := p.kvstore.ListKeysWithPrefix(page, 200, prefix)
		if err != nil {
			return n
		}
		n += len(keys)
		if len(keys) < 200 {
			return n
		}
	}
}

// retryOutboundFailed puts set-aside changes back in the outbox, due at once.
func (p *Plugin) retryOutboundFailed() int {
	n := 0
	for {
		keys, err := p.kvstore.ListKeysWithPrefix(0, 200, outboxFailedPrefix)
		if err != nil || len(keys) == 0 {
			return n
		}
		for _, key := range keys {
			data, err := p.kvstore.Get(key)
			_ = p.kvstore.Delete(key)
			if err != nil || len(data) == 0 {
				continue
			}
			var e outboxEntry
			if json.Unmarshal(data, &e) != nil {
				continue
			}
			e = outboxEntry{Op: e.Op, Post: e.Post, Reaction: e.Reaction, ChannelID: e.ChannelID, Created: time.Now().Unix()}
			if out, err := json.Marshal(e); err == nil {
				_ = p.kvstore.Set(outboxKeyPrefix+key[len(outboxFailedPrefix):], out)
				n++
			}
		}
		if len(keys) < 200 {
			return n
		}
	}
}

// startOutbox begins the background pass that sends what is left in the outbox.
func (p *Plugin) startOutbox() {
	p.outbox.stop = make(chan struct{})
	p.outbox.done = make(chan struct{})
	// New changes wait until the ones left from before are known.
	p.outbox.waiting.setLoading(true)
	go func() {
		defer close(p.outbox.done)
		p.drainOutbox(true)
		t := time.NewTicker(outboxEvery)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				p.drainOutbox(false)
			case <-p.outbox.stop:
				return
			}
		}
	}()
}

func (p *Plugin) stopOutbox() {
	if p.outbox.stop == nil {
		return
	}
	close(p.outbox.stop)
	<-p.outbox.done
	p.outbox.stop = nil
}

// outboxTellAuthorAt is the failed attempt after which the author is told their
// message has not reached Matrix yet.
const outboxTellAuthorAt = 3

// tellAuthorNotDelivered tells the person who wrote a post, privately, that it
// has not reached Matrix yet and that the bridge keeps trying.
func (p *Plugin) tellAuthorNotDelivered(post *model.Post) {
	defer func() { _ = recover() }()
	p.API.SendEphemeralPost(post.UserId, &model.Post{
		UserId: post.UserId, ChannelId: post.ChannelId, RootId: post.RootId,
		Message: "⚠️ Your message has not reached Matrix yet. The bridge keeps trying and sends it when Matrix answers; you do not need to post it again.",
	})
}
