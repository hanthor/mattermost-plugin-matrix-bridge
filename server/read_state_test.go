package main

import (
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/store/kvstore"
)

func TestReadingInMatrixMarksTheChannelRead(t *testing.T) {
	latest := &model.Post{Id: "latest", CreateAt: 1000}
	list := &model.PostList{Order: []string{"join", "latest", "older"}, Posts: map[string]*model.Post{
		"join": {Id: "join", CreateAt: 2000, Type: model.PostTypeJoinChannel}, "latest": latest, "older": {Id: "older", CreateAt: 500},
	}}
	for name, tc := range map[string]struct {
		event  string
		viewed int64
		want   bool
	}{
		"the latest message":                {"$latest", 0, true},
		"an earlier message":                {"$older", 0, false},
		"a reaction after the last message": {"$reaction", 0, true},
		"already read here":                 {"$latest", 1000, false},
	} {
		t.Run(name, func(t *testing.T) {
			hs := newFakeSynapse(t)
			hs.events = map[string]map[string]any{
				"$older": {"origin_server_ts": 500}, "$reaction": {"origin_server_ts": 1500, "content": map[string]any{}},
			}
			p, api := newMirrorTestBridge(t, hs, &model.User{Id: "mm-ada", Username: "ada"})
			require.NoError(t, p.kvstore.Set(kvstore.BuildMatrixEventPostKey("$latest"), []byte("latest")))
			require.NoError(t, p.kvstore.Set(kvstore.BuildMatrixEventPostKey("$older"), []byte("older")))
			require.NoError(t, p.kvstore.Set(kvstore.BuildChannelMappingKey("ch"), []byte("!room:example.com")))
			api.On("GetPostsForChannel", "ch", 0, mock.Anything).Return(list, nil)
			api.On("GetChannelMember", "ch", "mm-ada").Return(&model.ChannelMember{LastViewedAt: tc.viewed}, nil)
			marked := false
			p.markRead = func(user *model.User, channelID string) error {
				marked = user.Id == "mm-ada" && channelID == "ch"
				return nil
			}
			require.NoError(t, p.markReadFromMatrix("mm-ada", "ch", "!room:example.com", tc.event))
			assert.Equal(t, tc.want, marked)
		})
	}
}

func TestOnlyReceiptsOfLinkedPeopleForTheRoomItselfCount(t *testing.T) {
	hs := newFakeSynapse(t)
	p, api := newMirrorTestBridge(t, hs, &model.User{Id: "mm-ada", Username: "ada"})
	p.configuration.EnableRealtime = true
	require.NoError(t, p.kvstore.Set(kvstore.BuildRoomMappingKey("!room:example.com"), []byte("ch")))
	require.NoError(t, p.kvstore.Set(kvstore.BuildMatrixEventPostKey("$e"), []byte("latest")))
	_, err := p.identity().linkAccounts("mm-ada", "@ada:elsewhere")
	require.NoError(t, err)
	api.On("GetPostsForChannel", "ch", 0, mock.Anything).Return(&model.PostList{Order: []string{"latest"}, Posts: map[string]*model.Post{"latest": {Id: "latest", CreateAt: 9}}}, nil)
	api.On("GetChannelMember", "ch", "mm-ada").Return(&model.ChannelMember{}, nil)
	marked := make(chan string, 4)
	p.markRead = func(user *model.User, _ string) error { marked <- user.Id; return nil }

	receipt := func(user string, detail map[string]any) MatrixEvent {
		return MatrixEvent{Type: "m.receipt", RoomID: "!room:example.com", Content: map[string]any{"$e": map[string]any{"m.read": map[string]any{user: detail}}}}
	}
	require.NoError(t, p.processEphemeralEvent(receipt("@stranger:elsewhere", map[string]any{})))
	require.NoError(t, p.processEphemeralEvent(receipt("@ada:elsewhere", map[string]any{"thread_id": "$thread"})))
	p.configuration.EnableRealtime = false
	require.NoError(t, p.processEphemeralEvent(receipt("@ada:elsewhere", map[string]any{})))
	select {
	case who := <-marked:
		t.Fatalf("nothing should have been marked, got %s", who)
	case <-time.After(100 * time.Millisecond):
	}

	p.configuration.EnableRealtime = true
	require.NoError(t, p.processEphemeralEvent(receipt("@ada:elsewhere", map[string]any{"thread_id": "main"})))
	select {
	case who := <-marked:
		assert.Equal(t, "mm-ada", who)
	case <-time.After(5 * time.Second):
		t.Fatal("the channel was not marked as read")
	}
}
