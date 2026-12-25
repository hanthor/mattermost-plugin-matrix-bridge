package main

import (
	"github.com/pkg/errors"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/store/kvstore"
)

// MapUser connects a Mattermost person to a Matrix account on an
// administrator's word, without the code exchange of /matrix link. What they
// write in Matrix then posts as them. What they write in Mattermost is sent
// from that account when the homeserver lets the bridge act for it (its
// registration covers the account); sendsAs reports whether it does.
func (p *Plugin) MapUser(mattermostUserID, matrixUserID string) (sendsAs bool, err error) {
	if p.matrixClient == nil || p.mattermostToMatrixBridge == nil {
		return false, errors.New("the bridge is not connected to Matrix")
	}
	if matrixUserID == p.BridgeBotUserID() || p.extractMattermostUserIDFromGhost(matrixUserID) != "" {
		return false, errors.New("that is one of the bridge's own accounts")
	}
	if owner, ok := newMirrorStore(p.kvstore).AccountForMatrixUser(matrixUserID); ok && owner.MattermostUserID != mattermostUserID {
		return false, errors.New("that account belongs to someone else in Mattermost")
	}
	shadow := p.lookupMattermostUserForMatrixUser(matrixUserID)
	link, err := p.identity().linkAccounts(mattermostUserID, matrixUserID)
	if err != nil {
		return false, errors.Wrap(err, "could not save the connection")
	}
	p.retireShadowAccount(shadow, link.MattermostUserID)

	if p.getConfiguration().EnableMirrorMode || !p.matrixClient.CanActAs(matrixUserID) {
		return false, nil
	}
	key := kvstore.BuildGhostUserKey(mattermostUserID)
	if err := p.kvstore.Set(key, []byte(matrixUserID)); err != nil {
		return false, errors.Wrap(err, "could not save the account to send from")
	}
	// The stand-in used so far may be remembered in memory.
	if cache := p.mattermostToMatrixBridge.ghostUserCache; cache != nil {
		cache.Delete(key)
	}
	return true, nil
}
