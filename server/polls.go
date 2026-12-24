package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/pkg/errors"
)

// Polls started in Matrix (MSC3381) can be answered from both sides. The post
// shows the question, the options and the running tally. People in Matrix vote
// in their client; people in Mattermost react to the post with an option's
// number, and the bridge votes in the room as their account.

const (
	pollResponseStable = "m.poll.response"
	pollResponse       = "org.matrix.msc3381.poll.response"
	pollEndStable      = "m.poll.end"
	pollEnd            = "org.matrix.msc3381.poll.end"

	pollKeyPrefix  = "poll_"
	pollPostProp   = "matrix_poll" // set on the post, so other reactions cost no lookup
	maxPollAnswers = 20            // the limit in MSC3381
)

// pollEmoji are the Mattermost names of the number emoji, in option order.
var pollEmoji = []string{"one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "keycap_ten"}

type pollAnswer struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type pollVote struct {
	Answers []string `json:"answers"`
	At      int64    `json:"at"`
}

type pollState struct {
	EventID   string              `json:"event_id"`
	PostID    string              `json:"post_id"`
	Creator   string              `json:"creator"`
	Question  string              `json:"question"`
	Answers   []pollAnswer        `json:"answers"`
	Max       int                 `json:"max"`
	Disclosed bool                `json:"disclosed"`
	Votes     map[string]pollVote `json:"votes"` // by Matrix user ID
	EndedAt   int64               `json:"ended_at,omitempty"`
}

// parsePoll reads a poll start event, in the stable or unstable form.
func parsePoll(content map[string]any) (*pollState, bool) {
	poll, _ := content[pollStartUnstable].(map[string]any)
	if poll == nil {
		poll, _ = content[pollStartStable].(map[string]any)
	}
	if poll == nil {
		return nil, false
	}
	question, _ := poll["question"].(map[string]any)
	st := &pollState{Question: extensibleText(question), Max: 1, Votes: map[string]pollVote{}}
	if st.Question == "" {
		return nil, false
	}
	kind, _ := poll["kind"].(string)
	st.Disclosed = strings.HasSuffix(kind, ".disclosed")
	if n, ok := poll["max_selections"].(float64); ok && n > 1 {
		st.Max = int(min(n, maxPollAnswers))
	}
	answers, _ := poll["answers"].([]any)
	for _, a := range answers {
		am, _ := a.(map[string]any)
		text := extensibleText(am)
		if text == "" {
			continue
		}
		id, _ := am["id"].(string)
		if id == "" {
			id, _ = am["m.id"].(string)
		}
		if st.Answers = append(st.Answers, pollAnswer{ID: id, Text: text}); len(st.Answers) == maxPollAnswers {
			break
		}
	}
	return st, true
}

// extensibleText reads the plain text of an extensible-events block.
func extensibleText(m map[string]any) string {
	for _, key := range []string{"org.matrix.msc1767.text", "m.text", "body"} {
		if s, ok := m[key].(string); ok && s != "" {
			return s
		}
		if arr, ok := m[key].([]any); ok && len(arr) > 0 {
			if first, ok := arr[0].(map[string]any); ok {
				if s, ok := first["body"].(string); ok && s != "" {
					return s
				}
			}
		}
	}
	return ""
}

// tally counts the votes per answer ID and the people who voted.
func (st *pollState) tally() (counts map[string]int, voters int) {
	counts = map[string]int{}
	for _, v := range st.Votes {
		if len(v.Answers) > 0 {
			voters++
		}
		for _, id := range v.Answers {
			counts[id]++
		}
	}
	return counts, voters
}

// text is the post for the poll as it stands.
func (st *pollState) text() string {
	counts, voters := st.tally()
	show := st.EndedAt > 0 || (st.Disclosed && voters > 0)
	best := 0
	for _, n := range counts {
		best = max(best, n)
	}
	var sb strings.Builder
	sb.WriteString("📊 **" + st.Question + "**")
	for i, a := range st.Answers {
		fmt.Fprintf(&sb, "\n%d. %s", i+1, a.Text)
		if !show {
			continue
		}
		n := counts[a.ID]
		fmt.Fprintf(&sb, " — %s", countOf(n, "vote", "votes"))
		if st.EndedAt > 0 && n > 0 && n == best {
			sb.WriteString(" 🏆")
		}
	}
	if st.EndedAt > 0 {
		fmt.Fprintf(&sb, "\n\n_The poll has ended. %s voted._", countOf(voters, "person", "people"))
		return sb.String()
	}
	sb.WriteString("\n\n_")
	if voters > 0 {
		sb.WriteString(countOf(voters, "person", "people") + " voted. ")
	}
	sb.WriteString("To vote, react with the number of your choice")
	if st.Max > 1 {
		fmt.Fprintf(&sb, " (up to %d)", st.Max)
	}
	sb.WriteString(".")
	if len(st.Answers) > len(pollEmoji) {
		fmt.Fprintf(&sb, " Options after %d can only be chosen in Matrix.", len(pollEmoji))
	}
	if !st.Disclosed {
		sb.WriteString(" Results are shown when the poll ends.")
	}
	sb.WriteString("_")
	return sb.String()
}

// valid keeps the selections that count: known answers, once each, up to the
// poll's limit.
func (st *pollState) valid(selected []string) []string {
	out := []string{}
	for _, id := range selected {
		known := false
		for _, a := range st.Answers {
			known = known || a.ID == id
		}
		for _, have := range out {
			known = known && have != id
		}
		if known && len(out) < st.Max {
			out = append(out, id)
		}
	}
	return out
}

func (p *Plugin) loadPoll(eventID string) *pollState {
	data, err := p.kvstore.Get(inboxKey(pollKeyPrefix, eventID))
	if err != nil || len(data) == 0 {
		return nil
	}
	st := &pollState{}
	if json.Unmarshal(data, st) != nil {
		return nil
	}
	if st.Votes == nil {
		st.Votes = map[string]pollVote{}
	}
	return st
}

// savePoll stores the poll and shows its new state in the post.
func (p *Plugin) savePoll(st *pollState) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := p.kvstore.Set(inboxKey(pollKeyPrefix, st.EventID), data); err != nil {
		return errors.Wrap(err, "could not store a poll")
	}
	post, appErr := p.API.GetPost(st.PostID)
	if appErr != nil || post == nil || post.DeleteAt != 0 {
		return nil // deleted in Mattermost
	}
	text := truncateForMattermost(st.text(), maxPostRunes)
	if post.Message == text {
		return nil
	}
	post.Message = text
	if _, appErr := p.API.UpdatePost(post); appErr != nil {
		return errors.Wrap(appErr, "could not update a poll's post")
	}
	return nil
}

// handlePollEvent handles a poll's start, votes and end from Matrix.
func (p *Plugin) handlePollEvent(event MatrixEvent, channelID string) error {
	if isPollStart(event.Type) {
		return p.handlePollStart(event, channelID)
	}
	target := relatedEventID(event.Content)
	if target == "" {
		return nil
	}
	p.pollMu.Lock()
	defer p.pollMu.Unlock()
	st := p.loadPoll(target)
	if st == nil || st.EndedAt > 0 {
		return nil
	}
	switch event.Type {
	case pollResponse, pollResponseStable:
		if st.Votes[event.Sender].At > event.Timestamp {
			return nil // an older vote arriving late
		}
		st.Votes[event.Sender] = pollVote{Answers: st.valid(pollSelections(event.Content)), At: event.Timestamp}
	case pollEnd, pollEndStable:
		if event.Sender != st.Creator && !p.mayRedact(event.RoomID, event.Sender) {
			return nil
		}
		st.EndedAt = event.Timestamp
	}
	return p.savePoll(st)
}

func (p *Plugin) handlePollStart(event MatrixEvent, channelID string) error {
	target := event.EventID
	content := event.Content
	if rel, _ := content["m.relates_to"].(map[string]any); rel["rel_type"] == "m.replace" {
		// An edited poll: same post, new question or options.
		target, _ = rel["event_id"].(string)
		content, _ = content["m.new_content"].(map[string]any)
		st, ok := parsePoll(content)
		if !ok {
			return nil
		}
		p.pollMu.Lock()
		defer p.pollMu.Unlock()
		old := p.loadPoll(target)
		if old == nil || old.EndedAt > 0 || old.Creator != event.Sender {
			return nil
		}
		st.EventID, st.PostID, st.Creator = old.EventID, old.PostID, old.Creator
		for who, v := range old.Votes {
			st.Votes[who] = pollVote{Answers: st.valid(v.Answers), At: v.At}
		}
		return p.savePoll(st)
	}

	st, ok := parsePoll(content)
	if !ok {
		return nil
	}
	asMessage := event
	asMessage.Type = "m.room.message"
	if err := p.matrixToMattermostBridge.syncMatrixMessageToMattermost(asMessage, channelID); err != nil {
		return err
	}
	postID := p.matrixToMattermostBridge.getPostIDFromMatrixEvent(target, channelID)
	if postID == "" {
		return nil
	}
	p.pollMu.Lock()
	defer p.pollMu.Unlock()
	if p.loadPoll(target) != nil {
		return nil // a replayed event
	}
	st.EventID, st.PostID, st.Creator = target, postID, event.Sender
	return p.savePoll(st)
}

// relatedEventID is the event a poll response or end refers to.
func relatedEventID(content map[string]any) string {
	rel, _ := content["m.relates_to"].(map[string]any)
	id, _ := rel["event_id"].(string)
	return id
}

// pollSelections reads the chosen answers of a vote.
func pollSelections(content map[string]any) []string {
	raw, _ := content["m.selections"].([]any)
	if raw == nil {
		for _, key := range []string{pollResponse, pollResponseStable} {
			if block, _ := content[key].(map[string]any); block != nil {
				raw, _ = block["answers"].([]any)
				break
			}
		}
	}
	var out []string
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// mayRedact reports whether a Matrix user may remove other people's messages,
// which is also what ending someone else's poll takes.
func (p *Plugin) mayRedact(roomID, matrixUserID string) bool {
	levels, err := p.matrixClient.GetPowerLevels(roomID)
	if err != nil {
		return false
	}
	need, have := 50.0, 0.0
	if v, ok := levels["redact"].(float64); ok {
		need = v
	}
	if v, ok := levels["users_default"].(float64); ok {
		have = v
	}
	if users, ok := levels["users"].(map[string]any); ok {
		if v, ok := users[matrixUserID].(float64); ok {
			have = v
		}
	}
	return have >= need
}

// votePoll turns a number reaction on a poll into a vote. It reports whether
// the reaction was one; any other reaction is relayed as usual.
func (p *Plugin) votePoll(reaction *model.Reaction, channelID string) (bool, error) {
	option := -1
	for i, name := range pollEmoji {
		if name == reaction.EmojiName {
			option = i
		}
	}
	if option < 0 {
		return false, nil
	}
	post, appErr := p.API.GetPost(reaction.PostId)
	if appErr != nil || post == nil || post.Props[pollPostProp] != true {
		return false, nil
	}
	user, appErr := p.API.GetUser(reaction.UserId)
	if appErr != nil || user == nil || user.IsRemote() {
		return false, nil
	}
	eventID, _ := post.Props[p.historyEventKey()].(string)

	p.pollMu.Lock()
	defer p.pollMu.Unlock()
	st := p.loadPoll(eventID)
	if st == nil || st.EndedAt > 0 || option >= len(st.Answers) {
		return false, nil
	}
	selected, err := p.pollReactions(st, reaction.UserId)
	if err != nil {
		return true, err
	}

	bridge := p.mattermostToMatrixBridge
	account, sender, _, err := bridge.resolveSender(reaction.UserId)
	if err != nil {
		return true, errors.Wrap(err, "could not find the account to vote with")
	}
	if previous, voted := st.Votes[account]; strings.Join(previous.Answers, "\n") == strings.Join(selected, "\n") && (voted || len(selected) == 0) {
		return true, nil
	}
	roomID, err := bridge.GetMatrixRoomID(channelID)
	if err != nil || roomID == "" {
		return true, err
	}
	if roomID, err = p.matrixClient.ResolveRoomAlias(roomID); err != nil {
		return true, errors.Wrap(err, "could not find the poll's room")
	}
	if err := bridge.ensureSenderInRoom(sender, account, roomID, reaction.UserId); err != nil {
		return true, errors.Wrap(err, "could not join the poll's room")
	}
	if _, err := sender.SendPollResponse(roomID, st.EventID, selected, account); err != nil {
		return true, errors.Wrap(err, "could not send a vote")
	}
	st.Votes[account] = pollVote{Answers: selected, At: model.GetMillis()}
	return true, p.savePoll(st)
}

// pollReactions reads a person's vote from the number reactions they have on
// the post now. With more than the poll allows, the latest ones count.
func (p *Plugin) pollReactions(st *pollState, userID string) ([]string, error) {
	reactions, appErr := p.API.GetReactions(st.PostID)
	if appErr != nil {
		return nil, errors.Wrap(appErr, "could not read the reactions on a poll")
	}
	var mine []*model.Reaction
	for _, r := range reactions {
		if r.UserId == userID && r.DeleteAt == 0 {
			mine = append(mine, r)
		}
	}
	sort.SliceStable(mine, func(i, j int) bool { return mine[i].CreateAt > mine[j].CreateAt })
	chosen := map[int]bool{}
	for _, r := range mine {
		for i, name := range pollEmoji {
			if name == r.EmojiName && i < len(st.Answers) && len(chosen) < st.Max {
				chosen[i] = true
			}
		}
	}
	out := []string{}
	for i, a := range st.Answers {
		if chosen[i] {
			out = append(out, a.ID)
		}
	}
	return out, nil
}
