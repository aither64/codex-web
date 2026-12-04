package codex

import (
	"context"
	"errors"
)

// MessageIdentity is native history evidence, not a submission receipt or proof
// of the options under which a message was submitted.
type MessageIdentity struct {
	TurnID string
	ItemID string
}

// FindMessageIdentity reads every native item page to prove absence or a unique
// client-correlated user message with the exact canonical text. It never imports
// a receipt, changes options, loads a thread, or constructs display transcripts.
func (c *Client) FindMessageIdentity(ctx context.Context, threadID, clientID, text string) (MessageIdentity, bool, error) {
	if threadID == "" || clientID == "" {
		return MessageIdentity{}, false, errors.New("message lookup requires thread and client identities")
	}
	var identity MessageIdentity
	found := false
	err := c.walkThreadItems(ctx, threadID, func(entry threadItemEntry) (bool, error) {
		if stringValue(entry.Item["type"]) != "userMessage" || stringValue(entry.Item["clientId"]) != clientID {
			return false, nil
		}
		canonical, err := userMessageText(entry.Item)
		if err != nil {
			return false, err
		}
		current := MessageIdentity{TurnID: entry.TurnID, ItemID: stringValue(entry.Item["id"])}
		if canonical != text || (found && identity != current) {
			return false, errors.New("native message identity is malformed or conflicting")
		}
		identity, found = current, true
		return false, nil
	})
	if err != nil {
		return MessageIdentity{}, false, err
	}
	return identity, found, nil
}
