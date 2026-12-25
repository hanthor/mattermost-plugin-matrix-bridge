package main

import (
	"sync"

	"github.com/mattermost/mattermost/server/public/model"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/store/kvstore"
)

// newRoomPosts keeps the posts made in a channel while its Matrix room is still
// being created, so the first messages of a new channel are not lost.
type newRoomPosts struct {
	mu   sync.Mutex
	held map[string][]string // channel ID -> post IDs, for channels being set up
}

// begin starts holding the posts of a channel.
func (n *newRoomPosts) begin(channelID string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.held == nil {
		n.held = map[string][]string{}
	}
	if _, ok := n.held[channelID]; !ok {
		n.held[channelID] = nil
	}
}

// hold keeps a post for later. It reports false when no room is being created
// for the channel.
func (n *newRoomPosts) hold(channelID, postID string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	posts, ok := n.held[channelID]
	if ok {
		n.held[channelID] = append(posts, postID)
	}
	return ok
}

// active reports whether a room is being created for the channel.
func (n *newRoomPosts) active(channelID string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	_, ok := n.held[channelID]
	return ok
}

// end stops holding the posts of a channel and returns the held ones.
func (n *newRoomPosts) end(channelID string) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	posts := n.held[channelID]
	delete(n.held, channelID)
	return posts
}

// releaseNewRoomPosts sends what was posted while the channel's room was being
// created. Posts are read again, so one that was edited meanwhile is sent as it
// is now and one that was deleted is not sent at all.
func (p *Plugin) releaseNewRoomPosts(channelID string) {
	for _, postID := range p.newRoomPosts.end(channelID) {
		post, appErr := p.API.GetPost(postID)
		if appErr != nil || post == nil || post.DeleteAt != 0 {
			continue
		}
		p.relayNewPost(post, false)
	}
}

// relayNewPost sends a new post to the channel's room. With mayHold set, a post
// in a channel whose room is still being created waits for the room.
func (p *Plugin) relayNewPost(post *model.Post, mayHold bool) {
	if !p.isChannelMapped(post.ChannelId) {
		if mayHold && p.newRoomPosts.hold(post.ChannelId, post.Id) {
			return
		}
		// The room may have been finished between the two checks above.
		if !p.isChannelMapped(post.ChannelId) {
			// No mapping: only a direct conversation everyone agreed to bridge
			// gets a room made for it.
			if !p.shouldBridgeUnmappedPost(post.ChannelId) {
				return
			}
			if err := p.mattermostToMatrixBridge.SyncPostToMatrix(post, post.ChannelId); err != nil {
				p.logger.LogError("Failed to sync direct message to Matrix", "error", err, "post_id", post.Id)
			}
			return
		}
	}

	// Shared channels are delivered through OnSharedChannelsSyncMsg, which also
	// carries attachments. Let that path own them so a post is never sent twice.
	if channel, appErr := p.API.GetChannel(post.ChannelId); appErr == nil && channel != nil && channel.IsShared() {
		return
	}

	p.logger.LogDebug("Syncing message to Matrix", "channel_id", post.ChannelId, "post_id", post.Id)

	// The post is journaled and sent in order with the channel's other changes;
	// attachments are uploaded as part of sending it.
	p.sendOutbound(outboxOpPost, post, nil, post.ChannelId)
}

func (p *Plugin) isChannelMapped(channelID string) bool {
	roomID, err := p.kvstore.Get(kvstore.BuildChannelMappingKey(channelID))
	return err == nil && len(roomID) > 0
}
