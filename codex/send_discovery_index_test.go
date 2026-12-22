package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func indexedDiscovery(t *testing.T, peer *sendDiscoveryPeer, client *Client, id string, budget int, guarded bool) (bool, error) {
	t.Helper()
	ctx, cancel := peer.pass(budget)
	defer cancel()
	if guarded {
		ctx = client.ReadyReadContext()(ctx)
	}
	return client.SendAttemptedWithOptionsIndexed(ctx, "thread", "message", id, "action", testTurnOptions())
}

func TestIndexedSendDiscoverySeedsOneIndexDuringExactWalk(t *testing.T) {
	for _, entries := range []int{200, 800} {
		t.Run(fmt.Sprint(entries), func(t *testing.T) {
			peer, socket := newSendDiscoveryPeer(t, entries)
			peer.width = 100
			for i := 0; i < entries; i += 2 {
				peer.items[i] = discoveryMessage(fmt.Sprint("item-", i), fmt.Sprint("saved-", i), "fixture retained text", "turn")
			}
			client := newTestClient(socket)
			defer client.Close()
			if found, err := indexedDiscovery(t, peer, client, "cold", -1, false); found || err != nil {
				t.Fatalf("initial exact negative: found=%t err=%v", found, err)
			}
			if cursors, sends := peer.progress(); len(cursors) != entries/100+1 || sends != 0 {
				t.Fatalf("initial proof used another walk: pages=%d inputs=%d", len(cursors), sends)
			}
			key := sendDiscoveryLookup{threadID: "thread", key: sendDiscoveryKey{identities: true}}
			client.sendDiscoveryMu.Lock()
			index := client.sendDiscoveries[key]
			client.sendDiscoveryMu.Unlock()
			if index == nil || !index.complete {
				t.Fatal("first exact walk did not publish a complete index")
			}
			for i := 0; i < 6; i++ {
				if found, err := indexedDiscovery(t, peer, client, fmt.Sprint("fresh-", i), -1, true); found || err != nil {
					t.Fatalf("warm exact negative: found=%t err=%v", found, err)
				}
				if cursors, sends := peer.progress(); len(cursors) != 1 || cursors[0] != "" || sends != 0 {
					t.Fatalf("warm proof: pages=%v inputs=%d", cursors, sends)
				}
			}
			client.sendDiscoveryMu.Lock()
			defer client.sendDiscoveryMu.Unlock()
			if len(client.sendDiscoveries) != 1 || client.sendDiscoveries[key] != index || len(index.walk.seenIDs) != entries || len(index.identities) != entries/2 || index.catchup != nil {
				t.Fatalf("retained proof grew across UUIDs: hints=%d itemIDs=%d messageIDs=%d", len(client.sendDiscoveries), len(index.walk.seenIDs), len(index.identities))
			}
			if record := index.identities["saved-0"]; record.textDigest != queueTextDigest("fixture retained text") || record.invalid || index.key != key.key || index.match.found {
				t.Fatal("shared proof retained an exact receipt or lost its native identity digest")
			}
			t.Logf("rows=%d initial pages=%d warm pages=1 retained hints=1 item IDs=%d message identities=%d", entries, entries/100+1, len(index.walk.seenIDs), len(index.identities))
		})
	}
}

func TestIndexedSendDiscoveryKeepsExactAndDurableFences(t *testing.T) {
	for _, test := range []struct {
		name, errorText string
		found           bool
		pages           int
	}{
		{name: "known-hit", found: true, pages: 5},
		{name: "appended-hit", found: true, pages: 2},
		{name: "canceled-appended-hit", found: true, pages: 1},
		{name: "match-at-anchor", found: true, pages: 2},
		{name: "changed-source", found: true, pages: 2},
		{name: "expired-index", pages: 13},
		{name: "numeric-refusal", errorText: "cannot unmarshal number", pages: 1},
		{name: "incomplete-shared-head", pages: 13},
		{name: "late-preparation", found: true, pages: 1},
		{name: "late-queue", errorText: "requires send reconciliation", pages: 1},
		{name: "exact-progress", pages: 11},
		{name: "canceled-refresh", pages: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			peer, socket := newSendDiscoveryPeer(t, 12)
			peer.width = 1
			client := newTestClient(socket)
			defer client.Close()
			if test.name == "known-hit" {
				peer.items[3] = discoveryMessage("known", "wanted", "message", peer.items[4].TurnID)
			}
			if test.name == "exact-progress" {
				ctx, cancel := peer.pass(2)
				found, err := client.SendAttemptedWithOptionsResumable(ctx, "thread", "message", "wanted", "action", testTurnOptions())
				cancel()
				if found || !errors.Is(err, context.Canceled) {
					t.Fatalf("exact tuple did not preserve partial progress: %t %v", found, err)
				}
			}
			if test.name == "incomplete-shared-head" {
				ctx, cancel := peer.pass(12)
				_, found, err := client.FindMessageIdentityResumable(ctx, "thread", "cold", "message")
				cancel()
				if found || !errors.Is(err, context.Canceled) {
					t.Fatalf("wanted cancellation before the first head check: %t %v", found, err)
				}
			} else if found, err := indexedDiscovery(t, peer, client, "cold", -1, false); found || err != nil {
				t.Fatalf("index seed: %t %v", found, err)
			}
			var otherErr error
			switch test.name {
			case "appended-hit", "canceled-appended-hit", "match-at-anchor", "changed-source":
				peer.mu.Lock()
				if test.name == "match-at-anchor" {
					turn := peer.items[0].TurnID
					peer.items[0] = discoveryMessage("item-0", "wanted", "message", turn)
					peer.items[1].TurnID = turn
				} else {
					peer.items = append([]threadItemEntry{discoveryMessage("new", "wanted", "message", peer.items[0].TurnID)}, peer.items...)
				}
				if test.name == "changed-source" {
					peer.path = filepath.Join(t.TempDir(), "replacement.jsonl")
				}
				file, err := os.OpenFile(peer.path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0600)
				if err == nil {
					_, err = file.WriteString("append\n")
					if closeErr := file.Close(); err == nil {
						err = closeErr
					}
				}
				peer.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			case "expired-index":
				client.sendDiscoveryMu.Lock()
				index := client.sendDiscoveries[sendDiscoveryLookup{"thread", sendDiscoveryKey{identities: true}}]
				index.lastUsed = time.Now().Add(-pageCursorIdle - time.Second)
				client.sendDiscoveryMu.Unlock()
			case "numeric-refusal":
				peer.mu.Lock()
				peer.items[0].Item["exitCode"] = json.RawMessage(`1e1000`)
				peer.mu.Unlock()
			case "late-preparation", "late-queue":
				other := newTestClient(socket)
				defer other.Close()
				peer.mu.Lock()
				peer.transform = func(method string, _ map[string]any) {
					if method != "thread/items/list" {
						return
					}
					if test.name == "late-preparation" {
						otherErr = other.PrepareSendWithOptions("thread", "message", "wanted", "action", true, testTurnOptions())
					} else {
						otherErr = other.recordQueueAttempt("thread", "wanted", "message")
					}
					peer.transform = nil
				}
				peer.mu.Unlock()
			case "canceled-refresh":
				if found, err := indexedDiscovery(t, peer, client, "wanted", 0, true); found || !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled refresh established absence: %t %v", found, err)
				}
			}
			if test.name == "canceled-appended-hit" {
				if found, err := indexedDiscovery(t, peer, client, "wanted", 1, true); found || !errors.Is(err, context.Canceled) {
					t.Fatalf("interrupted append reported an outcome: %t %v", found, err)
				}
			}
			found, err := indexedDiscovery(t, peer, client, "wanted", -1, true)
			cursors, sends := peer.progress()
			if found != test.found || otherErr != nil || len(cursors) != test.pages || sends != 0 {
				t.Fatalf("found=%t err=%v fixtureErr=%v cursors=%v inputs=%d", found, err, otherErr, cursors, sends)
			}
			if test.errorText == "" && err != nil || test.errorText != "" && (err == nil || !strings.Contains(err.Error(), test.errorText)) {
				t.Fatalf("error=%v expected cause %q", err, test.errorText)
			}
			if test.name == "exact-progress" && cursors[0] != "item-1" {
				t.Fatalf("exact resume lost the cursor: %v", cursors)
			}
			if found && test.name != "late-preparation" {
				receipt, accepted, err := client.ReconcileSendWithOptions(context.Background(), "thread", "message", "wanted", "action", testTurnOptions())
				if err != nil || !accepted || !receipt.Steered || receipt.ClientUserMessageID != "wanted" || receipt.TurnID == "" {
					t.Fatalf("lost exact Steer receipt: %+v %t %v", receipt, accepted, err)
				}
			}
		})
	}
}

func TestIndexedSendDiscoveryRetainsSharedProofAcrossCancellations(t *testing.T) {
	peer, socket := newSendDiscoveryPeer(t, 12)
	peer.width = 1
	peer.items[7] = discoveryMessage("item-7", "saved", "stored", peer.items[7].TurnID)
	client := newTestClient(socket)
	defer client.Close()
	if found, err := indexedDiscovery(t, peer, client, "seed", -1, false); found || err != nil {
		t.Fatalf("seed: found=%t err=%v", found, err)
	}
	sharedKey := sendDiscoveryLookup{"thread", sendDiscoveryKey{identities: true}}
	shared := client.sendDiscoveries[sharedKey]
	assertShared := func(wantPages int) {
		t.Helper()
		pages, inputs := peer.progress()
		client.sendDiscoveryMu.Lock()
		defer client.sendDiscoveryMu.Unlock()
		if shared == nil || client.sendDiscoveries[sharedKey] != shared || len(client.sendDiscoveries) != 1 ||
			!shared.complete || len(pages) != wantPages || inputs != 0 {
			t.Fatalf("shared proof lost or duplicated: hints=%d pages=%v inputs=%d", len(client.sendDiscoveries), pages, inputs)
		}
	}
	for i := 0; i < 3; i++ {
		ctx, cancel := peer.pass(-1)
		peer.mu.Lock()
		peer.cancelRead = true
		peer.mu.Unlock()
		found, err := client.SendAttemptedWithOptionsIndexed(client.ReadyReadContext()(ctx), "thread", "message", fmt.Sprint("metadata-", i), "action", testTurnOptions())
		cancel()
		if found || !errors.Is(err, context.Canceled) {
			t.Fatalf("metadata cancellation: found=%t err=%v", found, err)
		}
		assertShared(0)

		if found, err := indexedDiscovery(t, peer, client, fmt.Sprint("head-", i), 0, true); found || !errors.Is(err, context.Canceled) {
			t.Fatalf("head cancellation: found=%t err=%v", found, err)
		}
		assertShared(0)
	}

	peer.mu.Lock()
	peer.items = append([]threadItemEntry{discoveryMessage("new", "appended", "stored", "new-turn")}, peer.items...)
	err := os.WriteFile(peer.path, []byte("original-prefix\nappend\n"), 0600)
	peer.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if found, err := indexedDiscovery(t, peer, client, "append-interrupted", 1, true); found || !errors.Is(err, context.Canceled) {
		t.Fatalf("append cancellation: found=%t err=%v", found, err)
	}
	assertShared(1)
	if found, err := indexedDiscovery(t, peer, client, "different-miss", -1, true); found || err != nil {
		t.Fatalf("negative after interruption: found=%t err=%v", found, err)
	}
	assertShared(2)
	for _, id := range []string{"saved", "appended", "not-saved"} {
		ctx, cancel := peer.pass(-1)
		identity, found, err := client.FindMessageIdentityResumable(ctx, "thread", id, "stored")
		cancel()
		if err != nil || found != (id != "not-saved") || found != (identity.ItemID != "") {
			t.Fatalf("read-only reuse for %s: identity=%+v found=%t err=%v", id, identity, found, err)
		}
		assertShared(1)
	}
}

func TestIndexedSendDiscoveryBoundsExactCheckpoints(t *testing.T) {
	peer, socket := newSendDiscoveryPeer(t, 12)
	peer.width = 1
	turn := peer.items[9].TurnID
	peer.items[8] = discoveryMessage("item-8", "saved-8", "message", turn)
	for i := 9; i < 12; i++ {
		peer.items[i] = discoveryMessage(fmt.Sprint("item-", i), fmt.Sprint("saved-", i), "message", peer.items[i].TurnID)
	}
	client := newTestClient(socket)
	defer client.Close()
	if found, err := indexedDiscovery(t, peer, client, "seed", -1, false); found || err != nil {
		t.Fatalf("seed: found=%t err=%v", found, err)
	}
	for i := 11; i >= 8; i-- {
		id := fmt.Sprint("saved-", i)
		if found, err := indexedDiscovery(t, peer, client, id, 9, true); found || !errors.Is(err, context.Canceled) {
			t.Fatalf("exact cancellation for %s: found=%t err=%v", id, found, err)
		}
		client.sendDiscoveryMu.Lock()
		hints := len(client.sendDiscoveries)
		client.sendDiscoveryMu.Unlock()
		if hints != 2 {
			t.Fatalf("exact cancellation retained %d hints, want one shared and one exact", hints)
		}
	}
	if found, err := indexedDiscovery(t, peer, client, "fresh-miss", -1, true); found || err != nil {
		t.Fatalf("fresh miss: found=%t err=%v", found, err)
	}
	if pages, inputs := peer.progress(); len(pages) != 1 || inputs != 0 {
		t.Fatalf("fresh miss rebuilt the shared proof: pages=%v inputs=%d", pages, inputs)
	}
	if found, err := indexedDiscovery(t, peer, client, "saved-8", -1, true); !found || err != nil {
		t.Fatalf("exact match after interruption: found=%t err=%v", found, err)
	}
	if pages, inputs := peer.progress(); len(pages) != 1 || pages[0] != "item-8" || inputs != 0 {
		t.Fatalf("exact match lost its adjacency cursor: pages=%v inputs=%d", pages, inputs)
	}
	receipt, accepted, err := client.ReconcileSendWithOptions(context.Background(), "thread", "message", "saved-8", "action", testTurnOptions())
	if err != nil || !accepted || !receipt.Steered || receipt.TurnID != turn || receipt.ClientUserMessageID != "saved-8" {
		t.Fatalf("wrong retained receipt: %+v accepted=%t err=%v", receipt, accepted, err)
	}
}

func TestIndexedSendDiscoveryRejectsEmptyClientID(t *testing.T) {
	for _, historical := range []string{"missing-id", "empty-id", "no-match"} {
		for _, warm := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/warm=%t", historical, warm), func(t *testing.T) {
				peer, socket := newSendDiscoveryPeer(t, 12)
				peer.width = 2
				turn := peer.items[7].TurnID
				peer.items[6] = discoveryMessage("item-6", "saved", "message", turn)
				switch historical {
				case "missing-id":
					peer.items[8] = discoveryMessage("item-8", "", "message", peer.items[8].TurnID)
					delete(peer.items[8].Item, "clientId")
				case "empty-id":
					peer.items[8] = discoveryMessage("item-8", "", "different message", peer.items[8].TurnID)
				}
				client := newTestClient(socket)
				defer client.Close()
				if warm {
					if found, err := indexedDiscovery(t, peer, client, "seed", -1, false); found || err != nil {
						t.Fatalf("seed: found=%t err=%v", found, err)
					}
				}

				requests := 0
				peer.mu.Lock()
				peer.transform = func(_ string, _ map[string]any) { requests++ }
				peer.mu.Unlock()
				found, err := indexedDiscovery(t, peer, client, "", -1, warm)
				peer.mu.Lock()
				peer.transform = nil
				requestCount := requests
				peer.mu.Unlock()
				if found || err == nil || err.Error() != "indexed send discovery requires a client message ID" || requestCount != 0 {
					t.Fatalf("empty ID reached discovery: found=%t err=%v requests=%d", found, err, requestCount)
				}

				if found, err := indexedDiscovery(t, peer, client, "different-miss", -1, warm); found || err != nil {
					t.Fatalf("nonempty miss: found=%t err=%v", found, err)
				}
				wantPages := 7
				if warm {
					wantPages = 1
				}
				if pages, inputs := peer.progress(); len(pages) != wantPages || inputs != 0 {
					t.Fatalf("nonempty miss lost proof: pages=%v inputs=%d", pages, inputs)
				}
				if found, err := indexedDiscovery(t, peer, client, "saved", -1, true); !found || err != nil {
					t.Fatalf("nonempty hit: found=%t err=%v", found, err)
				}
				receipt, accepted, err := client.ReconcileSendWithOptions(context.Background(), "thread", "message", "saved", "action", testTurnOptions())
				if _, inputs := peer.progress(); err != nil || !accepted || receipt.ClientUserMessageID != "saved" ||
					receipt.TurnID != turn || !receipt.Steered || inputs != 0 {
					t.Fatalf("nonempty receipt: accepted=%t receipt=%+v err=%v inputs=%d", accepted, receipt, err, inputs)
				}
			})
		}
	}
}
