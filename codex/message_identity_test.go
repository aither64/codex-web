package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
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

func TestMessageIdentityIndexSharesProofAcrossClientIDs(t *testing.T) {
	p, socket := newSendDiscoveryPeer(t, 80)
	p.items[70] = discoveryMessage("old-message", "old-client", "old text", "old-turn")
	c := newTestClient(socket)
	defer c.Close()
	complete := false
	for pass := 0; pass < 30; pass++ {
		ctx, cancel := p.pass(3)
		_, found, err := c.FindMessageIdentityResumable(ctx, "thread", "new-client", "new text")
		cancel()
		if found {
			t.Fatal("partial proof invented an identity")
		}
		if err == nil {
			complete = true
			break
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	if !complete {
		t.Fatal("bounded proof never completed")
	}
	for _, lookup := range []struct {
		id, text string
		found    bool
	}{
		{"new-client", "new text", false}, {"another-client", "other text", false}, {"old-client", "old text", true},
	} {
		ctx, cancel := p.pass(1)
		identity, found, err := c.FindMessageIdentityResumable(ctx, "thread", lookup.id, lookup.text)
		cancel()
		if err != nil || found != lookup.found {
			t.Fatalf("warm lookup: %+v %v %v", identity, found, err)
		}
		pages, sends := p.progress()
		if len(pages) != 1 || pages[0] != "" || sends != 0 {
			t.Fatalf("warm proof reread history: %v sends=%d", pages, sends)
		}
		if _, owned, err := c.OriginalSendOptions("thread", lookup.text, lookup.id, ""); err != nil || owned {
			t.Fatal("read-only lookup imported an owner", owned, err)
		}
	}
	p.mu.Lock()
	p.items = append([]threadItemEntry{discoveryMessage("new-message", "new-client", "new text", "new-turn")}, p.items...)
	p.mu.Unlock()
	ctx, cancel := p.pass(3)
	defer cancel()
	identity, found, err := c.FindMessageIdentityResumable(ctx, "thread", "new-client", "new text")
	if err != nil || !found || identity.ItemID != "new-message" {
		t.Fatalf("append missed: %+v %v %v", identity, found, err)
	}
}

func TestMessageIdentityIndexInvalidatesAndRejectsConflicts(t *testing.T) {
	for _, fault := range []string{"wrong-text", "duplicate-client", "malformed-content", "replace", "generation", "lineage", "thread"} {
		t.Run(fault, func(t *testing.T) {
			p, socket := newSendDiscoveryPeer(t, 20)
			p.items[10] = discoveryMessage("original", "client", "payload", "turn")
			c := newTestClient(socket)
			defer c.Close()
			ctx, cancel := p.pass(-1)
			if _, found, err := c.FindMessageIdentityResumable(ctx, "thread", "client", "payload"); err != nil || !found {
				t.Fatal(found, err)
			}
			cancel()
			text, thread := "payload", "thread"
			switch fault {
			case "wrong-text":
				text = "different"
			case "duplicate-client", "malformed-content":
				p.mu.Lock()
				entry := discoveryMessage("conflict", "client", "payload", "turn")
				if fault == "malformed-content" {
					entry.Item["content"] = "invalid"
				}
				p.items = append([]threadItemEntry{entry}, p.items...)
				p.mu.Unlock()
			case "replace":
				if err := os.Rename(p.path, p.path+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p.path, []byte("new prefix\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "generation":
				c.connectionMu.Lock()
				conn, generation := c.connection, c.generation
				c.connectionMu.Unlock()
				c.markDisconnected(conn, generation, errors.New("fixture reconnect"))
			case "lineage":
				p.mu.Lock()
				p.created++
				p.mu.Unlock()
			case "thread":
				thread = "other"
			}
			budget := -1
			if fault == "replace" || fault == "generation" || fault == "lineage" || fault == "thread" {
				budget = 1
			}
			ctx, cancel = p.pass(budget)
			defer cancel()
			_, found, err := c.FindMessageIdentityResumable(ctx, thread, "client", text)
			if err == nil || found {
				t.Fatal("stale/conflicting identity accepted", found, err)
			}
			if budget == 1 && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}
