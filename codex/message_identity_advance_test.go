package codex

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func advanceIdentityPass(p *sendDiscoveryPeer, c *Client, budget int) (bool, error) {
	ctx, cancel := p.pass(budget)
	defer cancel()
	return c.AdvanceMessageIdentityIndex(ctx, "thread")
}

func readyIdentityClient(t *testing.T, socket string) *Client {
	t.Helper()
	c := newTestClient(socket)
	t.Cleanup(c.Close)
	if err := c.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c
}

func checkIdentityPass(t *testing.T, p *sendDiscoveryPeer, want ...string) {
	t.Helper()
	cursors, sends := p.progress()
	if !reflect.DeepEqual(cursors, want) || sends != 0 {
		t.Fatalf("native cursors=%v, want %v; input count=%d", cursors, want, sends)
	}
}

func appendIdentitySource(t *testing.T, path string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString("append\n")
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
}

func TestAdvanceMessageIdentityIndexSharesValidatedPages(t *testing.T) {
	p, socket := newSendDiscoveryPeer(t, 6)
	p.items[5] = discoveryMessage("item-5", "old-id", "old text", "old-turn")
	p.transform = func(method string, _ map[string]any) {
		if method != "thread/read" && method != "thread/items/list" {
			t.Errorf("unexpected RPC during discovery: %s", method)
		}
	}
	c := readyIdentityClient(t, socket)

	if complete, err := advanceIdentityPass(p, c, 1); complete || err != nil {
		t.Fatalf("first page complete=%t err=%v", complete, err)
	}
	checkIdentityPass(t, p, "")
	if complete, err := advanceIdentityPass(p, c, 0); complete || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled page complete=%t err=%v", complete, err)
	}
	checkIdentityPass(t, p)

	// A normal lookup resumes the same proof at the next page. It cannot
	// return an exact result when its context expires before the proof closes.
	ctx, cancel := p.pass(1)
	identity, found, err := c.FindMessageIdentityResumable(ctx, "thread", "old-id", "old text")
	cancel()
	if identity != (MessageIdentity{}) || found || !errors.Is(err, context.Canceled) {
		t.Fatalf("partial exact lookup identity=%+v found=%t err=%v", identity, found, err)
	}
	checkIdentityPass(t, p, "item-1")

	for _, step := range []struct {
		cursor   string
		complete bool
	}{{"item-3", false}, {"", true}} {
		if complete, err := advanceIdentityPass(p, c, 1); complete != step.complete || err != nil {
			t.Fatalf("cursor=%q complete=%t want=%t err=%v", step.cursor, complete, step.complete, err)
		}
		checkIdentityPass(t, p, step.cursor)
	}
	if complete, err := advanceIdentityPass(p, c, 0); !complete || err != nil {
		t.Fatalf("unchanged warm index complete=%t err=%v", complete, err)
	}
	checkIdentityPass(t, p)

	// Warmup is only a hint. An exact lookup still reads the native head
	// and sees a new message appended after the warmup returned.
	p.mu.Lock()
	p.items = append([]threadItemEntry{discoveryMessage("new-item", "new-id", "new text", "new-turn")}, p.items...)
	p.mu.Unlock()
	appendIdentitySource(t, p.path)
	ctx, cancel = p.pass(2)
	identity, found, err = c.FindMessageIdentityResumable(ctx, "thread", "new-id", "new text")
	cancel()
	if err != nil || !found || identity != (MessageIdentity{TurnID: "new-turn", ItemID: "new-item"}) {
		t.Fatalf("fresh exact lookup identity=%+v found=%t err=%v", identity, found, err)
	}
	checkIdentityPass(t, p, "", "")
	if found, err := indexedDiscovery(t, p, c, "absent", 1, true); found || err != nil {
		t.Fatalf("indexed discovery did not refresh the warmed head: found=%t err=%v", found, err)
	}
	checkIdentityPass(t, p, "")
	for id, text := range map[string]string{"old-id": "old text", "new-id": "new text"} {
		if _, owned, err := c.OriginalSendOptions("thread", text, id, ""); owned || err != nil {
			t.Fatalf("discovery created an options owner: %t %v", owned, err)
		}
	}
}

func TestAdvanceMessageIdentityIndexRejectsStaleProgress(t *testing.T) {
	for _, change := range []string{"replacement", "lineage", "generation"} {
		t.Run(change, func(t *testing.T) {
			p, socket := newSendDiscoveryPeer(t, 6)
			c := readyIdentityClient(t, socket)
			if complete, err := advanceIdentityPass(p, c, 1); complete || err != nil {
				t.Fatalf("first page complete=%t err=%v", complete, err)
			}
			checkIdentityPass(t, p, "")
			switch change {
			case "replacement":
				if err := os.Rename(p.path, p.path+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p.path, []byte("new source\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "lineage":
				p.mu.Lock()
				p.created++
				p.mu.Unlock()
			case "generation":
				c.connectionMu.Lock()
				conn, generation := c.connection, c.generation
				c.connectionMu.Unlock()
				c.markDisconnected(conn, generation, errors.New("fixture reconnect"))
				if err := c.Ensure(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if complete, err := advanceIdentityPass(p, c, 0); complete || err == nil || !strings.Contains(err.Error(), "changed before index continuation") {
				t.Fatalf("stale index complete=%t err=%v", complete, err)
			}
			checkIdentityPass(t, p)
			if complete, err := advanceIdentityPass(p, c, 1); complete || err != nil {
				t.Fatalf("first new page complete=%t err=%v", complete, err)
			}
			checkIdentityPass(t, p, "")
		})
	}
}

func TestAdvanceMessageIdentityIndexRejectsDiscontinuousHead(t *testing.T) {
	p, socket := newSendDiscoveryPeer(t, 4)
	c := readyIdentityClient(t, socket)
	ctx, cancel := p.pass(-1)
	_, found, err := c.FindMessageIdentityResumable(ctx, "thread", "absent", "")
	cancel()
	if err != nil || found {
		t.Fatalf("seed exact lookup found=%t err=%v", found, err)
	}
	p.mu.Lock()
	p.items[0].TurnID = "crossed-head"
	p.mu.Unlock()
	appendIdentitySource(t, p.path)
	complete, err := advanceIdentityPass(p, c, 1)
	if complete || err == nil || !strings.Contains(err.Error(), "head anchor changed turn") {
		t.Fatalf("discontinuous head complete=%t err=%v", complete, err)
	}
	checkIdentityPass(t, p, "")
}

func TestAdvanceMessageIdentityIndexHonorsQueueLock(t *testing.T) {
	p, socket := newSendDiscoveryPeer(t, 4)
	c := readyIdentityClient(t, socket)
	lock := c.queueUpdateLock("thread")
	lock.Lock()
	defer lock.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if complete, err := c.AdvanceMessageIdentityIndex(ctx, "thread"); complete || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lock complete=%t err=%v", complete, err)
	}
	checkIdentityPass(t, p)
}

func TestAdvanceMessageIdentityIndexDoesNotConnectOrWidenReadScope(t *testing.T) {
	p, socket := newSendDiscoveryPeer(t, 4)
	c := newTestClient(socket)
	defer c.Close()
	unavailable := c.ReadyReadContext()
	if complete, err := c.AdvanceMessageIdentityIndex(context.Background(), "thread"); complete || err == nil {
		t.Fatalf("disconnected warmup complete=%t err=%v", complete, err)
	}
	if generation := c.pageGeneration(); generation != 0 {
		t.Fatalf("warmup connected generation %d", generation)
	}
	if err := c.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if complete, err := c.AdvanceMessageIdentityIndex(unavailable(context.Background()), "thread"); complete || err == nil {
		t.Fatalf("stale read scope complete=%t err=%v", complete, err)
	}
	checkIdentityPass(t, p)
}

func TestAdvanceMessageIdentityIndexRejectsMalformedPage(t *testing.T) {
	p, socket := newSendDiscoveryPeer(t, 6)
	c := readyIdentityClient(t, socket)
	if complete, err := advanceIdentityPass(p, c, 1); complete || err != nil {
		t.Fatalf("first page complete=%t err=%v", complete, err)
	}
	p.mu.Lock()
	p.items[2].Item["exitCode"] = json.RawMessage("1e1000")
	p.mu.Unlock()
	if complete, err := advanceIdentityPass(p, c, 1); complete || err == nil || !strings.Contains(err.Error(), "cannot unmarshal number") {
		t.Fatalf("malformed page complete=%t err=%v", complete, err)
	}
	checkIdentityPass(t, p, "item-1")
	if complete, err := advanceIdentityPass(p, c, 1); complete || err != nil {
		t.Fatalf("restart after malformed page complete=%t err=%v", complete, err)
	}
	checkIdentityPass(t, p, "")
}

func TestAdvanceMessageIdentityIndexRejectsPrefixChangeDuringPage(t *testing.T) {
	p, socket := newSendDiscoveryPeer(t, 6)
	c := readyIdentityClient(t, socket)
	if complete, err := advanceIdentityPass(p, c, 1); complete || err != nil {
		t.Fatalf("first page complete=%t err=%v", complete, err)
	}
	p.mu.Lock()
	p.transform = func(method string, _ map[string]any) {
		if method == "thread/items/list" {
			if err := os.WriteFile(p.path, []byte("replaced bytes\n"), 0600); err != nil {
				t.Error(err)
			}
			p.transform = nil
		}
	}
	p.mu.Unlock()
	if complete, err := advanceIdentityPass(p, c, 1); complete || err == nil || !strings.Contains(err.Error(), "changed before page checkpoint") {
		t.Fatalf("changed prefix complete=%t err=%v", complete, err)
	}
	checkIdentityPass(t, p, "item-1")
	if complete, err := advanceIdentityPass(p, c, 1); complete || err != nil {
		t.Fatalf("first new page complete=%t err=%v", complete, err)
	}
	checkIdentityPass(t, p, "")
}

func TestAdvanceMessageIdentityIndexResumesAppend(t *testing.T) {
	p, socket := newSendDiscoveryPeer(t, 6)
	c := readyIdentityClient(t, socket)
	ctx, cancel := p.pass(-1)
	_, found, err := c.FindMessageIdentityResumable(ctx, "thread", "absent", "")
	cancel()
	if err != nil || found {
		t.Fatalf("seed exact lookup found=%t err=%v", found, err)
	}

	p.mu.Lock()
	p.items = append([]threadItemEntry{
		discoveryMessage("new-0", "client-0", "message", "new-turn"),
		discoveryMessage("new-1", "client-1", "message", "new-turn"),
		discoveryMessage("new-2", "client-2", "message", "new-turn"),
	}, p.items...)
	p.mu.Unlock()
	appendIdentitySource(t, p.path)
	for _, step := range []struct {
		cursor   string
		complete bool
	}{{"", false}, {"new-1", false}, {"", true}} {
		if complete, err := advanceIdentityPass(p, c, 1); complete != step.complete || err != nil {
			t.Fatalf("cursor=%q complete=%t want=%t err=%v", step.cursor, complete, step.complete, err)
		}
		checkIdentityPass(t, p, step.cursor)
	}
	ctx, cancel = p.pass(1)
	defer cancel()
	identity, found, err := c.FindMessageIdentityResumable(ctx, "thread", "client-2", "message")
	if err != nil || !found || identity.ItemID != "new-2" {
		t.Fatalf("append tail identity=%+v found=%t err=%v", identity, found, err)
	}
	checkIdentityPass(t, p, "")
}
