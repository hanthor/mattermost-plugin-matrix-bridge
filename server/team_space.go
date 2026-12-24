package main

import (
	"slices"
	"strings"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/store/kvstore"
)

// Team membership follows into the team's Matrix space: a person who joins the
// team has their account join the space, and one who leaves has it leave.

func (p *Plugin) teamSpaceID(teamID string) string {
	if p.kvstore == nil {
		return ""
	}
	data, err := p.kvstore.Get(kvstore.BuildTeamMappingKey(teamID))
	if err != nil || len(data) == 0 {
		return ""
	}
	return string(data)
}

// bridgedTeamPerson returns the Mattermost user for a team member, unless it is
// someone the bridge should not act for.
func (p *Plugin) bridgedTeamPerson(teamMember *model.TeamMember) *model.User {
	if teamMember == nil || !p.getConfiguration().EnableSync || p.matrixClient == nil || p.mattermostToMatrixBridge == nil {
		return nil
	}
	user, appErr := p.API.GetUser(teamMember.UserId)
	if appErr != nil || user == nil || user.IsBot || user.IsRemote() || user.DeleteAt != 0 {
		return nil
	}
	return user
}

// UserHasJoinedTeam puts the person's account in the team's space.
func (p *Plugin) UserHasJoinedTeam(_ *plugin.Context, teamMember *model.TeamMember, _ *model.User) {
	defer func() { _ = recover() }()
	user := p.bridgedTeamPerson(teamMember)
	if user == nil {
		return
	}
	spaceID := p.teamSpaceID(teamMember.TeamId)
	if spaceID == "" {
		return
	}
	matrixUserID, client, _, err := p.mattermostToMatrixBridge.resolveSender(user.Id)
	if err != nil || matrixUserID == "" {
		return
	}
	if err := p.mattermostToMatrixBridge.ensureSenderInRoom(client, matrixUserID, spaceID, user.Id); err != nil {
		p.logger.LogDebug("Could not put a person in their team's space", "error", err, "space_id", spaceID)
	}
}

// UserHasLeftTeam takes the person's account out of the team's space and rooms.
// Mattermost removes the person from the team's channels without announcing
// each one, so without this they would keep reading along in Matrix.
func (p *Plugin) UserHasLeftTeam(_ *plugin.Context, teamMember *model.TeamMember, _ *model.User) {
	defer func() { _ = recover() }()
	user := p.bridgedTeamPerson(teamMember)
	if user == nil {
		return
	}
	matrixUserID, ok := lookupBridgeAccount(p.kvstore, user.Id)
	if !ok {
		return
	}
	rooms := p.teamRooms(teamMember.TeamId)
	if spaceID := p.teamSpaceID(teamMember.TeamId); spaceID != "" {
		rooms = append(rooms, spaceID)
	}
	for _, roomID := range rooms {
		members, err := p.matrixClient.JoinedMembers(roomID)
		if err == nil && !slices.Contains(members, matrixUserID) {
			continue
		}
		if err := p.matrixClient.LeaveRoomAsUser(roomID, matrixUserID); err != nil {
			p.logger.LogWarn("Could not take a person who left the team out of a room", "error", err, "room_id", roomID, "user_id", user.Id)
			continue
		}
		p.forgetRoomMembership(user.Id, roomID)
	}
}

// teamRooms returns the rooms of a team's bridged channels.
func (p *Plugin) teamRooms(teamID string) []string {
	var rooms []string
	for page := 0; ; page++ {
		keys, err := p.kvstore.ListKeysWithPrefix(page, 200, kvstore.KeyPrefixChannelMapping)
		if err != nil {
			p.logger.LogWarn("Could not list the bridged channels of a team", "error", err, "team_id", teamID)
			return rooms
		}
		for _, key := range keys {
			channelID := strings.TrimPrefix(key, kvstore.KeyPrefixChannelMapping)
			channel, appErr := p.API.GetChannel(channelID)
			if appErr != nil || channel == nil || channel.TeamId != teamID {
				continue
			}
			if roomID := p.roomIDForChannel(channelID); roomID != "" {
				rooms = append(rooms, roomID)
			}
		}
		if len(keys) < 200 {
			return rooms
		}
	}
}
