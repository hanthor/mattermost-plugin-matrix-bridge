package main

import "sync"

// Mattermost sorts a channel by the time of its posts alone, so two posts with
// the same millisecond can show in either order. Homeservers can accept several
// messages in one millisecond, and concurrent ones may carry times slightly out
// of step with the room. Such a post is moved to just after the one before it,
// which keeps the order the room has.

// roomTimesMaxShift is how far, in milliseconds, a post may be moved. A message
// that is older than that by its own time (imported history, a homeserver with
// a wrong clock) keeps its time.
const roomTimesMaxShift = 1000

type roomTimes struct {
	mu   sync.Mutex
	last map[string]int64 // by channel
}

// next returns the time for a message that takes up count posts, one
// millisecond apart.
func (r *roomTimes) next(channelID string, sent int64, count int) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		r.last = map[string]int64{}
	}
	at := sent
	if last := r.last[channelID]; at <= last && last+1-at <= roomTimesMaxShift {
		at = last + 1
	}
	r.last[channelID] = at + int64(max(count, 1)-1)
	return at
}
