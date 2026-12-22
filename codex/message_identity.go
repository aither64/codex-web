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

// A record holds only identity and canonical text digest, never tool output or
// a receipt. Conflicts for other client IDs do not affect an unrelated lookup.
type messageIdentityRecord struct {
	identity   MessageIdentity
	textDigest string
	invalid    bool
}

func (hint *sendDiscovery) visit(match *sentMessageMatch, entry threadItemEntry, clientID, text string) (bool, error) {
	if hint.identities != nil {
		hint.indexMessageIdentity(entry)
	}
	if hint.key.identities {
		return false, nil
	}
	return match.visit(entry, clientID, text)
}

func (hint *sendDiscovery) indexMessageIdentity(entry threadItemEntry) {
	id := stringValue(entry.Item["clientId"])
	if stringValue(entry.Item["type"]) != "userMessage" || id == "" {
		return
	}
	canonical, err := userMessageText(entry.Item)
	record := messageIdentityRecord{
		identity:   MessageIdentity{TurnID: entry.TurnID, ItemID: stringValue(entry.Item["id"])},
		textDigest: queueTextDigest(canonical), invalid: err != nil,
	}
	if previous, found := hint.identities[id]; found && previous != record {
		record.invalid = true
	}
	hint.identities[id] = record
}

// The caller holds the queue lock. A previously indexed ID still needs its
// exact walk. A candidate miss borrows the shared proof to refresh the head
// and match a newly appended input and its neighbor.
func (c *Client) takeIndexedAbsence(threadID string, key sendDiscoveryKey) *sendDiscovery {
	hint := c.takeSendDiscovery(threadID, sendDiscoveryKey{identities: true}, true)
	if hint == nil {
		return nil
	}
	if _, present := hint.identities[key.clientID]; present {
		c.saveSendDiscovery(threadID, hint)
		return nil
	}
	return hint
}

// FindMessageIdentityResumable has FindMessageIdentity's read-only semantics,
// with a disposable per-thread index shared by all client-ID lookups. It requires
// a locally accessible persisted rollout. Each call validates the source and
// refreshes native pages through the previous head, catching appended messages.
// Cancellation retains validated pages; incomplete proof never means absence.
func (c *Client) FindMessageIdentityResumable(ctx context.Context, threadID, clientID, text string) (MessageIdentity, bool, error) {
	if threadID == "" || clientID == "" {
		return MessageIdentity{}, false, errors.New("message lookup requires thread and client identities")
	}
	lock := c.queueUpdateLock(threadID)
	if err := lock.LockContext(ctx); err != nil {
		return MessageIdentity{}, false, err
	}
	defer lock.Unlock()
	hint, err := c.discoverSendHistory(ctx, threadID, "", "", sendDiscoveryKey{identities: true}, false)
	if err != nil {
		return MessageIdentity{}, false, err
	}
	c.saveSendDiscovery(threadID, hint)
	record, found := hint.identities[clientID]
	if found && (record.invalid || record.textDigest != queueTextDigest(text)) {
		return MessageIdentity{}, false, errors.New("native message identity is malformed or conflicting")
	}
	return record.identity, found, nil
}
