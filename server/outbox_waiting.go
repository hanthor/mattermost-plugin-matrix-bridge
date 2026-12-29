package main

import (
	"context"
	"encoding/json"
	"sort"
	"sync"
	"time"
)

// Changes that could not be sent wait in line, one line per channel. While a
// channel has a line, its newer changes join it instead of being sent, so
// nothing overtakes. A background pass asks the homeserver whether it is there
// and, when it is, has the lines sent, each oldest first by the worker that also
// sends the channel's new changes.

const (
	// outboxMaxBlocked is how often a change may hold up its channel while the
	// homeserver is up but fails to take it. After that the channel goes on
	// without it.
	outboxMaxBlocked = 3
	// outboxTellAuthorAfter is how long a message waits for an unreachable
	// homeserver before its author is told.
	outboxTellAuthorAfter = 45 * time.Second
	// outboxFlushBatch is how many changes of one line are sent before the
	// worker looks after its other channels.
	outboxFlushBatch = 50
)

// outboxWaiting knows which changes wait. The changes are in the journal; only
// those that could not be journaled are kept here.
type outboxWaiting struct {
	mu      sync.Mutex
	loading bool // the journal has not been read since the start
	down    bool // the homeserver did not answer when last asked
	lines   map[string]*outboxLine
}

type outboxLine struct {
	changes  map[string]*waitingChange // by journal key
	flushing bool
}

type waitingChange struct {
	created int64
	nextAt  int64
	told    bool
	unsaved *outboxEntry
}

func (w *outboxWaiting) setLoading(v bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.loading = v
}

func (w *outboxWaiting) setDown(v bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.down = v
}

// mustWait tells whether a new change of the channel has to join its line.
func (w *outboxWaiting) mustWait(channelID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.loading || w.down || w.lines[channelID] != nil
}

func (w *outboxWaiting) add(channelID, key string, change waitingChange) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lines == nil {
		w.lines = map[string]*outboxLine{}
	}
	line := w.lines[channelID]
	if line == nil {
		line = &outboxLine{changes: map[string]*waitingChange{}}
		w.lines[channelID] = line
	}
	if old := line.changes[key]; old != nil {
		change.told = old.told
	}
	line.changes[key] = &change
}

func (w *outboxWaiting) remove(channelID, key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	line := w.lines[channelID]
	if line == nil {
		return
	}
	delete(line.changes, key)
	if len(line.changes) == 0 {
		delete(w.lines, channelID)
	}
}

func (w *outboxWaiting) has(channelID, key string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	line := w.lines[channelID]
	return line != nil && line.changes[key] != nil
}

// keys lists every waiting change.
func (w *outboxWaiting) keys() map[string]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]bool{}
	for _, line := range w.lines {
		for key := range line.changes {
			out[key] = true
		}
	}
	return out
}

// next returns the first changes of a line, oldest first, up to one that is not
// due yet: what stands behind it waits with it.
func (w *outboxWaiting) next(channelID string, limit int) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	line := w.lines[channelID]
	if line == nil {
		return nil
	}
	keys := make([]string, 0, len(line.changes))
	for key := range line.changes {
		keys = append(keys, key)
	}
	// Keys start with the time the change was made.
	sort.Strings(keys)
	keys = keys[:min(limit, len(keys))]
	now := time.Now().Unix()
	for i, key := range keys {
		if line.changes[key].nextAt > now {
			return keys[:i]
		}
	}
	return keys
}

// unsaved returns a change that exists only in memory.
func (w *outboxWaiting) unsaved(channelID, key string) *outboxEntry {
	w.mu.Lock()
	defer w.mu.Unlock()
	if line := w.lines[channelID]; line != nil && line.changes[key] != nil {
		return line.changes[key].unsaved
	}
	return nil
}

// startFlush claims the channel's line for sending. The claim goes with the
// line when it empties.
func (w *outboxWaiting) startFlush(channelID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	line := w.lines[channelID]
	if line == nil || line.flushing {
		return false
	}
	line.flushing = true
	return true
}

func (w *outboxWaiting) endFlush(channelID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if line := w.lines[channelID]; line != nil {
		line.flushing = false
	}
}

func (w *outboxWaiting) channels() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]string, 0, len(w.lines))
	for channelID := range w.lines {
		out = append(out, channelID)
	}
	return out
}

// homeserverAnswers asks the homeserver for something it answers to anyone.
func (p *Plugin) homeserverAnswers() bool {
	if p.matrixClient == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return p.matrixClient.Answers(ctx)
}

// waitOutbound puts a change that was not tried in its channel's line.
func (p *Plugin) waitOutbound(job outboxJob) {
	change := waitingChange{created: job.entry.Created, nextAt: job.entry.NextAt}
	if job.unsaved {
		change.unsaved = &job.entry
	}
	p.outbox.waiting.add(job.entry.ChannelID, job.key, change)
	p.outbox.inflight.Delete(job.key)
}

// keepWaiting puts a change that failed (back) in its channel's line.
func (p *Plugin) keepWaiting(job outboxJob, e outboxEntry) {
	job.entry = e
	if err := p.journalOutbound(job.key, e); err != nil {
		job.unsaved = true
	}
	p.waitOutbound(job)
}

// drainOutbox is the background pass: it takes up changes that were left in the
// journal and has everything sent that is due. At start everything is due:
// nothing is in flight in a fresh process.
func (p *Plugin) drainOutbox(atStart bool) {
	if p.kvstore == nil || p.eventQueue == nil {
		return
	}
	alone, err := p.readOutbox(atStart)
	if err != nil {
		p.logger.LogWarn("Could not read the outbox; trying again shortly", "error", err)
		return
	}
	p.outbox.waiting.setLoading(false)

	channels := p.outbox.waiting.channels()
	if len(channels) == 0 && len(alone) == 0 {
		p.outbox.waiting.setDown(false)
		return
	}
	if !p.homeserverAnswers() {
		p.outbox.waiting.setDown(true)
		for _, channelID := range channels {
			p.lookAfterWaiting(channelID)
		}
		return
	}
	p.outbox.waiting.setDown(false)

	for _, channelID := range channels {
		if len(p.outbox.waiting.next(channelID, 1)) == 0 || !p.outbox.waiting.startFlush(channelID) {
			continue
		}
		p.queueFlush(channelID)
	}
	for _, job := range alone {
		if p.queueOutbound(job) != nil {
			return // still in the journal, for the next pass
		}
	}
}

// readOutbox puts journaled changes nobody looks after in their lines, and
// returns those that are due and wait for nothing.
func (p *Plugin) readOutbox(atStart bool) ([]outboxJob, error) {
	now := time.Now().Unix()
	known := p.outbox.waiting.keys()
	var alone []outboxJob
	for page := 0; ; page++ {
		keys, err := p.kvstore.ListKeysWithPrefix(page, 200, outboxKeyPrefix)
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			if known[key] {
				continue
			}
			if _, busy := p.outbox.inflight.Load(key); busy {
				continue
			}
			data, err := p.kvstore.Get(key)
			if err != nil || len(data) == 0 {
				continue
			}
			var e outboxEntry
			if json.Unmarshal(data, &e) != nil {
				_ = p.kvstore.Delete(key)
				continue
			}
			if e.Alone {
				if atStart || e.NextAt <= now {
					alone = append(alone, outboxJob{key: key, entry: e})
				}
				continue
			}
			if !atStart && e.Attempts == 0 && now-e.Created < int64(inboxReplayAfter/time.Second) {
				continue // just written; the queue of another node has it
			}
			if p.outbox.waiting.has(e.ChannelID, key) {
				continue // joined its line since this pass began
			}
			if atStart {
				e.NextAt = 0
			}
			p.outbox.waiting.add(e.ChannelID, key, waitingChange{created: e.Created, nextAt: e.NextAt})
		}
		if len(keys) < 200 {
			break
		}
	}
	sort.Slice(alone, func(i, j int) bool { return alone[i].key < alone[j].key })
	return alone, nil
}

// queueFlush has the channel's worker send its line.
func (p *Plugin) queueFlush(channelID string) {
	err := p.eventQueue.Enqueue(Task{
		Key:  channelID,
		ID:   "outbound-line-" + channelID,
		Type: "mattermost-waiting",
		Execute: func(context.Context) error {
			if p.flushWaiting(channelID) {
				p.queueFlush(channelID)
			} else {
				p.outbox.waiting.endFlush(channelID)
			}
			return nil
		},
	})
	if err != nil {
		p.outbox.waiting.endFlush(channelID) // the next pass tries again
	}
}

// flushWaiting sends the first changes of a line and tells whether there may be
// more to send at once.
func (p *Plugin) flushWaiting(channelID string) bool {
	keys := p.outbox.waiting.next(channelID, outboxFlushBatch)
	if len(keys) == 0 {
		return false
	}
	for _, key := range keys {
		if p.eventQueue.Stopping() {
			return false
		}
		job := outboxJob{key: key}
		if e := p.outbox.waiting.unsaved(channelID, key); e != nil {
			job.entry, job.unsaved = *e, true
		} else {
			data, err := p.kvstore.Get(key)
			if err != nil {
				return false
			}
			if len(data) == 0 || json.Unmarshal(data, &job.entry) != nil {
				// Another node sent it.
				p.finishOutbound(channelID, key)
				continue
			}
		}
		job.entry.waited = true
		if err := p.runOutbound(job.entry); err != nil {
			p.onOutboundFailed(job, err)
			if p.outbox.waiting.has(channelID, key) {
				return false
			}
			continue // refused; the channel goes on without it
		}
		p.finishOutbound(channelID, key)
	}
	return true
}

// lookAfterWaiting runs while the homeserver is down: it sets aside what has
// waited too long and tells authors that their message has not arrived.
func (p *Plugin) lookAfterWaiting(channelID string) {
	// Claimed, so that no change is sent while it is set aside.
	if !p.outbox.waiting.startFlush(channelID) {
		return
	}
	defer p.outbox.waiting.endFlush(channelID)
	for _, key := range p.outbox.waiting.needCare(channelID) {
		e := p.outbox.waiting.unsaved(channelID, key)
		if e == nil {
			data, err := p.kvstore.Get(key)
			if err != nil {
				continue
			}
			e = &outboxEntry{}
			if len(data) == 0 || json.Unmarshal(data, e) != nil {
				p.finishOutbound(channelID, key)
				continue
			}
		}
		if time.Since(time.Unix(e.Created, 0)) > outboxMaxAge {
			if e.Error == "" {
				e.Error = "the homeserver could not be reached"
			}
			p.setAsideOutbound(key, *e)
			continue
		}
		if e.Op == outboxOpPost && e.Post != nil && e.Attempts < outboxTellAuthorAt {
			p.tellAuthorNotDelivered(e.Post)
		}
	}
}

// needCare lists the changes whose author is to be told, marking them as told,
// and those that have waited too long.
func (w *outboxWaiting) needCare(channelID string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	line := w.lines[channelID]
	if line == nil {
		return nil
	}
	var out []string
	for key, change := range line.changes {
		age := time.Since(time.Unix(change.created, 0))
		if age > outboxMaxAge || (!change.told && age > outboxTellAuthorAfter) {
			change.told = true
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}
