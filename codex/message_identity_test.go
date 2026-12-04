package codex

import (
	"context"
	"fmt"
	"testing"

	"github.com/coder/websocket"
)

func TestFindMessageIdentityReadsCompleteHistoryWithoutImport(t *testing.T) {
	for _, scenario := range []string{"absent", "present", "conflict", "wrong-text", "malformed", "repeated-cursor", "unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			reads := 0
			socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
				if err := handshake(conn); err != nil {
					return err
				}
				for {
					req, err := readObject(conn)
					if err != nil {
						return nil
					}
					if req["method"] != "thread/items/list" {
						return fmt.Errorf("unexpected display or mutation RPC: %v", req["method"])
					}
					reads++
					if reads == 2 && scenario == "unavailable" {
						return writeObject(conn, map[string]any{"id": req["id"], "error": map[string]any{"code": -32000, "message": "unavailable"}})
					}
					item := map[string]any{"id": fmt.Sprintf("item-%d", reads), "type": "agentMessage", "text": "display content"}
					if (reads == 2 && scenario != "absent") || scenario == "conflict" {
						item["type"], item["clientId"] = "userMessage", "request"
						text := "payload"
						if scenario == "wrong-text" {
							text = "different"
						}
						item["content"] = []any{map[string]any{"type": "text", "text": text}}
					}
					if reads == 2 && scenario == "malformed" {
						item["id"] = ""
					}
					result := map[string]any{"data": []any{map[string]any{"turnId": "turn", "item": item}}}
					if reads == 1 || scenario == "repeated-cursor" {
						result["nextCursor"] = "next"
					}
					if err := writeObject(conn, map[string]any{"id": req["id"], "result": result}); err != nil {
						return err
					}
				}
			})
			client := newTestClient(socket)
			defer client.Close()
			identity, found, err := client.FindMessageIdentity(context.Background(), "thread", "request", "payload")
			if scenario == "absent" || scenario == "present" {
				if err != nil || found != (scenario == "present") || reads != 2 {
					t.Fatalf("identity=%+v found=%v reads=%d err=%v", identity, found, reads, err)
				}
				if found && identity != (MessageIdentity{TurnID: "turn", ItemID: "item-2"}) {
					t.Fatalf("wrong identity: %+v", identity)
				}
			} else if err == nil || found || identity != (MessageIdentity{}) {
				t.Fatalf("incomplete/conflicting proof accepted: %+v %v %v", identity, found, err)
			}
			if _, found, err := client.OriginalSendOptions("thread", "payload", "request", ""); err != nil || found {
				t.Fatal("read-only evidence created a submission owner", found, err)
			}
		})
	}
}
