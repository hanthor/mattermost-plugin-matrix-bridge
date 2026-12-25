package main

import (
	"sort"
	"sync"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
)

// Mattermost calls plugin hooks in parallel, so two messages written a moment
// apart can reach the bridge the wrong way round. Each change is held for a
// short time and then released behind any earlier one that arrived after it.

// outboxSettle is how long a change waits for an earlier one to turn up.
const outboxSettle = 150 * time.Millisecond

type outboxOrder struct {
	mu   sync.Mutex
	held map[string][]outboxJob // by channel, sorted by key
}

// hold keeps the job for outboxSettle, then releases it after every held job of
// its channel that was made before it.
func (o *outboxOrder) hold(job outboxJob, release func(outboxJob)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.held == nil {
		o.held = map[string][]outboxJob{}
	}
	channel := job.entry.ChannelID
	jobs := append(o.held[channel], job)
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].key < jobs[j].key })
	o.held[channel] = jobs

	time.AfterFunc(outboxSettle, func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		waiting := o.held[channel]
		due := sort.Search(len(waiting), func(i int) bool { return waiting[i].key > job.key })
		for _, j := range waiting[:due] {
			release(j)
		}
		if due == len(waiting) {
			delete(o.held, channel)
		} else {
			o.held[channel] = append([]outboxJob(nil), waiting[due:]...)
		}
	})
}

// madeAt is when a person made the change, in milliseconds. A post can carry
// any creation time (imports, integrations), so one that is not from the last
// minute counts as made now.
func madeAt(e outboxEntry, now int64) int64 {
	at := now
	if e.Op == outboxOpPost && e.Post != nil {
		at = max(e.Post.CreateAt, e.Post.UpdateAt)
	}
	if at > now || at < now-time.Minute.Milliseconds() {
		return now
	}
	return at
}

// sentEvents remembers the Matrix events of recently sent posts. The event ID
// is also stored on the post, but an edit or deletion made while the message
// was being sent carries a copy of the post from before that.
type sentEvents struct {
	mu   sync.Mutex
	ids  map[string]sentEvent
	keep []string // oldest first
}

type sentEvent struct {
	eventID string
	// readAt and savedAt are the post's UpdateAt when the bridge read it and
	// after it saved the event ID on it. An edit from in between was undone.
	readAt, savedAt int64
}

const sentEventsMax = 5000

func (s *sentEvents) put(postID string, sent sentEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ids == nil {
		s.ids = map[string]sentEvent{}
	}
	if _, known := s.ids[postID]; !known {
		s.keep = append(s.keep, postID)
	}
	s.ids[postID] = sent
	if len(s.keep) > sentEventsMax {
		delete(s.ids, s.keep[0])
		s.keep = s.keep[1:]
	}
}

func (s *sentEvents) get(postID string) sentEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ids[postID]
}

// sentEventID is the Matrix event a post was sent as, or "" if it was not sent.
func (b *MattermostToMatrixBridge) sentEventID(post *model.Post, propertyKey string) string {
	if eventID, ok := post.GetProp(propertyKey).(string); ok && eventID != "" {
		return eventID
	}
	if eventID := b.sent.get(post.Id).eventID; eventID != "" {
		return eventID
	}
	if post.EditAt == 0 || post.DeleteAt != 0 {
		return ""
	}
	// An edit: another node of the cluster may have sent the message.
	if fresh, appErr := b.API.GetPost(post.Id); appErr == nil && fresh != nil {
		eventID, _ := fresh.GetProp(propertyKey).(string)
		return eventID
	}
	return ""
}

// recordSentEvent stores the Matrix event ID on the post. It starts from the
// post as it is now: the author may have edited it while it was being sent, and
// saving our older copy would undo that.
func (b *MattermostToMatrixBridge) recordSentEvent(post *model.Post, propertyKey, eventID string) (*model.Post, *model.AppError) {
	b.sent.put(post.Id, sentEvent{eventID: eventID})
	post.AddProp(propertyKey, eventID)
	fresh, appErr := b.API.GetPost(post.Id)
	if appErr != nil {
		return nil, appErr // deleted meanwhile
	}
	current := fresh.Clone()
	current.AddProp(propertyKey, eventID)
	return b.saveSent(current, eventID, fresh.UpdateAt)
}

func (b *MattermostToMatrixBridge) saveSent(post *model.Post, eventID string, readAt int64) (*model.Post, *model.AppError) {
	updated, appErr := b.API.UpdatePost(post)
	if appErr == nil && updated != nil {
		b.sent.put(post.Id, sentEvent{eventID: eventID, readAt: readAt, savedAt: updated.UpdateAt})
	}
	return updated, appErr
}

// repairRacedEdit settles an edit saved at the same moment as the event ID.
// Mattermost has no way to change only a post's properties, so whichever save
// came last won: ours carried the text from before the edit, the author's the
// properties from before the event ID. Either way both end up on the post.
func (b *MattermostToMatrixBridge) repairRacedEdit(edit *model.Post, propertyKey string) {
	sent := b.sent.get(edit.Id)
	if sent.savedAt == 0 || edit.GetProp(propertyKey) != nil {
		return
	}
	current, appErr := b.API.GetPost(edit.Id)
	if appErr != nil || current == nil {
		return
	}
	var repaired *model.Post
	switch {
	case current.GetProp(propertyKey) == nil:
		repaired = current.Clone()
	case current.UpdateAt == sent.savedAt && edit.UpdateAt > sent.readAt && current.Message != edit.Message:
		repaired = edit.Clone()
	default:
		return
	}
	readAt := repaired.UpdateAt
	repaired.AddProp(propertyKey, sent.eventID)
	updated, appErr := b.saveSent(repaired, sent.eventID, readAt)
	if appErr != nil {
		b.logger.LogWarn("Could not repair a post edited while it was being sent", "error", appErr, "post_id", edit.Id)
		return
	}
	if updated != nil {
		_ = b.postTracker.Put(edit.Id, updated.UpdateAt)
	}
}
