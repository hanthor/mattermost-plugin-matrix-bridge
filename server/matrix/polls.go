package matrix

import (
	"github.com/pkg/errors"
)

// PollResponseType is the event a vote in a poll is sent as. Clients still use
// the MSC3381 names, so the bridge writes those (it reads both).
const PollResponseType = "org.matrix.msc3381.poll.response"

// SendPollResponse votes in a poll as one of the bridge's accounts (or the
// puppet this client is for). It replaces the account's earlier vote; no
// answers at all takes the vote back.
func (c *Client) SendPollResponse(roomID, pollEventID string, answers []string, userID string) (*SendEventResponse, error) {
	if c.asToken == "" {
		return nil, errors.New("application service token not configured")
	}
	if err := c.waitForRateLimit(c.messageLimiter, "Poll response"); err != nil {
		return nil, err
	}
	if answers == nil {
		answers = []string{}
	}
	return c.sendEventAsUser(roomID, PollResponseType, map[string]any{
		"m.relates_to":   map[string]any{"rel_type": "m.reference", "event_id": pollEventID},
		PollResponseType: map[string]any{"answers": answers},
	}, userID)
}
