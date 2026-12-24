package main

import (
	"strings"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/store/kvstore"
)

// dmWorld is a small Mattermost: it remembers channels, members and notices.
type dmWorld struct {
	channels map[string]*model.Channel
	members  map[string]bool // "channel user"
	notices  []string
}

const adaAccount = "@ada:example.com"

func matrixDMFixture(t *testing.T) (*Plugin, *fakeSynapse, *plugintest.API, *dmWorld) {
	t.Helper()
	hs := newFakeSynapse(t)
	remote := "remote"
	alice := &model.User{Id: "mm-alice", Username: "matrix:alice", Nickname: "Alice", RemoteId: &remote}
	p, api := newMirrorTestBridge(t, hs, &model.User{Id: "mm-ada", Username: "ada"}, &model.User{Id: "mm-bob", Username: "bob"}, alice)
	p.configuration.EnableDirectMessages = true
	require.NoError(t, p.kvstore.Set(kvstore.BuildMatrixUserKey("@alice:elsewhere"), []byte("mm-alice")))
	for _, id := range []string{"mm-ada", "mm-bob"} {
		_, err := p.mattermostToMatrixBridge.ensureAccount(id)
		require.NoError(t, err)
	}

	w := &dmWorld{channels: map[string]*model.Channel{}, members: map[string]bool{}}
	missing := model.NewAppError("t", "missing", nil, "", 404)
	api.On("GetProfileImage", mock.Anything).Return([]byte{}, nil).Maybe()
	api.On("GetTeamsForUser", mock.Anything).Return([]*model.Team{{Id: "team-b", Name: "beta"}, {Id: "team-a", Name: "alpha"}}, nil).Maybe()
	api.On("GetTeamMember", mock.Anything, mock.Anything).Return(&model.TeamMember{}, nil).Maybe()
	api.On("CreateChannel", mock.Anything).Return(func(c *model.Channel) *model.Channel {
		c.Id = model.NewId()
		w.channels[c.Id] = c
		return c
	}, nil).Maybe()
	api.On("GetChannel", mock.Anything).Return(func(id string) *model.Channel { return w.channels[id] }, func(id string) *model.AppError {
		if w.channels[id] == nil {
			return missing
		}
		return nil
	}).Maybe()
	api.On("GetChannelMember", mock.Anything, mock.Anything).Return(&model.ChannelMember{}, func(ch, user string) *model.AppError {
		if !w.members[ch+" "+user] {
			return missing
		}
		return nil
	}).Maybe()
	api.On("GetChannelMembers", mock.Anything, 0, mock.Anything).Return(func(ch string, _, _ int) model.ChannelMembers {
		var out model.ChannelMembers
		for k := range w.members {
			if id, user, _ := strings.Cut(k, " "); id == ch {
				out = append(out, model.ChannelMember{ChannelId: ch, UserId: user})
			}
		}
		return out
	}, nil).Maybe()
	api.On("AddChannelMember", mock.Anything, mock.Anything).Run(func(a mock.Arguments) { w.members[a.String(0)+" "+a.String(1)] = true }).Return(&model.ChannelMember{}, nil).Maybe()
	api.On("UpdateChannelMemberNotifications", mock.Anything, mock.Anything, mock.Anything).Return(&model.ChannelMember{}, nil).Maybe()
	api.On("EnsureBotUser", mock.Anything).Return("bot", nil).Maybe()
	api.On("GetDirectChannel", "bot", mock.Anything).Return(&model.Channel{Id: "notices"}, nil).Maybe()
	api.On("CreatePost", mock.Anything).Run(func(a mock.Arguments) { w.notices = append(w.notices, a.Get(0).(*model.Post).Message) }).Return(&model.Post{}, nil).Maybe()
	api.On("PublishPluginClusterEvent", mock.Anything, mock.Anything).Return(nil).Maybe()
	return p, hs, api, w
}

func inviteTo(room, account, from string, direct bool) MatrixEvent {
	return MatrixEvent{Type: "m.room.member", EventID: "$i" + room, Sender: from, RoomID: room, StateKey: &account,
		Content: map[string]any{"membership": "invite", "is_direct": direct}}
}

func (w *dmWorld) only(t *testing.T) *model.Channel {
	t.Helper()
	require.Len(t, w.channels, 1)
	for _, c := range w.channels {
		return c
	}
	return nil
}

func TestADirectMessageFromMatrixWaitsForConsent(t *testing.T) {
	p, hs, _, w := matrixDMFixture(t)

	require.NoError(t, p.processMatrixEvent(inviteTo("!one:elsewhere", adaAccount, "@alice:elsewhere", true)))
	require.NoError(t, p.processMatrixEvent(inviteTo("!one:elsewhere", adaAccount, "@alice:elsewhere", true)))
	require.NoError(t, p.processMatrixEvent(inviteTo("!two:elsewhere", adaAccount, "@alice:elsewhere", true)))
	assert.Empty(t, w.channels)
	joins, leaves := hs.joinsAndLeaves()
	assert.Empty(t, joins)
	assert.Empty(t, leaves)
	require.Len(t, w.notices, 1, "each sender is announced once")
	assert.Contains(t, w.notices[0], "@alice:elsewhere")
	status, err := p.DirectMessages("mm-ada", "status")
	require.NoError(t, err)
	assert.Contains(t, status, "waiting for your answer")

	answer, err := p.DirectMessages("mm-ada", "on")
	require.NoError(t, err)
	assert.Contains(t, answer, "waiting for you from Matrix")
	channel := w.only(t)
	assert.Equal(t, model.ChannelTypePrivate, channel.Type)
	assert.Equal(t, "Alice (Matrix)", channel.DisplayName)
	assert.Equal(t, "team-a", channel.TeamId)
	assert.True(t, isMatrixDMChannel(channel))
	assert.True(t, w.members[channel.Id+" mm-ada"])
	assert.True(t, w.members[channel.Id+" mm-alice"])
	assert.True(t, p.isDirectConversation(channel.Id))
	assert.Equal(t, "!two:elsewhere", p.roomIDForChannel(channel.Id), "the same two people share one channel, in the newest room")
	joins, _ = hs.joinsAndLeaves()
	assert.Contains(t, joins, adaAccount+" in !one:elsewhere")
	assert.Empty(t, p.pendingDMs("mm-ada"))
}

func TestDecliningLeavesTheRoom(t *testing.T) {
	p, hs, _, w := matrixDMFixture(t)
	require.NoError(t, p.processMatrixEvent(inviteTo("!one:elsewhere", adaAccount, "@alice:elsewhere", true)))
	_, err := p.DirectMessages("mm-ada", "off")
	require.NoError(t, err)
	assert.Empty(t, w.channels)
	_, leaves := hs.joinsAndLeaves()
	assert.Equal(t, []string{adaAccount + " from !one:elsewhere"}, leaves)
}

func TestDirectMessagesFromMatrixAreRefusedWhenTheSettingIsOff(t *testing.T) {
	p, hs, _, w := matrixDMFixture(t)
	p.configuration.EnableDirectMessages = false
	require.NoError(t, p.processMatrixEvent(inviteTo("!one:elsewhere", adaAccount, "@alice:elsewhere", true)))
	assert.Empty(t, w.channels)
	assert.Empty(t, w.notices)
	_, leaves := hs.joinsAndLeaves()
	assert.Len(t, leaves, 1)
}

func TestStrangersCannotFillTheWaitingList(t *testing.T) {
	p, hs, _, w := matrixDMFixture(t)
	for i := range maxPendingDMs + 3 {
		id := string(rune('a' + i))
		require.NoError(t, p.processMatrixEvent(inviteTo("!"+id+":elsewhere", adaAccount, "@"+id+":elsewhere", true)))
	}
	assert.Len(t, p.pendingDMs("mm-ada"), maxPendingDMs)
	assert.Len(t, w.notices, maxPendingDMs)
	_, leaves := hs.joinsAndLeaves()
	assert.Len(t, leaves, 3)
}

func TestInvitationsThatAreNotDirectMessagesOpenNothing(t *testing.T) {
	p, _, _, w := matrixDMFixture(t)
	require.NoError(t, p.kvstore.Set(dmConsentKeyPrefix+"mm-ada", []byte("1")))
	require.NoError(t, p.processMatrixEvent(inviteTo("!room:elsewhere", adaAccount, "@alice:elsewhere", false)))
	require.NoError(t, p.processMatrixEvent(inviteTo("!room:elsewhere", "@someone:elsewhere", "@alice:elsewhere", true)))
	// The bridge's own invitations to its rooms are not new conversations.
	require.NoError(t, p.processMatrixEvent(inviteTo("!room:elsewhere", adaAccount, p.BridgeBotUserID(), true)))
	assert.Empty(t, w.channels)
}

func TestASecondPersonJoinsAGroupConversationOnlyWithConsent(t *testing.T) {
	p, hs, _, w := matrixDMFixture(t)
	require.NoError(t, p.kvstore.Set(dmConsentKeyPrefix+"mm-ada", []byte("1")))
	hs.people = []string{"@alice:elsewhere", adaAccount, "@bob:example.com", p.BridgeBotUserID()}
	require.NoError(t, p.processMatrixEvent(inviteTo("!group:elsewhere", adaAccount, "@alice:elsewhere", true)))
	channel := w.only(t)
	assert.Equal(t, "Group with Alice (Matrix)", channel.DisplayName)

	require.NoError(t, p.processMatrixEvent(inviteTo("!group:elsewhere", "@bob:example.com", "@alice:elsewhere", true)))
	assert.False(t, w.members[channel.Id+" mm-bob"])
	_, err := p.DirectMessages("mm-bob", "on")
	require.NoError(t, err)
	assert.True(t, w.members[channel.Id+" mm-bob"])
}

// What two people wrote to each other must not be shown to a third because the
// Matrix side brings one in, by invitation or by starting a group.
func TestAThirdPersonNeverSeesAConversationOfTwo(t *testing.T) {
	p, hs, _, w := matrixDMFixture(t)
	for _, id := range []string{"mm-ada", "mm-bob"} {
		require.NoError(t, p.kvstore.Set(dmConsentKeyPrefix+id, []byte("1")))
	}
	hs.people = []string{"@alice:elsewhere", adaAccount, p.BridgeBotUserID()}
	require.NoError(t, p.processMatrixEvent(inviteTo("!two:elsewhere", adaAccount, "@alice:elsewhere", true)))
	private := w.only(t)

	require.NoError(t, p.processMatrixEvent(inviteTo("!two:elsewhere", "@bob:example.com", "@alice:elsewhere", true)))
	assert.False(t, w.members[private.Id+" mm-bob"])
	_, leaves := hs.joinsAndLeaves()
	assert.Contains(t, leaves, "@bob:example.com from !two:elsewhere")

	hs.people = append(hs.people, "@bob:example.com")
	require.NoError(t, p.processMatrixEvent(inviteTo("!three:elsewhere", adaAccount, "@alice:elsewhere", true)))
	require.NoError(t, p.processMatrixEvent(inviteTo("!three:elsewhere", "@bob:example.com", "@alice:elsewhere", true)))
	assert.Len(t, w.channels, 2)
	assert.False(t, w.members[private.Id+" mm-bob"])
	assert.Equal(t, "!two:elsewhere", p.roomIDForChannel(private.Id), "the conversation of two goes on as before")
}

// Someone whose accounts are linked can be let into the Matrix room of a private
// conversation; that must not open the channel to them in Mattermost.
func TestJoiningTheRoomWithALinkedAccountDoesNotOpenTheChannel(t *testing.T) {
	p, hs, _, w := matrixDMFixture(t)
	require.NoError(t, p.kvstore.Set(dmConsentKeyPrefix+"mm-ada", []byte("1")))
	hs.people = []string{"@alice:elsewhere", adaAccount}
	require.NoError(t, p.processMatrixEvent(inviteTo("!two:elsewhere", adaAccount, "@alice:elsewhere", true)))
	channel := w.only(t)
	_, err := p.identity().linkAccounts("mm-bob", "@bob:elsewhere")
	require.NoError(t, err)

	bob := "@bob:elsewhere"
	require.NoError(t, p.processMatrixEvent(MatrixEvent{Type: "m.room.member", EventID: "$join", RoomID: "!two:elsewhere", Sender: bob, StateKey: &bob, Content: map[string]any{"membership": "join"}}))
	assert.False(t, w.members[channel.Id+" mm-bob"])
	assert.True(t, w.members[channel.Id+" mm-ada"])
}

func TestTurningDirectMessagesOffEndsTheConversationForBothSides(t *testing.T) {
	p, hs, _, w := matrixDMFixture(t)
	_, err := p.DirectMessages("mm-ada", "on")
	require.NoError(t, err)
	require.NoError(t, p.processMatrixEvent(inviteTo("!one:elsewhere", adaAccount, "@alice:elsewhere", true)))
	channel := w.only(t)

	_, err = p.DirectMessages("mm-ada", "off")
	require.NoError(t, err)
	assert.Empty(t, p.roomIDForChannel(channel.Id))
	_, leaves := hs.joinsAndLeaves()
	assert.Contains(t, leaves, adaAccount+" from !one:elsewhere")
}

func TestStartingADirectMessageFromMattermost(t *testing.T) {
	p, hs, _, w := matrixDMFixture(t)
	answer, err := p.DirectMessages("mm-ada", "@alice:elsewhere")
	require.NoError(t, err)
	channel := w.only(t)
	assert.Contains(t, answer, "~"+channel.Name)
	require.Len(t, hs.createdRooms, 1)
	assert.Equal(t, true, hs.createdRooms[0]["is_direct"])
	assert.ElementsMatch(t, []any{adaAccount, "@alice:elsewhere"}, hs.createdRooms[0]["invite"])
	assert.Equal(t, "!dm:example.com", p.roomIDForChannel(channel.Id))
	assert.False(t, p.dmConsent("mm-ada"), "writing to one person does not let everyone write back")

	answer, err = p.DirectMessages("mm-ada", "@alice:elsewhere")
	require.NoError(t, err)
	assert.Contains(t, answer, "already have a conversation")
	assert.Len(t, hs.createdRooms, 1)

	for _, wrong := range []string{"@alice", "@bob:example.com", p.BridgeBotUserID()} {
		_, err = p.DirectMessages("mm-ada", wrong)
		require.Error(t, err, wrong)
	}
}
