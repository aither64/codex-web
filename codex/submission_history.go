package codex

import "encoding/json"

type threadItemPage struct {
	Data       *[]threadItemEntry `json:"data"`
	NextCursor *string            `json:"nextCursor"`
}

// Submission verification needs every item identity for pagination validation,
// but only user-message fields for its receipt proof. Leave other bodies as raw
// JSON to avoid unescaping and allocating their full transcript representation.
// Keep item keys in a map: struct decoding would accept case-insensitive aliases
// that the receipt proof and duplicate-item validation have never recognized.
// This is a fresh native read, with the same page validation as full item reads.
type submissionItemPage struct {
	Data *[]struct {
		TurnID string                     `json:"turnId"`
		Item   map[string]json.RawMessage `json:"item"`
	} `json:"data"`
	NextCursor *string `json:"nextCursor"`
}

func (page submissionItemPage) itemPage() (threadItemPage, error) {
	result := threadItemPage{NextCursor: page.NextCursor}
	if page.Data == nil {
		return result, nil
	}
	entries := make([]threadItemEntry, len(*page.Data))
	for i, entry := range *page.Data {
		entries[i].TurnID = entry.TurnID
		if entry.Item != nil {
			item := make(map[string]any, 4)
			for _, key := range []string{"id", "type", "clientId", "content"} {
				if raw, ok := entry.Item[key]; ok {
					var value any
					if err := json.Unmarshal(raw, &value); err != nil {
						return threadItemPage{}, err
					}
					item[key] = value
				}
			}
			entries[i].Item = item
		}
	}
	result.Data = &entries
	return result, nil
}
