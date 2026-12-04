package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
)

func TestSubmissionProjectionMapParity(t *testing.T) {
	cases := []string{
		`{}`, `{"data":null}`, `{"data":[]}`, `{"data":{}}`,
		`{"data":[null]}`, `{"data":[{"turnId":"t","item":null}]}`,
		`{"data":[{"turnId":7,"item":{"id":"i"}}]}`,
		`{"data":[{"turnId":"t","item":[]}]}`,
		`{"data":[{"turnId":"t","item":"wrong"}]}`,
		`{"data":[{"turnId":"t","item":{"id":4,"type":{},"clientId":[]}}]}`,
		`{"data":[{"turnId":"t","item":{"ID":"alias","Type":"userMessage","CLIENTID":"c","CONTENT":[]}}]}`,
		`{"data":[{"turnId":"t","item":{"id":"i","ID":"other","type":"agentMessage","content":7}}]}`,
		`{"data":[{"turnId":"t","item":{"\u0069d":"i","type":"userMessage","clientId":"c","content":[{"type":"text","text":"ok"}]}}]}`,
		`{"data":[{"turnId":"t","item":{"id":"i","type":"userMessage","clientId":"c","content":[{"type":"text","text":"first"}],"content":[{"type":"text","text":"last"}]}}]}`,
		`{"data":[{"turnId":"t","item":{"id":"first","type":"agentMessage"},"item":{"id":"last","clientId":{},"content":{}}}]}`,
		`{"data":[{"turnId":"t","item":{"id":"first"},"item":null,"item":{"type":"agentMessage"}}]}`,
		`{"data":[{"turnId":"t","item":{"id":"i","extra":{"nested":1e999}}}]}`,
		`{"data":[{"turnId":"t","item":{"id":"i","type":1e999}}]}`,
		`{"data":[{"turnId":"t","item":{"id":"i","content":[1e999]}}]}`,
		`{"extra":1e999,"data":[{"turnId":"t","item":{"id":"i"}}]}`,
		`{"data":[{"turnId":"t","item":{"id":"i","extra":"1e999 \\\" text"}}]}`,
		`{"data":[{"turnId":"t","item":{"id":"i","content":[{"type":"text","text":4}]}}],"nextCursor":5}`,
		`{"data":[{"turnId":"t","item":{"id":"i"}}],"data":[{"turnId":"u","item":{"type":"userMessage"}}]}`,
		`{"data":[{"turnId":"t","item":{"id":"i"}}]} trailing`,
	}
	for i, raw := range cases {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			var old struct {
				Data       *[]threadItemEntry `json:"data"`
				NextCursor *string            `json:"nextCursor"`
			}
			var projected submissionItemPage
			oldErr := json.Unmarshal([]byte(raw), &old)
			newErr := projected.decode([]byte(raw))
			if (oldErr == nil) != (newErr == nil) {
				t.Fatalf("decode acceptance differs: old=%v new=%v", oldErr, newErr)
			}
			if oldErr != nil {
				return
			}
			if !reflect.DeepEqual(old.NextCursor, projected.NextCursor) || (old.Data == nil) != (projected.Data == nil) {
				t.Fatal("envelope differs")
			}
			if old.Data == nil {
				return
			}
			if len(*old.Data) != len(*projected.Data) {
				t.Fatal("length differs")
			}
			for j, entry := range *old.Data {
				got := (*projected.Data)[j]
				if entry.TurnID != got.TurnID || (entry.Item == nil) != (got.Item == nil) {
					t.Fatal("entry shape differs")
				}
				if entry.Item == nil {
					continue
				}
				for _, pair := range [][2]any{{entry.Item["id"], got.Item.ID}, {entry.Item["type"], got.Item.Type}, {entry.Item["clientId"], got.Item.ClientID}} {
					if !reflect.DeepEqual(pair[0], pair[1]) {
						t.Fatalf("identity field differs: %#v", pair)
					}
				}
				oldText, oe := userMessageText(entry.Item)
				newText, ne := got.Item.userMessageText()
				if oldText != newText || (oe == nil) != (ne == nil) {
					t.Fatalf("content differs: %q/%v %q/%v", oldText, oe, newText, ne)
				}
			}
		})
	}
}

func TestSubmissionProjectionProofBoundaries(t *testing.T) {
	tracked := `{"turnId":"t","item":{"id":"tracked-item","type":"userMessage","clientId":"tracked","content":[{"type":"text","text":"message"}]}}`
	ignored := `{"turnId":"u","item":{"id":"unused","type":{},"clientId":[],"content":{"ignored":true},"output":{"nested":[1,2,3]}}}`
	cases := []struct {
		name       string
		pages      []string
		queuedText string
		want       string
	}{
		{"multipage existing completion", []string{`{"data":[` + ignored + `],"nextCursor":"next"}`, `{"data":[` + tracked + `],"nextCursor":"unvisited"}`}, "", ""},
		{"queued still reads history", []string{`{"data":[]}`}, "message", ""},
		{"queued history conflict", []string{`{"data":[` + strings.Replace(tracked, `"text":"message"`, `"text":"different"`, 1) + `]}`}, "message", "different text"},
		{"bad later entry before visitor", []string{`{"data":[` + tracked + `,{"turnId":"t","item":{"id":false}}]}`}, "", "invalid item entry"},
		{"same page duplicate before visitor", []string{`{"data":[` + tracked + `,` + tracked + `]}`}, "", "repeated item"},
		{"ignored content stays ignored", []string{`{"data":[` + ignored + `,{"turnId":"v","item":{"id":"untracked-item","type":"userMessage","clientId":"other","content":false}},` + tracked + `]}`}, "", ""},
		{"tracked invalid content", []string{`{"data":[` + strings.Replace(tracked, `[{"type":"text","text":"message"}]`, `false`, 1) + `]}`}, "", "invalid content"},
		{"unresolved", []string{`{"data":[]}`}, "", "unresolved queued"},
		{"cross page duplicate", []string{`{"data":[` + ignored + `],"nextCursor":"next"}`, `{"data":[` + ignored + `,` + tracked + `]}`}, "", "repeated item"},
		{"empty continuing page", []string{`{"data":[],"nextCursor":"next"}`}, "", "empty pagination"},
		{"empty cursor", []string{`{"data":[` + tracked + `],"nextCursor":""}`}, "", "empty pagination"},
		{"repeated cursor before visitor", []string{`{"data":[` + ignored + `],"nextCursor":"same"}`, `{"data":[` + tracked + `],"nextCursor":"same"}`}, "", "repeated a pagination cursor"},
		{"missing data", []string{`{"nextCursor":null}`}, "", "no data"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var count atomic.Int64
			socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
				if err := handshake(conn); err != nil {
					return err
				}
				request, err := readObject(conn)
				if err != nil {
					return err
				}
				if request["method"] != "thread/queue/list" {
					return fmt.Errorf("unexpected queue request: %v", request["method"])
				}
				queue := []any{}
				if tc.queuedText != "" {
					queue = append(queue, map[string]any{"id": "q", "clientUserMessageId": "tracked", "input": []any{map[string]any{"type": "text", "text": tc.queuedText}}})
				}
				if err := writeObject(conn, map[string]any{"id": request["id"], "result": map[string]any{"data": queue, "nextCursor": nil}}); err != nil {
					return err
				}
				for i, page := range tc.pages {
					request, err := readObject(conn)
					if err != nil {
						return err
					}
					if request["method"] != "thread/items/list" {
						return fmt.Errorf("unexpected history method: %v", request["method"])
					}
					params := request["params"].(map[string]any)
					if params["threadId"] != "thread" || params["limit"] != float64(100) || params["sortDirection"] != "desc" {
						return fmt.Errorf("changed request: %v", params)
					}
					if i > 0 {
						var previous struct {
							NextCursor string `json:"nextCursor"`
						}
						json.Unmarshal([]byte(tc.pages[i-1]), &previous)
						if params["cursor"] != previous.NextCursor {
							return fmt.Errorf("changed cursor")
						}
					}
					count.Add(1)
					if err := writeObject(conn, map[string]any{"id": request["id"], "result": json.RawMessage(page)}); err != nil {
						return err
					}
				}
				return nil
			})
			client := newTestClient(socket)
			defer client.Close()
			if err := client.recordQueueAttempt("thread", "tracked", "message"); err != nil {
				t.Fatal(err)
			}
			err := client.RequireSubmissionAttemptsKnown(context.Background(), "thread")
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("proof=%v want=%q", err, tc.want)
			}
			if count.Load() != int64(len(tc.pages)) {
				t.Fatalf("page count=%d want=%d", count.Load(), len(tc.pages))
			}
		})
	}
}

func TestSubmissionProjectionFullConsumerUnchanged(t *testing.T) {
	socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
		if err := handshake(conn); err != nil {
			return err
		}
		request, err := readObject(conn)
		if err != nil {
			return err
		}
		return writeObject(conn, map[string]any{"id": request["id"], "result": map[string]any{"data": []any{map[string]any{"turnId": "t", "item": map[string]any{"id": "i", "type": "tool", "output": map[string]any{"nested": []any{"preserved"}}}}}}})
	})
	client := newTestClient(socket)
	defer client.Close()
	walk := newThreadItemWalk()
	entries, _, err := client.nextThreadItems(context.Background(), "thread", &walk)
	if err != nil || len(entries) != 1 || !reflect.DeepEqual(entries[0].Item["output"], map[string]any{"nested": []any{"preserved"}}) {
		t.Fatalf("full consumer changed: %#v %v", entries, err)
	}
}

func BenchmarkSubmissionProofHistory(b *testing.B) {
	// The same whole caller includes durable admission, ordinary transport and
	// decoding. Fixture creation, connection setup and accounting are untimed.
	var pages, queues atomic.Int64
	items := make([]any, 40)
	for i := range items {
		items[i] = map[string]any{"turnId": "turn", "item": map[string]any{"id": fmt.Sprintf("unused-%d", i), "type": "commandExecution", "output": strings.Repeat("synthetic tool output ", 2048), "details": []any{map[string]any{"unused": strings.Repeat("nested ", 512)}}}}
	}
	encode := func(v any) json.RawMessage {
		p, err := json.Marshal(v)
		if err != nil {
			b.Fatal(err)
		}
		return p
	}
	first := encode(map[string]any{"data": items, "nextCursor": "second"})
	secondItems := []any{map[string]any{"turnId": "turn-user", "item": map[string]any{"id": "tracked-item", "type": "userMessage", "clientId": "tracked", "content": []any{map[string]any{"type": "text", "text": "message"}}}}}
	second := encode(map[string]any{"data": secondItems, "nextCursor": "unvisited"})
	socket := serveUnixWebsocket(b, func(conn *websocket.Conn) error {
		if err := handshake(conn); err != nil {
			return err
		}
		for range b.N {
			for _, method := range []string{"thread/queue/list", "thread/items/list", "thread/items/list"} {
				request, err := readObject(conn)
				if err != nil {
					return err
				}
				if request["method"] != method {
					return fmt.Errorf("unexpected method: %v", request["method"])
				}
				result := json.RawMessage(`{"data":[],"nextCursor":null}`)
				if method == "thread/queue/list" {
					queues.Add(1)
				} else {
					pages.Add(1)
					result = first
					if request["params"].(map[string]any)["cursor"] == "second" {
						result = second
					}
				}
				if err := writeObject(conn, map[string]any{"id": request["id"], "result": result}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	directory := b.TempDir()
	client := NewWithOptions(socket, ClientOptions{SubmissionLedgerPath: filepath.Join(directory, "attempts.json"), SubmissionDatabasePath: filepath.Join(directory, "attempts.sqlite"), DeveloperInstructions: sessionLifecycleDeveloperInstructions, RuntimeWorkspaceRoots: []string{"/workspace"}, ThreadSourceKinds: []string{"vscode"}})
	defer client.Close()
	if err := client.recordQueueAttempt("thread", "tracked", "message"); err != nil {
		b.Fatal(err)
	}
	if err := client.Ensure(context.Background()); err != nil {
		b.Fatal(err)
	}
	rowsBefore := client.submission.rowsRead.Load()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := client.RequireSubmissionAttemptsKnown(context.Background(), "thread"); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	if pages.Load() != int64(2*b.N) || queues.Load() != int64(b.N) {
		b.Fatalf("changed request counts: %d %d", pages.Load(), queues.Load())
	}
	b.ReportMetric(float64(client.submission.rowsRead.Load()-rowsBefore)/float64(b.N), "ledger-rows/op")
	b.ReportMetric(2, "history-pages/op")
	b.ReportMetric(1, "queue-reads/op")
	b.ReportMetric(float64(len(first)+len(second)), "fixture-bytes")
}
