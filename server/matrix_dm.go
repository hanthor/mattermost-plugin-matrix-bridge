package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/pkg/errors"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/store/kvstore"
)

// Direct conversations between a Mattermost person and a Matrix person, started
// from either side.
//
// Mattermost refuses direct channels with remote users (a server feature flag
// that is off by default), and a Matrix person is a remote user unless they
// linked their account. So such a conversation lives in a private channel with
// just the two of them, which works on every edition; when the Matrix person is
// linked to a Mattermost account it is an ordinary direct message.
//
// Anyone on the Matrix network can invite the account of a Mattermost person,
// so nothing is opened without permission: the administrator's Bridge Direct
// Messages setting must be on and the person must have agreed with /matrix dm
// on. Until they do, the invitation waits and they are told about it once.

const (
	dmPairKeyPrefix      = "dm_pair_"    // + hash of both people -> channel ID
	dmPendingKeyPrefix   = "dm_pending_" // + Mattermost user ID -> []pendingDM
	matrixDMChannelName  = "matrix-dm-"
	matrixDMPurpose      = "Private conversation with "
	maxPendingDMs        = 10
	matrixDMCatchUpLimit = 50
	dmGroupMark          = "group" // value of dm_bridged_<channel> for more than two people
)

// pendingDM is an invitation waiting for the person to agree.
type pendingDM struct {
	RoomID  string `json:"room_id"`
	Account string `json:"account"` // the invited bridge account
	Sender  string `json:"sender"`
	Since   int64  `json:"since"`
}

func dmPairKey(mattermostUserID, matrixUserID string) string {
	sum := sha256.Sum256([]byte(mattermostUserID + "|" + matrixUserID))
	return dmPairKeyPrefix + hex.EncodeToString(sum[:16])
}

// isMatrixDMChannel recognises a channel made for a conversation with a Matrix
// person from the channel alone, for the hook that runs while it is created.
func isMatrixDMChannel(channel *model.Channel) bool {
	return channel.Type == model.ChannelTypePrivate &&
		(strings.HasPrefix(channel.Name, matrixDMChannelName) || strings.HasPrefix(channel.Purpose, matrixDMPurpose))
}

// isDirectConversation reports whether a bridged channel holds a private
// conversation, whatever type of channel it is kept in. Its room is not given
// channel properties (name, topic, widget, bridging notice).
func (p *Plugin) isDirectConversation(channelID string) bool {
	if p.kvstore == nil {
		return false
	}
	data, err := p.kvstore.Get(dmBridgedKeyPrefix + channelID)
	return err == nil && len(data) > 0
}

// handleMatrixInitiatedDM handles a Matrix person inviting a Mattermost
// person's account to a direct room. It returns the channel the conversation
// was opened in, or "" when there is none (yet).
func (p *Plugin) handleMatrixInitiatedDM(event MatrixEvent) (string, error) {
	if event.Type != "m.room.member" || event.StateKey == nil || p.matrixClient == nil {
		return "", nil
	}
	if membership, _ := event.Content["membership"].(string); membership != "invite" {
		return "", nil
	}
	if direct, _ := event.Content["is_direct"].(bool); !direct {
		return "", nil
	}
	if event.Sender == p.BridgeBotUserID() || p.isBridgeAccount(event.Sender) {
		return "", nil
	}
	userID := p.mattermostUserForBridgeAccount(*event.StateKey)
	if userID == "" {
		return "", nil
	}
	req := pendingDM{RoomID: event.RoomID, Account: *event.StateKey, Sender: event.Sender, Since: event.Timestamp}
	user, appErr := p.API.GetUser(userID)
	if appErr != nil || user == nil || user.IsBot || user.IsRemote() || user.DeleteAt != 0 {
		p.declineDM(req, "This account does not receive direct messages.")
		return "", nil
	}
	if !p.mayOpenDM(userID, req) {
		return "", nil
	}
	return p.openMatrixDM(userID, req)
}

// mayOpenDM applies the administrator's setting and the person's choice. An
// invitation to someone who has not chosen yet is kept for them.
func (p *Plugin) mayOpenDM(userID string, req pendingDM) bool {
	cfg := p.getConfiguration()
	if !cfg.EnableDirectMessages || cfg.CutoverMode {
		p.declineDM(req, "Direct messages to Mattermost are not turned on. Please write in a shared room instead.")
		return false
	}
	if p.dmConsent(userID) {
		return true
	}
	p.holdDM(userID, req)
	return false
}

func (p *Plugin) declineDM(req pendingDM, reason string) {
	if err := p.matrixClient.LeaveRoomWithReason(req.RoomID, req.Account, reason); err != nil {
		p.logger.LogDebug("Could not decline a direct message invitation", "error", err, "room_id", req.RoomID)
	}
}

func (p *Plugin) pendingDMs(userID string) []pendingDM {
	var out []pendingDM
	if data, err := p.kvstore.Get(dmPendingKeyPrefix + userID); err == nil && len(data) > 0 {
		_ = json.Unmarshal(data, &out)
	}
	return out
}

func (p *Plugin) savePendingDMs(userID string, list []pendingDM) error {
	if len(list) == 0 {
		return p.kvstore.Delete(dmPendingKeyPrefix + userID)
	}
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return p.kvstore.Set(dmPendingKeyPrefix+userID, data)
}

// holdDM keeps an invitation until the person agrees, and tells them. The list
// is short and each sender is announced once, so strangers cannot flood anyone.
func (p *Plugin) holdDM(userID string, req pendingDM) {
	p.dmMu.Lock()
	defer p.dmMu.Unlock()
	pending := p.pendingDMs(userID)
	known := false
	for _, r := range pending {
		if r.RoomID == req.RoomID {
			return
		}
		known = known || r.Sender == req.Sender
	}
	if len(pending) >= maxPendingDMs {
		p.declineDM(req, "This person has not turned on direct messages from Matrix.")
		return
	}
	if err := p.savePendingDMs(userID, append(pending, req)); err != nil {
		p.logger.LogWarn("Could not keep a direct message invitation", "error", err, "user_id", userID)
		return
	}
	if known {
		return
	}
	text := fmt.Sprintf("✉️ **`%s` wants to send you direct messages from Matrix.**\n\n"+
		"- `/matrix dm on` accepts, and lets other people on Matrix write to you too.\n"+
		"- `/matrix dm off` declines.\n\nThey are not told anything until you choose.", req.Sender)
	if err := p.sendBridgeNotice(userID, text); err != nil {
		p.logger.LogWarn("Could not tell someone about a direct message invitation", "error", err, "user_id", userID)
	}
}

// answerPendingDMs opens (accept) or declines the invitations that waited for
// this person, and returns how many conversations were opened.
func (p *Plugin) answerPendingDMs(userID string, accept bool) int {
	p.dmMu.Lock()
	pending := p.pendingDMs(userID)
	err := p.savePendingDMs(userID, nil)
	p.dmMu.Unlock()
	if err != nil || p.matrixClient == nil {
		return 0
	}
	opened := 0
	for _, req := range pending {
		if !accept {
			p.declineDM(req, "This person declined direct messages from Matrix.")
			continue
		}
		if channelID, err := p.openMatrixDM(userID, req); err != nil {
			p.logger.LogWarn("Could not open a direct message from Matrix", "error", err, "room_id", req.RoomID)
		} else if channelID != "" {
			opened++
		}
	}
	return opened
}

// openMatrixDM accepts an invitation: the account joins the room, the bot joins
// too (it reads room state and holds the encryption keys), and the channel for
// the conversation is found or made.
func (p *Plugin) openMatrixDM(userID string, req pendingDM) (string, error) {
	bridge := p.mattermostToMatrixBridge
	if bridge == nil || p.matrixToMattermostBridge == nil {
		return "", errors.New("the bridge is not ready")
	}
	// Several people may accept the same group conversation at once.
	p.dmOpenMu.Lock()
	defer p.dmOpenMu.Unlock()

	// A room that is already bridged is a group conversation another person in
	// it opened: join them there.
	if channelID, _ := p.mappedChannel(req.RoomID); channelID != "" {
		return channelID, p.addToConversation(channelID, userID, req)
	}

	p.forgetRoomMembership(userID, req.RoomID)
	if err := bridge.ensureGhostUserInRoom(req.Account, req.RoomID, userID); err != nil {
		return "", errors.Wrap(err, "could not accept the invitation")
	}
	botJoined := true
	if err := p.matrixClient.InviteUserToRoomAs(req.RoomID, p.BridgeBotUserID(), req.Account); err != nil {
		botJoined = false
		p.logger.LogInfo("The bridge bot could not be invited to a direct room", "error", err, "room_id", req.RoomID)
	} else if err := p.matrixClient.JoinRoom(req.RoomID); err != nil {
		botJoined = false
		p.logger.LogInfo("The bridge bot could not join a direct room", "error", err, "room_id", req.RoomID)
	}

	encrypted, encErr := p.matrixClient.IsRoomEncrypted(req.RoomID)
	if encErr == nil && encrypted && !p.EncryptionSupported() {
		p.leaveConversation(req.RoomID, req.Account, userID, "This bridge cannot read end-to-end encrypted conversations. Please start an unencrypted one.")
		_ = p.sendBridgeNotice(userID, fmt.Sprintf("🔒 `%s` tried to message you from Matrix in an encrypted conversation, which this bridge is not set up to read. They were asked to start an unencrypted one. An administrator can turn on **Bridge Encrypted Rooms**.", req.Sender))
		return "", nil
	}

	// More than two people get a channel of their own: the one two people share
	// holds what they said to each other before.
	group, err := p.isGroupConversation(req)
	var channelID string
	if err == nil {
		channelID, err = p.conversationChannel(userID, req.Sender, group)
	}
	if err != nil {
		p.leaveConversation(req.RoomID, req.Account, userID, "The conversation could not be opened in Mattermost.")
		return "", err
	}
	if err := p.mapConversation(channelID, req.RoomID, userID); err != nil {
		return "", err
	}
	if group {
		if err := p.kvstore.Set(dmBridgedKeyPrefix+channelID, []byte(dmGroupMark)); err != nil {
			return "", err
		}
	}
	p.logger.LogInfo("Opened a direct conversation started in Matrix", "room_id", req.RoomID, "channel_id", channelID)

	if botJoined && encrypted {
		if err := p.matrixClient.SendNotice(req.RoomID, "🔒 This conversation is now connected to Mattermost. The bridge cannot read messages sent before it joined; please send those again."); err != nil {
			p.logger.LogDebug("Could not greet an encrypted direct room", "error", err, "room_id", req.RoomID)
		}
	}
	if botJoined {
		p.catchUpConversation(req)
	}
	return channelID, nil
}

// isGroupConversation reports whether anyone but the two people (and the
// bridge) is in or invited to a direct room.
func (p *Plugin) isGroupConversation(req pendingDM) (bool, error) {
	people, err := p.matrixClient.RoomPeople(req.RoomID, req.Account)
	if err != nil {
		return false, errors.Wrap(err, "could not see who is in the conversation")
	}
	for _, id := range people {
		if id != req.Account && id != req.Sender && id != p.BridgeBotUserID() {
			return true, nil
		}
	}
	return false, nil
}

// mappedChannel is the channel the bridge itself recorded for a room.
func (p *Plugin) mappedChannel(roomID string) (string, error) {
	data, err := p.kvstore.Get(kvstore.BuildRoomMappingKey(roomID))
	return string(data), err
}

// leaveConversation takes the person's account and the bot out of a room.
func (p *Plugin) leaveConversation(roomID, account, userID, reason string) {
	if err := p.matrixClient.LeaveRoomWithReason(roomID, account, reason); err != nil {
		p.logger.LogDebug("Could not leave a direct room", "error", err, "room_id", roomID)
	}
	p.forgetRoomMembership(userID, roomID)
	_ = p.matrixClient.LeaveRoomAsUser(roomID, "")
}

// addToConversation adds another Mattermost person to a group conversation
// started in Matrix.
func (p *Plugin) addToConversation(channelID, userID string, req pendingDM) error {
	if mark, _ := p.kvstore.Get(dmBridgedKeyPrefix + channelID); string(mark) != dmGroupMark {
		p.declineDM(req, "This conversation is between two people. Please start a new one with everyone in it.")
		return nil
	}
	channel, appErr := p.API.GetChannel(channelID)
	if appErr != nil {
		return errors.Wrap(appErr, "could not find the conversation")
	}
	if channel.TeamId != "" {
		if _, appErr := p.API.GetTeamMember(channel.TeamId, userID); appErr != nil {
			p.declineDM(req, "This person cannot join the conversation: they are not in the same Mattermost team.")
			return nil
		}
	}
	p.forgetRoomMembership(userID, req.RoomID)
	if err := p.mattermostToMatrixBridge.ensureGhostUserInRoom(req.Account, req.RoomID, userID); err != nil {
		return errors.Wrap(err, "could not accept the invitation")
	}
	if _, appErr := p.API.AddChannelMember(channelID, userID); appErr != nil {
		return errors.Wrap(appErr, "could not add a person to the conversation")
	}
	p.notifyForEveryMessage(channelID, userID)
	return nil
}

// conversationChannel finds or makes the channel for a Mattermost person's
// conversation with a Matrix person. A group always gets a new one.
func (p *Plugin) conversationChannel(userID, matrixUserID string, group bool) (string, error) {
	pairKey := dmPairKey(userID, matrixUserID)
	other, err := p.matrixToMattermostBridge.getOrCreateMattermostUser(matrixUserID, "")
	if err != nil {
		return "", errors.Wrap(err, "could not set up the Matrix person in Mattermost")
	}
	otherUser, appErr := p.API.GetUser(other)
	if appErr != nil {
		return "", errors.Wrap(appErr, "could not load the Matrix person's account")
	}
	if !group && !otherUser.IsRemote() {
		dm, appErr := p.API.GetDirectChannel(userID, other)
		if appErr != nil {
			return "", errors.Wrap(appErr, "could not open the direct message")
		}
		return dm.Id, nil
	}

	if data, err := p.kvstore.Get(pairKey); !group && err == nil && len(data) > 0 {
		if channel, appErr := p.API.GetChannel(string(data)); appErr == nil && channel != nil && channel.DeleteAt == 0 {
			return channel.Id, p.addConversationMembers(channel, userID, other)
		}
	}

	team, err := p.homeTeam(userID)
	if err != nil {
		return "", err
	}
	name := otherUser.GetDisplayName(model.ShowNicknameFullName)
	if group {
		name = "Group with " + name
	}
	channel, appErr := p.API.CreateChannel(&model.Channel{
		TeamId:      team.Id,
		Type:        model.ChannelTypePrivate,
		Name:        matrixDMChannelName + model.NewId(),
		DisplayName: truncateRunes(name, model.ChannelDisplayNameMaxRunes-len(" (Matrix)")) + " (Matrix)",
		Purpose:     truncateRunes(matrixDMPurpose+matrixUserID+" on Matrix", model.ChannelPurposeMaxRunes),
		CreatorId:   userID,
	})
	if appErr != nil {
		return "", errors.Wrap(appErr, "could not make a channel for the conversation")
	}
	// Recorded before anything else can fail, so a retry reuses the channel.
	if !group {
		if err := p.kvstore.Set(pairKey, []byte(channel.Id)); err != nil {
			return "", errors.Wrap(err, "could not remember the conversation")
		}
	}
	return channel.Id, p.addConversationMembers(channel, userID, other)
}

func (p *Plugin) addConversationMembers(channel *model.Channel, userID, other string) error {
	if channel.TeamId != "" {
		if err := p.matrixToMattermostBridge.addUserToChannelTeam(other, channel.Id); err != nil {
			return err
		}
	}
	for _, id := range []string{userID, other} {
		if _, appErr := p.API.GetChannelMember(channel.Id, id); appErr == nil {
			continue
		}
		if _, appErr := p.API.AddChannelMember(channel.Id, id); appErr != nil {
			return errors.Wrap(appErr, "could not add someone to the conversation")
		}
	}
	p.notifyForEveryMessage(channel.Id, userID)
	return nil
}

// notifyForEveryMessage makes the channel notify like a direct message does.
func (p *Plugin) notifyForEveryMessage(channelID, userID string) {
	if _, appErr := p.API.UpdateChannelMemberNotifications(channelID, userID, map[string]string{
		model.DesktopNotifyProp: model.ChannelNotifyAll,
		model.PushNotifyProp:    model.ChannelNotifyAll,
	}); appErr != nil {
		p.logger.LogDebug("Could not set notifications for a conversation", "error", appErr, "channel_id", channelID)
	}
}

// homeTeam picks the team a person's conversations are kept in: the first one
// by name, so the choice does not change between conversations.
func (p *Plugin) homeTeam(userID string) (*model.Team, error) {
	teams, appErr := p.API.GetTeamsForUser(userID)
	if appErr != nil {
		return nil, errors.Wrap(appErr, "could not list the person's teams")
	}
	var active []*model.Team
	for _, t := range teams {
		if t.DeleteAt == 0 {
			active = append(active, t)
		}
	}
	if len(active) == 0 {
		return nil, errors.New("the person is not in any Mattermost team")
	}
	sort.Slice(active, func(i, j int) bool { return active[i].Name < active[j].Name })
	return active[0], nil
}

// mapConversation connects the channel to the room. When the same two people
// start over in a new room, the new room takes over and the old one is left.
func (p *Plugin) mapConversation(channelID, roomID, userID string) error {
	previous := p.roomIDForChannel(channelID)
	if previous != "" && previous != roomID {
		_ = p.kvstore.Delete(kvstore.BuildRoomMappingKey(previous))
		if account, ok := lookupBridgeAccount(p.kvstore, userID); ok {
			p.leaveConversation(previous, account, userID, "The conversation continues in another room.")
		}
	}
	p.mattermostToMatrixBridge.markDirectChannelBridged(channelID)
	if err := p.mattermostToMatrixBridge.setChannelRoomMapping(channelID, roomID); err != nil {
		return err
	}
	p.publishChannelInvalidation(channelID)
	return nil
}

// catchUpConversation queues what the Matrix person wrote before their
// invitation was accepted: the homeserver only sends a room's events to the
// bridge once one of its accounts has joined.
func (p *Plugin) catchUpConversation(req pendingDM) {
	if p.eventQueue == nil {
		return
	}
	chunk, _, err := p.matrixClient.RoomMessagesBackwards(req.RoomID, "", matrixDMCatchUpLimit)
	if err != nil {
		p.logger.LogInfo("Could not read what was written before a conversation was accepted", "error", err, "room_id", req.RoomID)
		return
	}
	for i := len(chunk) - 1; i >= 0; i-- { // oldest first
		event, ok := matrixEventFromMap(chunk[i])
		if !ok || p.isBridgeAccount(event.Sender) || event.Sender == p.BridgeBotUserID() {
			continue
		}
		switch event.Type {
		case "m.room.message", "m.room.encrypted", "m.sticker":
		default:
			continue
		}
		event.RoomID = req.RoomID
		if data, _ := p.kvstore.Get(kvstore.BuildMatrixEventPostKey(event.EventID)); len(data) > 0 {
			continue
		}
		if _, err := p.dispatchInbound(event, true); err != nil {
			p.logger.LogWarn("Could not queue an earlier direct message", "error", err, "event_id", event.EventID)
		}
	}
}

// StartMatrixDM implements /matrix dm @user:server: it opens a conversation
// with someone on Matrix and invites them to its room.
func (p *Plugin) StartMatrixDM(userID, matrixUserID string) (string, error) {
	cfg := p.getConfiguration()
	switch {
	case !cfg.EnableDirectMessages:
		return "", errors.New("an administrator has not turned on *Bridge Direct Messages*")
	case cfg.CutoverMode:
		return "", errors.New("cut-over mode is on: no new conversations are bridged")
	case !matrixUserIDPattern.MatchString(matrixUserID):
		return "", fmt.Errorf("`%s` is not a Matrix user ID; it looks like `@name:server.example`", matrixUserID)
	case matrixUserID == p.BridgeBotUserID():
		return "", errors.New("that is the bridge's own account")
	case p.matrixClient == nil || p.mattermostToMatrixBridge == nil || p.matrixToMattermostBridge == nil:
		return "", errors.New("the bridge is not connected to Matrix")
	}
	if local := p.mattermostUserForBridgeAccount(matrixUserID); local != "" {
		if user, appErr := p.API.GetUser(local); appErr == nil && user != nil {
			return "", fmt.Errorf("that account belongs to @%s, who is here in Mattermost: message them directly", user.Username)
		}
	}
	if link, ok := p.identity().LinkForMatrixUser(matrixUserID); ok && link.MattermostUserID == userID {
		return "", errors.New("that is your own Matrix account")
	}

	p.dmOpenMu.Lock()
	defer p.dmOpenMu.Unlock()
	channelID, err := p.conversationChannel(userID, matrixUserID, false)
	if err != nil {
		return "", err
	}
	if p.roomIDForChannel(channelID) != "" {
		return "You already have a conversation with `" + matrixUserID + "`: " + p.conversationLink(channelID), nil
	}
	account, err := p.mattermostToMatrixBridge.ensureAccount(userID)
	if err != nil {
		return "", errors.Wrap(err, "could not set up your Matrix account")
	}
	name := "Mattermost"
	if user, appErr := p.API.GetUser(userID); appErr == nil && user != nil {
		name = user.GetDisplayName(model.ShowNicknameFullName) + " (Mattermost)"
	}
	roomID, err := p.matrixClient.CreateDirectRoom([]string{account, matrixUserID}, name)
	if err != nil {
		p.logger.LogWarn("Could not create a room for a direct message", "error", err, "user_id", userID)
		return "", fmt.Errorf("the homeserver could not invite `%s`; check the address", matrixUserID)
	}
	if err := p.mattermostToMatrixBridge.ensureGhostUserInRoom(account, roomID, userID); err != nil {
		return "", errors.Wrap(err, "could not join the new room")
	}
	if err := p.mapConversation(channelID, roomID, userID); err != nil {
		return "", err
	}
	return fmt.Sprintf("✉️ Invited `%s`. Write to them in %s; they see your messages once they accept.", matrixUserID, p.conversationLink(channelID)), nil
}

// conversationLink refers to a conversation's channel in a message.
func (p *Plugin) conversationLink(channelID string) string {
	channel, appErr := p.API.GetChannel(channelID)
	if appErr != nil || channel == nil || channel.IsGroupOrDirect() {
		return "your direct messages"
	}
	return "~" + channel.Name
}

func truncateRunes(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit])
}
