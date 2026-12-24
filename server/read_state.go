package main

import (
	"context"
	"strings"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/pkg/errors"
)

// Someone who linked their Matrix account and read a room there should not find
// it unread in Mattermost. The plugin API cannot mark a channel as read, but
// Mattermost's own REST API can for the person themselves, so the bridge opens
// a session for them that lives for that one request.

const (
	readSessionLife    = time.Minute
	readRequestTimeout = 10 * time.Second
)

// channelReader marks a channel as read for a person; tests replace it.
type channelReader func(user *model.User, channelID string) error

// handleMatrixReceipt handles read receipts of linked accounts.
func (p *Plugin) handleMatrixReceipt(event MatrixEvent) error {
	if !p.getConfiguration().EnableRealtime || p.matrixToMattermostBridge == nil {
		return nil
	}
	for eventID, raw := range event.Content {
		kinds, _ := raw.(map[string]any)
		readers, _ := kinds["m.read"].(map[string]any)
		for matrixUserID, detail := range readers {
			// Reading a thread says nothing about the channel.
			d, _ := detail.(map[string]any)
			if thread, _ := d["thread_id"].(string); thread != "" && thread != "main" {
				continue
			}
			link, ok := p.identity().LinkForMatrixUser(matrixUserID)
			if !ok {
				continue
			}
			channelID, err := p.mappedChannel(event.RoomID)
			if err != nil || channelID == "" {
				return nil
			}
			// Not inline: the homeserver is waiting for its answer.
			go func() {
				if err := p.markReadFromMatrix(link.MattermostUserID, channelID, event.RoomID, eventID); err != nil {
					p.logger.LogDebug("Could not mark a channel as read from Matrix", "error", err, "channel_id", channelID)
				}
			}()
		}
	}
	return nil
}

// markReadFromMatrix marks a channel as read when the receipt covers its latest
// message: Mattermost can only mark a whole channel.
func (p *Plugin) markReadFromMatrix(userID, channelID, roomID, eventID string) error {
	p.readMu.Lock()
	defer p.readMu.Unlock()

	posts, appErr := p.API.GetPostsForChannel(channelID, 0, 20)
	if appErr != nil {
		return errors.Wrap(appErr, "could not read the channel's posts")
	}
	var latest *model.Post
	for _, id := range posts.Order { // newest first
		if post := posts.Posts[id]; post != nil && !post.IsSystemMessage() {
			latest = post
			break
		}
	}
	if latest == nil {
		return nil
	}
	member, appErr := p.API.GetChannelMember(channelID, userID)
	if appErr != nil {
		return errors.Wrap(appErr, "the person is not in the channel")
	}
	if member.LastViewedAt >= latest.CreateAt {
		return nil
	}
	if p.matrixToMattermostBridge.getPostIDFromMatrixEvent(eventID, channelID) != latest.Id {
		// Clients also mark reactions and other events that have no post.
		event, err := p.matrixClient.GetEvent(roomID, eventID)
		if err != nil {
			return errors.Wrap(err, "could not read the event of a receipt")
		}
		if ts, _ := event["origin_server_ts"].(float64); int64(ts) < latest.CreateAt {
			return nil
		}
	}
	user, appErr := p.API.GetUser(userID)
	if appErr != nil {
		return errors.Wrap(appErr, "could not load the person")
	}
	if user.IsRemote() || user.IsBot || user.DeleteAt != 0 {
		return nil
	}
	if p.markRead != nil {
		return p.markRead(user, channelID)
	}
	return p.markReadAs(user, channelID)
}

// markReadAs marks a channel as read in the person's own name. The endpoint
// does not touch their status or which channel they have open.
func (p *Plugin) markReadAs(user *model.User, channelID string) error {
	session, appErr := p.API.CreateSession(&model.Session{
		UserId:    user.Id,
		Roles:     user.GetRawRoles(),
		ExpiresAt: time.Now().Add(readSessionLife).UnixMilli(),
	})
	if appErr != nil {
		return errors.Wrap(appErr, "could not open a session")
	}
	defer func() {
		if appErr := p.API.RevokeSession(session.Id); appErr != nil {
			p.logger.LogWarn("Could not end a session early; it expires within a minute", "error", appErr, "user_id", user.Id)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), readRequestTimeout)
	defer cancel()
	client := model.NewAPIv4Client(strings.Replace(p.websocketURL(), "ws://", "http://", 1))
	client.SetToken(session.Token)
	_, _, err := client.ReadMultipleChannels(ctx, user.Id, []string{channelID})
	return errors.Wrap(err, "could not mark the channel as read")
}
