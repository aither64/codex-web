package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestSubmissionHistoryPageValidation(t *testing.T) {
	const item = `{"turnId":"turn","item":{"id":"item","type":"commandExecution","aggregatedOutput":"discard me"}}`
	for _, test := range []struct{ name, first, second, want string }{
		{"valid", `{"data":[` + item + `],"nextCursor":"older"}`, `{"data":[{"turnId":"turn","item":{"id":"user","type":"userMessage","clientId":"message","content":[{"type":"text","text":"hello"}]}}]}`, ""},
		{"missing data", `{}`, "", "returned no data"},
		{"null data", `{"data":null}`, "", "returned no data"},
		{"null item", `{"data":[{"turnId":"turn","item":null}]}`, "", "invalid item entry"},
		{"missing turn", `{"data":[{"item":{"id":"item"}}]}`, "", "invalid item entry"},
		{"missing id", `{"data":[{"turnId":"turn","item":{}}]}`, "", "invalid item entry"},
		{"invalid id", `{"data":[{"turnId":"turn","item":{"id":4}}]}`, "", "invalid item entry"},
		{"duplicate in page", `{"data":[` + item + `,` + item + `]}`, "", "repeated item"},
		{"duplicate across pages", `{"data":[` + item + `],"nextCursor":"older"}`, `{"data":[` + item + `]}`, "repeated item"},
		{"empty cursor", `{"data":[` + item + `],"nextCursor":""}`, "", "empty pagination cursor or page"},
		{"empty page", `{"data":[],"nextCursor":"older"}`, "", "empty pagination cursor or page"},
		{"repeated cursor", `{"data":[` + item + `],"nextCursor":"older"}`, `{"data":[{"turnId":"turn","item":{"id":"second"}}],"nextCursor":"older"}`, "repeated a pagination cursor"},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
				if err := handshake(conn); err != nil {
					return err
				}
				for {
					request, err := readObject(conn)
					if err != nil {
						return nil
					}
					if request["method"] != "thread/items/list" {
						return fmt.Errorf("unexpected request: %v", request["method"])
					}
					params := request["params"].(map[string]any)
					if params["threadId"] != "root" || params["limit"] != float64(100) || params["sortDirection"] != "desc" {
						return fmt.Errorf("changed request: %v", params)
					}
					page := test.first
					if params["cursor"] != nil {
						if params["cursor"] != "older" {
							return fmt.Errorf("wrong cursor: %v", params)
						}
						page = test.second
					}
					if err := writeObject(conn, map[string]any{"id": request["id"], "result": json.RawMessage(page)}); err != nil {
						return nil
					}
				}
			})
			client := newTestClient(socket)
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for _, projected := range []bool{false, true} {
				walk := newThreadItemWalk()
				walk.submissionOnly = projected
				count := 0
				err := client.walkThreadItemPages(ctx, "root", walk, func(entry threadItemEntry) (bool, error) {
					count++
					if stringValue(entry.Item["type"]) == "commandExecution" {
						_, full := entry.Item["aggregatedOutput"]
						if full == projected {
							t.Errorf("projected=%v retained output=%v", projected, full)
						}
					}
					if stringValue(entry.Item["type"]) == "userMessage" {
						text, err := userMessageText(entry.Item)
						if err != nil || text != "hello" || entry.Item["clientId"] != "message" {
							t.Fatalf("lost message content: %v %v", entry, err)
						}
					}
					return false, nil
				})
				if test.want == "" {
					if err != nil || count != 2 {
						t.Fatalf("projected=%v count=%d error=%v", projected, count, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("projected=%v expected %q, got %v", projected, test.want, err)
				}
			}
		})
	}
}

func TestSubmissionHistoryRejectsInvalidMatchedContent(t *testing.T) {
	for _, content := range []any{nil, "text", []any{"text"}} {
		t.Run(fmt.Sprint(content), func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
				if err := handshake(conn); err != nil {
					return err
				}
				request, err := readObject(conn)
				if err != nil {
					return err
				}
				if request["method"] != "thread/items/list" {
					return fmt.Errorf("unexpected request: %v", request["method"])
				}
				return writeObject(conn, map[string]any{"id": request["id"], "result": map[string]any{"data": []any{map[string]any{"turnId": "turn", "item": map[string]any{"id": "item", "type": "userMessage", "clientId": "message", "content": content}}}}})
			})
			client := newTestClient(socket)
			defer client.Close()
			if err := client.recordQueueAttempt("root", "message", "hello"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := client.RequireSubmissionAttemptsResolved(ctx, "root"); err == nil || !strings.Contains(err.Error(), "invalid history") {
				t.Fatal("malformed history accepted", err)
			}
		})
	}
}

func TestSubmissionHistoryRequiresExactItemKeys(t *testing.T) {
	for _, wire := range []string{
		`{"data":[{"turnId":"turn","item":{"id":"item","type":"userMessage","ClientID":"message","content":[{"type":"text","text":"hello"}]}}]}`,
		`{"data":[{"turnId":"turn","item":{"ID":"item","type":"userMessage","clientId":"message","content":[{"type":"text","text":"hello"}]}}]}`,
		`{"data":[{"turnId":"turn","item":{"id":"item","Type":"userMessage","clientId":"message","content":[{"type":"text","text":"hello"}]}}]}`,
		`{"data":[{"turnId":"turn","item":{"id":"item","type":"userMessage","clientId":"message","Content":[{"type":"text","text":"hello"}]}}]}`,
		`{"data":[{"turnId":"turn","item":{"id":"item","ID":"different","type":"commandExecution"}},{"turnId":"turn","item":{"id":"item"}}]}`,
	} {
		t.Run(wire, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
				if err := handshake(conn); err != nil {
					return err
				}
				request, err := readObject(conn)
				if err != nil {
					return err
				}
				if request["method"] != "thread/items/list" {
					return fmt.Errorf("unexpected request: %v", request["method"])
				}
				return writeObject(conn, map[string]any{"id": request["id"], "result": json.RawMessage(wire)})
			})
			client := newTestClient(socket)
			defer client.Close()
			if err := client.recordQueueAttempt("root", "message", "hello"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := client.RequireSubmissionAttemptsResolved(ctx, "root"); err == nil {
				t.Fatal("alternate-case fields satisfied submission proof")
			}
		})
	}
}

func BenchmarkSubmissionHistoryPage(b *testing.B) {
	data := make([]any, 100)
	for i := range data {
		data[i] = map[string]any{"turnId": "turn", "item": map[string]any{"id": fmt.Sprint(i), "type": "commandExecution", "aggregatedOutput": strings.Repeat("tool output\n", 2000)}}
	}
	data[99] = map[string]any{"turnId": "turn", "item": map[string]any{"id": "user", "type": "userMessage", "clientId": "message", "content": []any{map[string]any{"type": "text", "text": "hello"}}}}
	wire, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		b.Fatal(err)
	}
	for _, projected := range []bool{false, true} {
		b.Run(fmt.Sprintf("projected=%v", projected), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(wire)))
			for b.Loop() {
				var page threadItemPage
				if projected {
					var projection submissionItemPage
					if err := json.Unmarshal(wire, &projection); err != nil {
						b.Fatal(err)
					}
					var err error
					page, err = projection.itemPage()
					if err != nil {
						b.Fatal(err)
					}
				} else if err := json.Unmarshal(wire, &page); err != nil {
					b.Fatal(err)
				}
				if page.Data == nil || len(*page.Data) != 100 {
					b.Fatal("incomplete page")
				}
			}
		})
	}
}
