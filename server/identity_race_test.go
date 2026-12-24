package main

import (
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// Someone who joins a room and links their account right away does so while the
// bridge is still creating a stand-in for them. The link must win.
func TestLinkingWhileTheStandInIsCreatedKeepsTheLink(t *testing.T) {
	p, api := newMirrorTestBridge(t, newFakeSynapse(t), &model.User{Id: "mm-ada", Username: "ada"})
	remote := "matrix"
	standIn := &model.User{Id: "stand-in", Username: "matrix:ada", RemoteId: &remote}
	api.On("GetUserByUsername", mock.Anything).Return(nil, &model.AppError{Message: "none"}).Maybe()
	api.On("CreateUser", mock.Anything).Run(func(mock.Arguments) {
		_, err := p.identity().linkAccounts("mm-ada", "@ada:elsewhere")
		require.NoError(t, err)
	}).Return(standIn, nil)
	api.On("UpdateUserActive", "stand-in", false).Return(nil).Maybe()

	id, err := p.matrixToMattermostBridge.getOrCreateMattermostUser("@ada:elsewhere", "")
	require.NoError(t, err)
	assert.Equal(t, "mm-ada", id)
	link, ok := p.identity().LinkForMatrixUser("@ada:elsewhere")
	require.True(t, ok, "the link is still there")
	assert.Equal(t, "mm-ada", link.MattermostUserID)
	api.AssertCalled(t, "UpdateUserActive", "stand-in", false)
}
