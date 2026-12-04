package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Submission proof needs identities from every fetched item, but content only
// from tracked user messages. Other history consumers keep threadItemEntry.
type submissionItemEntry struct {
	TurnID string               `json:"turnId"`
	Item   *submissionProofItem `json:"item"`
}

type submissionProofItem struct {
	ID       any             `json:"id"`
	Type     any             `json:"type"`
	ClientID any             `json:"clientId"`
	Content  json.RawMessage `json:"content"`
	full     map[string]any
}

func (item *submissionProofItem) userMessageText() (string, error) {
	if item.full != nil {
		return userMessageText(item.full)
	}
	var content any
	if len(item.Content) != 0 {
		if err := json.Unmarshal(item.Content, &content); err != nil {
			return "", err
		}
	}
	return userMessageText(map[string]any{"content": content})
}

type submissionItemPage struct {
	Data       *[]submissionItemEntry `json:"data"`
	NextCursor *string                `json:"nextCursor"`
}

func (page *submissionItemPage) decode(data []byte) error {
	// Select the compatibility representation before the one ordinary JSON
	// decode. Maps treat key case and ignored overflowing floats differently
	// from structs. Both paths still validate the complete response document.
	if submissionItemNeedsFullDecode(data) {
		var full struct {
			Data       *[]threadItemEntry `json:"data"`
			NextCursor *string            `json:"nextCursor"`
		}
		if err := json.Unmarshal(data, &full); err != nil {
			return err
		}
		page.NextCursor = full.NextCursor
		page.Data = nil
		if full.Data != nil {
			entries := make([]submissionItemEntry, len(*full.Data))
			for i, entry := range *full.Data {
				entries[i].TurnID = entry.TurnID
				if entry.Item != nil {
					entries[i].Item = &submissionProofItem{ID: entry.Item["id"], Type: entry.Item["type"], ClientID: entry.Item["clientId"], full: entry.Item}
				}
			}
			page.Data = &entries
		}
		return nil
	}
	return json.Unmarshal(data, page)
}

// This only selects the compatibility decoder for valid JSON; it does not
// parse or validate a document. Strings, including numeric-looking text, are
// skipped without allocating their contents.
func submissionItemNeedsFullDecode(data []byte) bool {
	for i := 0; i < len(data); {
		switch {
		case data[i] == '"':
			i++
			start := i
			escaped := false
			for i < len(data) {
				if data[i] == '\\' {
					escaped = true
					i += 2
				} else if data[i] == '"' {
					i++
					break
				} else {
					i++
				}
			}
			end := i - 1
			j := i
			for j < len(data) && (data[j] == ' ' || data[j] == '\n' || data[j] == '\r' || data[j] == '\t') {
				j++
			}
			if j < len(data) && data[j] == ':' {
				// Maps use exact decoded keys, unlike struct case folding.
				// Escaped keys and case aliases use the unchanged map path.
				if escaped {
					return true
				}
				key := string(data[start:end])
				for _, exact := range []string{"id", "type", "clientId", "content"} {
					if key != exact && strings.EqualFold(key, exact) {
						return true
					}
				}
			}
		case data[i] == '-' || data[i] >= '0' && data[i] <= '9':
			start := i
			for i < len(data) && (data[i] >= '0' && data[i] <= '9' || data[i] == '-' || data[i] == '+' || data[i] == '.' || data[i] == 'e' || data[i] == 'E') {
				i++
			}
			if _, err := strconv.ParseFloat(string(data[start:i]), 64); err != nil {
				return true
			}
		default:
			i++
		}
	}
	return false
}

func (c *Client) walkSubmissionItems(ctx context.Context, threadID string, visit func(submissionItemEntry) (bool, error)) error {
	walk := newThreadItemWalk()
	for {
		params := map[string]any{"threadId": threadID, "limit": 100, "sortDirection": "desc"}
		if walk.cursor != "" {
			params["cursor"] = walk.cursor
		}
		var page submissionItemPage
		if err := c.Request(ctx, "thread/items/list", params, &page); err != nil {
			return err
		}
		if page.Data == nil {
			return errors.New("thread/items/list returned no data")
		}
		seen := make(map[string]struct{}, len(*page.Data))
		for _, entry := range *page.Data {
			if entry.TurnID == "" || entry.Item == nil || stringValue(entry.Item.ID) == "" {
				return errors.New("thread/items/list returned an invalid item entry")
			}
			id := stringValue(entry.Item.ID)
			_, duplicate := seen[id]
			_, previous := walk.seenIDs[id]
			if duplicate || previous {
				return fmt.Errorf("thread/items/list repeated item %q", id)
			}
			seen[id] = struct{}{}
		}
		if page.NextCursor != nil {
			if *page.NextCursor == "" || len(*page.Data) == 0 {
				return errors.New("thread/items/list returned an empty pagination cursor or page")
			}
			if _, exists := walk.seenCursors[*page.NextCursor]; exists {
				return errors.New("thread/items/list repeated a pagination cursor")
			}
		}
		for _, entry := range *page.Data {
			stop, err := visit(entry)
			if err != nil || stop {
				return err
			}
		}
		for id := range seen {
			walk.seenIDs[id] = struct{}{}
		}
		walk.cursor = ""
		if page.NextCursor == nil {
			return nil
		}
		walk.cursor = *page.NextCursor
		walk.seenCursors[walk.cursor] = struct{}{}
	}
}
