package main

import (
	"strings"

	"github.com/mattermost/mattermost/server/public/model"
)

// "/me waves" is an action in both worlds. Mattermost stores it as a post of
// type "me" whose text is wrapped in asterisks, with the bare text in the
// "message" prop; Matrix has the message type m.emote.

const (
	msgTypeText  = "m.text"
	msgTypeEmote = "m.emote"
	emoteProp    = "message"
)

// matrixMsgType is the Matrix message type a post's text is sent as.
func matrixMsgType(post *model.Post) string {
	if post.Type == model.PostTypeMe {
		return msgTypeEmote
	}
	return msgTypeText
}

// emoteText is the bare action of a "/me" post.
func emoteText(post *model.Post) string {
	text := strings.TrimSpace(post.Message)
	if len(text) > 2 && strings.HasPrefix(text, "*") && strings.HasSuffix(text, "*") {
		return text[1 : len(text)-1]
	}
	return text
}

// isMatrixEmote reports whether a message event is an action.
func isMatrixEmote(content map[string]any) bool {
	msgType, _ := content["msgtype"].(string)
	return msgType == msgTypeEmote
}

// setEmote writes an action into a post the way Mattermost's /me does.
func setEmote(post *model.Post, text string) {
	post.Type = model.PostTypeMe
	post.Message = "*" + text + "*"
	post.AddProp(emoteProp, text)
}
