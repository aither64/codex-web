package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/coder/websocket"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func activityEvent(r *ActivityRecorder, connection, method string, id any, params map[string]any, at int64) {
	data, _ := json.Marshal(params)
	var identity json.RawMessage
	if id != nil {
		identity, _ = json.Marshal(id)
	}
	r.observe(connection, rpcMessage{Method: method, ID: identity, Params: data}, at)
}

func activityTurn(status string, end int64) []TurnMetadata {
	return []TurnMetadata{{ID: "turn", Status: status, StartedAtMS: 1000, CompletedAtMS: end}}
}

// Tests wait for the same durable boundary as ReadActivity; event capture
// itself remains asynchronous.
func (r *ActivityRecorder) snapshot(id string, turns []TurnMetadata, scope string, now int64) ActivitySnapshot {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := r.flush(ctx, id)
	return r.snapshotContext(ctx, id, turns, scope, now, err)
}

func prepareActivity(t *testing.T, r *ActivityRecorder) {
	t.Helper()
	if err := r.prepare(context.Background(), "thread"); err != nil {
		t.Fatal(err)
	}
}

func startActivity(t *testing.T, path string) *ActivityRecorder {
	t.Helper()
	r, err := NewActivityRecorder(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	prepareActivity(t, r)
	r.connected("thread", "connection:1", 1000)
	r.reconcile("thread", "connection:1", activityTurn("inProgress", 0), map[string]any{"type": "active"}, 1000, 0)
	return r
}

func TestActivityBlockingUnionNonblockingTerminalAndPrivacy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.json")
	r := startActivity(t, path)
	request := func(id int, blocking bool, at int64) {
		activityEvent(r, "connection:1", "item/tool/requestUserInput", id, map[string]any{
			"threadId": "thread", "turnId": "turn", "isBlocking": blocking, "questions": "PRIVATE PROMPT",
		}, at)
	}
	request(1, true, 3000)
	request(2, false, 4000)
	activityEvent(r, "connection:1", "item/permissions/requestApproval", 3, map[string]any{"threadId": "thread", "turnId": "turn", "permissions": "PRIVATE PERMISSIONS"}, 5000)
	activityEvent(r, "connection:1", "serverRequest/resolved", nil, map[string]any{"threadId": "thread", "requestId": 1, "answers": "PRIVATE ANSWERS"}, 6000)
	snapshot := r.snapshot("thread", activityTurn("inProgress", 0), "thread", 6000)
	if snapshot.WorkingMS != 2000 || snapshot.WaitingMS != 0 || snapshot.OpenWaitingMS != 3000 || snapshot.CurrentState != "waiting" {
		t.Fatalf("overlapping wait = %#v", snapshot)
	}
	activityEvent(r, "connection:1", "serverRequest/resolved", nil, map[string]any{"threadId": "thread", "requestId": 3}, 7000)
	activityEvent(r, "connection:1", "thread/status/changed", nil, map[string]any{"threadId": "thread", "status": map[string]any{"type": "active", "activeFlags": []string{"waitingOnUserInput"}}}, 8000)
	r.reconcile("thread", "connection:1", activityTurn("inProgress", 0), map[string]any{"type": "active", "activeFlags": []any{"waitingOnUserInput"}}, 11000, r.revision("thread"))
	snapshot = r.snapshot("thread", activityTurn("inProgress", 0), "thread", 11000)
	if snapshot.WorkingMS != 6000 || snapshot.WaitingMS != 4000 || snapshot.OpenWaitingMS != 0 || snapshot.UnclassifiedMS != 0 || !snapshot.CoverageComplete {
		t.Fatalf("nonblocking work = %#v", snapshot)
	}
	activityEvent(r, "connection:1", "turn/completed", nil, map[string]any{"threadId": "thread", "turn": map[string]any{"id": "turn", "status": "interrupted"}}, 11000)
	snapshot = r.snapshot("thread", activityTurn("interrupted", 11000), "thread", 13000)
	if snapshot.CurrentState != "idle" || snapshot.OpenWaitingMS != 2000 || snapshot.StateSinceMS != 11000 {
		t.Fatalf("idle = %#v", snapshot)
	}
	checkpointPath := filepath.Join(r.lookup("thread").path, "current.json")
	data, err := os.ReadFile(checkpointPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "PRIVATE") {
		t.Fatalf("ledger persisted request content: %s", data)
	}
	if !strings.Contains(string(data), `"connection:1"`) || strings.Contains(string(data), `"requests"`) {
		t.Fatal("missing connection namespace or retained closed requests")
	}
	info, _ := os.Stat(checkpointPath)
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode = %v", info.Mode())
	}
	if second, err := NewActivityRecorder(path); err == nil {
		second.Close()
		t.Fatal("allowed a concurrent ledger writer")
	}
}

func TestActivityUnsupportedMCPRejectionDoesNotOpenWaiting(t *testing.T) {
	r := startActivity(t, filepath.Join(t.TempDir(), "activity.json"))
	activityEvent(r, "connection:1", "mcpServer/elicitation/request", "mcp-1", map[string]any{
		"threadId": "thread", "turnId": "turn", "message": "PRIVATE MCP REQUEST",
	}, 2000)
	snapshot := r.snapshot("thread", activityTurn("inProgress", 0), "thread", 2500)
	if snapshot.CurrentState != "working" || snapshot.WaitingMS != 0 || snapshot.OpenWaitingMS != 0 {
		t.Fatalf("unsupported MCP request opened waiting state: %#v", snapshot)
	}
	r.resolveRequest("connection:1", "thread", `"mcp-1"`, 2500)
	snapshot = r.snapshot("thread", activityTurn("inProgress", 0), "thread", 3000)
	if snapshot.CurrentState != "working" || snapshot.WaitingMS != 0 || snapshot.OpenWaitingMS != 0 {
		t.Fatalf("MCP rejection left waiting state: %#v", snapshot)
	}
	thread := r.lookup("thread")
	thread.mu.Lock()
	defer thread.mu.Unlock()
	if len(thread.live.Requests) != 0 {
		t.Fatalf("MCP rejection retained activity request: %#v", thread.live.Requests)
	}
}

func TestActivityRestartAndRequestIDReuseLeaveGap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.json")
	r := startActivity(t, path)
	activityEvent(r, "connection:1", "item/commandExecution/requestApproval", 1, map[string]any{"threadId": "thread", "turnId": "turn"}, 2000)
	r.reconcile("thread", "connection:1", activityTurn("inProgress", 0), map[string]any{"type": "active", "activeFlags": []any{"waitingOnApproval"}}, 4000, r.revision("thread"))
	r.Close()
	r, err := NewActivityRecorder(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	prepareActivity(t, r)
	r.connected("thread", "connection:2", 6000)
	r.seedCurrent(context.Background(), "thread", activityTurn("inProgress", 0))
	r.reconcile("thread", "connection:2", activityTurn("inProgress", 0), map[string]any{"type": "active", "activeFlags": []any{"waitingOnApproval"}}, 6000, 0)
	activityEvent(r, "connection:2", "item/commandExecution/requestApproval", 1, map[string]any{"threadId": "thread", "turnId": "turn"}, 7000)
	r.reconcile("thread", "connection:2", activityTurn("inProgress", 0), map[string]any{"type": "active", "activeFlags": []any{"waitingOnApproval"}}, 8000, r.revision("thread"))
	snapshot := r.snapshot("thread", activityTurn("inProgress", 0), "thread", 8000)
	if snapshot.WorkingMS != 1000 || snapshot.WaitingMS != 2000 || snapshot.OpenWaitingMS != 1000 || snapshot.UnclassifiedMS != 3000 {
		t.Fatalf("restart = %#v", snapshot)
	}
	r.disconnected("connection:2", "")
	snapshot = r.snapshot("thread", activityTurn("inProgress", 0), "thread", 10000)
	if snapshot.WaitingMS != 3000 || snapshot.OpenWaitingMS != 0 || snapshot.UnclassifiedMS != 5000 {
		t.Fatalf("disconnect = %#v", snapshot)
	}
	thread := r.lookup("thread")
	thread.mu.Lock()
	defer thread.mu.Unlock()
	if thread.hot.Current != nil {
		t.Fatal("disconnected request state was retained")
	}
}

func TestActivityMissingObservationAndUnknownFork(t *testing.T) {
	var r *ActivityRecorder
	turns := []TurnMetadata{{ID: "one", StartedAtMS: 1000, CompletedAtMS: 2000, Status: "completed"}, {ID: "two", StartedAtMS: 5000, CompletedAtMS: 7000, Status: "completed"}}
	snapshot := r.snapshot("thread", turns, "thread", 9000)
	if snapshot.WorkingMS != 0 || snapshot.WaitingMS != 0 || snapshot.BetweenTurnsMS != 3000 || snapshot.UnclassifiedMS != 3000 || snapshot.OpenWaitingMS != 2000 || snapshot.CoverageComplete {
		t.Fatalf("history = %#v", snapshot)
	}
	snapshot = r.snapshot("thread", nil, "sinceFork", 9000)
	if snapshot.OpenWaitingMS != 0 || snapshot.StateSinceMS != 0 || snapshot.CurrentTurnID != "" {
		t.Fatalf("empty fork = %#v", snapshot)
	}
	snapshot = r.snapshot("thread", nil, "unknown", 9000)
	if snapshot.CoverageComplete || snapshot.Scope != "unknown" {
		t.Fatalf("unknown fork = %#v", snapshot)
	}
}

func TestActivityUsesServerTurnStartWithinObservedIdleCoverage(t *testing.T) {
	r, err := NewActivityRecorder(filepath.Join(t.TempDir(), "activity.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	prepareActivity(t, r)
	r.connected("thread", "connection", 1000)
	r.reconcile("thread", "connection", nil, map[string]any{"type": "idle"}, 1000, 0)
	activityEvent(r, "connection", "turn/started", nil, map[string]any{"threadId": "thread", "turn": map[string]any{"id": "turn", "startedAt": 2, "status": "inProgress"}}, 2500)
	turns := []TurnMetadata{{ID: "turn", Status: "inProgress", StartedAtMS: 2000}}
	r.reconcile("thread", "connection", turns, map[string]any{"type": "active"}, 4000, r.revision("thread"))
	if got := r.snapshot("thread", turns, "thread", 4000); got.WorkingMS != 2000 || !got.CoverageComplete {
		t.Fatalf("covered server start = %#v", got)
	}
}

func TestActivityFailureKeepsLastDurableCheckpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.json")
	r := startActivity(t, path)
	r.reconcile("thread", "connection:1", activityTurn("inProgress", 0), map[string]any{"type": "active"}, 3000, 0)
	if err := r.flush(context.Background(), "thread"); err != nil {
		t.Fatal(err)
	}
	checkpointPath := filepath.Join(r.lookup("thread").path, "current.json")
	// Rename's target becomes a directory; the writer must stop projecting
	// coverage after this failure while the observing client stays usable.
	if err := os.Remove(checkpointPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(checkpointPath, 0700); err != nil {
		t.Fatal(err)
	}
	r.reconcile("thread", "connection:1", activityTurn("inProgress", 0), map[string]any{"type": "active"}, 5000, 0)
	snapshot := r.snapshot("thread", activityTurn("inProgress", 0), "thread", 6000)
	if snapshot.CoverageComplete || snapshot.CurrentState != "unclassified" || snapshot.WorkingMS != 2000 || snapshot.CoverageReason != "Activity recording is unavailable." {
		t.Fatalf("failed recording = %#v", snapshot)
	}
}

func TestTurnMetadataCountsDistinctActualRootItems(t *testing.T) {
	items := []any{}
	for _, kind := range []string{"userMessage", "agentMessage", "plan", "commandExecution", "fileChange", "mcpToolCall", "dynamicToolCall", "webSearch", "imageView", "imageGeneration", "sleep", "functionCallOutput", "subAgentActivity", "reasoning", "contextCompaction", "enteredReviewMode"} {
		items = append(items, map[string]any{"id": kind, "type": kind})
	}
	items = append(items, map[string]any{"id": "agentMessage", "type": "agentMessage"}, map[string]any{"id": "root-agent", "type": "collabAgentToolCall", "senderThreadId": "root"}, map[string]any{"id": "child-agent", "type": "collabAgentToolCall", "senderThreadId": "child"})
	metadata := turnMetadata(map[string]any{"id": "turn", "status": "inProgress", "items": items}, "root")
	if metadata.Messages != 2 || metadata.ReceivedMessages != 1 || metadata.ToolCalls != 9 {
		t.Fatalf("counts = %#v", metadata)
	}
}

func TestObserverNeverAnswersSupportedOrUnsupportedRequests(t *testing.T) {
	checked := make(chan struct{})
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/resume" {
			return fmt.Errorf("expected resume: %v", request)
		}
		params := request["params"].(map[string]any)
		if len(params) != 2 || params["threadId"] != "thread" || params["excludeTurns"] != true {
			return fmt.Errorf("observer changed resume settings: %v", params)
		}
		for _, method := range []string{"item/tool/requestUserInput", "future/unsupported"} {
			if err := writeObject(connection, map[string]any{"id": method, "method": method, "params": map[string]any{"threadId": "thread", "turnId": "turn", "isBlocking": false, "questions": []any{map[string]any{"id": "q", "header": "Question", "question": "Secret", "isOther": false, "isSecret": false}}}}); err != nil {
				return err
			}
		}
		if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{}}); err != nil {
			return err
		}
		// The next permitted client frame is our read, never an automatic
		// answer or an unsupported-request error (even with an auto policy).
		request, err = readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/read" {
			return fmt.Errorf("observer answered a request: %v", request)
		}
		if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{"thread": map[string]any{"id": "thread", "cwd": "/trusted"}}}); err != nil {
			return err
		}
		close(checked)
		return nil
	})
	recorder, err := NewActivityRecorder(filepath.Join(t.TempDir(), "activity.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer recorder.Close()
	client := NewWithOptions(socket, ClientOptions{ObserverOnly: true, ActivityRecorder: recorder, DeveloperInstructions: "must not be sent", NonBlockingUserInput: &NonBlockingUserInputPolicy{HiddenGrace: time.Millisecond}})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, unsubscribe, err := client.Subscribe(ctx, "thread")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	time.Sleep(20 * time.Millisecond)
	if err := client.VerifyThread(ctx, "thread", "/trusted"); err != nil {
		t.Fatal(err)
	}
	<-checked
	if err := client.Request(ctx, "turn/start", map[string]any{}, nil); err == nil {
		t.Fatal("observer allowed a turn mutation")
	}
	if len(client.Prompts("thread")) != 0 {
		t.Fatal("observer retained interactive prompts")
	}
}

func TestActivityIgnoresStaleHistoryAndClearsTerminalBlockers(t *testing.T) {
	r := startActivity(t, filepath.Join(t.TempDir(), "activity.json"))
	revision := r.revision("thread")
	activityEvent(r, "connection:1", "item/tool/requestUserInput", 1, map[string]any{"threadId": "thread", "turnId": "turn", "isBlocking": true}, 2000)
	r.reconcile("thread", "connection:1", nil, map[string]any{"type": "idle"}, 3000, revision)
	if got := r.snapshot("thread", activityTurn("inProgress", 0), "thread", 3000); got.CurrentState != "waiting" || got.OpenWaitingMS != 1000 {
		t.Fatalf("stale read = %#v", got)
	}
	activityEvent(r, "connection:1", "turn/completed", nil, map[string]any{"threadId": "thread", "turn": map[string]any{"id": "turn", "status": "failed"}}, 4000)
	if got := r.snapshot("thread", activityTurn("failed", 4000), "thread", 5000); got.CurrentState != "idle" || got.WaitingMS != 2000 {
		t.Fatalf("terminal = %#v", got)
	}
}

func writeActivityRollout(t *testing.T, path string, meta map[string]any, records ...map[string]any) int64 {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	lines := []map[string]any{{"type": "session_meta", "ordinal": 0, "payload": meta}}
	lines = append(lines, records...)
	var data []byte
	for _, line := range lines {
		encoded, _ := json.Marshal(line)
		data = append(append(data, encoded...), '\n')
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return int64(len(data))
}

func TestActivityForkCutoffAndRevertLineage(t *testing.T) {
	root := t.TempDir()
	parent := "11111111-1111-7111-8111-111111111111"
	child := "22222222-2222-7222-8222-222222222222"
	reverted := "33333333-3333-7333-8333-333333333333"
	path := func(id string) string {
		return filepath.Join(root, "sessions", "2026", "09", "12", "rollout-2026-09-12T10-00-00-"+id+".jsonl")
	}
	start := func(id string, ordinal int) map[string]any {
		return map[string]any{"type": "event_msg", "ordinal": ordinal, "payload": map[string]any{"type": "task_started", "turn_id": id}}
	}
	parentSize := writeActivityRollout(t, path(parent), map[string]any{"id": parent}, start("inherited", 1))
	base := map[string]any{"thread_id": parent, "end_ordinal_exclusive": 5, "end_byte_offset": parentSize}
	childSize := writeActivityRollout(t, path(child), map[string]any{"id": child, "forked_from_id": parent, "history_base": base}, start("own", 6))
	turns := []TurnMetadata{{ID: "inherited"}, {ID: "own"}, {ID: "after-revert"}}
	client := New("unused")
	metadata := map[string]any{"id": child, "forkedFromId": parent, "path": path(child)}
	own, scope := client.ownActivityTurns(context.Background(), metadata, turns)
	if scope != "sinceFork" || len(own) != 1 || own[0].ID != "own" {
		t.Fatalf("fork = %#v, %s", own, scope)
	}
	revertBase := map[string]any{"thread_id": child, "end_ordinal_exclusive": 8, "end_byte_offset": childSize}
	writeActivityRollout(t, path(reverted), map[string]any{"id": child, "forked_from_id": parent, "forked_from_ordinal_exclusive": 5, "history_base": revertBase}, start("after-revert", 9))
	metadata["path"] = path(reverted)
	own, scope = client.ownActivityTurns(context.Background(), metadata, turns)
	if scope != "sinceFork" || len(own) != 2 || own[0].ID != "own" {
		t.Fatalf("revert = %#v, %s", own, scope)
	}
	writeActivityRollout(t, path(reverted), map[string]any{"id": child, "forked_from_id": parent, "history_base": revertBase}, start("after-revert", 9))
	if _, scope = client.ownActivityTurns(context.Background(), metadata, turns); scope != "unknown" {
		t.Fatal("ambiguous legacy revert guessed its fork boundary")
	}
	if err := os.Remove(path(child)); err != nil {
		t.Fatal(err)
	}
	writeActivityRollout(t, path(reverted), map[string]any{"id": child, "forked_from_id": parent, "forked_from_ordinal_exclusive": 5, "history_base": revertBase}, start("after-revert", 9))
	if _, scope = client.ownActivityTurns(context.Background(), metadata, turns); scope != "unknown" {
		t.Fatal("missing fork history was accepted")
	}
}

func TestReadActivityPaginatedHistoryCacheAndRevert(t *testing.T) {
	requests := 0
	reads := 0
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for reads < 3 {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			method := request["method"]
			var result any
			switch method {
			case "thread/read":
				reads++
				path := "/trusted/rollout.jsonl"
				if reads == 3 {
					path = "/trusted/reverted.jsonl"
				}
				result = map[string]any{"thread": map[string]any{"id": "thread", "path": path, "status": map[string]any{"type": "idle"}}}
			case "thread/turns/list":
				return errors.New("unexpected turns before metadata")
			default:
				return fmt.Errorf("unexpected method %v", method)
			}
			if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
				return err
			}
			pageCount := 3
			if reads == 2 {
				pageCount = 1
			}
			for page := 0; page < pageCount; page++ {
				request, err := readObject(connection)
				if err != nil {
					return err
				}
				requests++
				if request["method"] != "thread/turns/list" {
					return fmt.Errorf("expected turns, got %v", request["method"])
				}
				params := request["params"].(map[string]any)
				view := "full"
				if params["itemsView"] != view {
					return fmt.Errorf("itemsView = %v", params["itemsView"])
				}
				var data []any
				for n := 40 - page*20; n >= max(0, 21-page*20); n-- {
					data = append(data, map[string]any{"id": fmt.Sprintf("turn-%d", n), "status": "completed", "startedAt": 1000 + n*10, "completedAt": 1005 + n*10, "itemsView": view, "items": []any{map[string]any{"id": "message", "type": "agentMessage", "text": "Hello"}}})
				}
				result := map[string]any{"data": data}
				if page < 2 {
					result["nextCursor"] = fmt.Sprintf("page-%d", page+1)
				}
				if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	client := New(socket)
	defer client.Close()
	client.retainTurnHistory("thread", true)
	defer client.releaseTurnHistory("thread", true)
	for range 3 {
		snapshot, err := client.ReadActivity(context.Background(), "thread")
		if err != nil {
			t.Fatal(err)
		}
		if snapshot.BetweenTurnsMS != 200000 || snapshot.UnclassifiedMS != 205000 || snapshot.Messages != 1 || snapshot.SentMessages != 41 || snapshot.TotalToolCalls != 0 || !snapshot.CountsComplete {
			t.Fatalf("history = %#v", snapshot)
		}
	}
	if requests != 7 {
		t.Fatalf("turn page requests = %d", requests)
	}
}

func TestActivityAutomaticWaitUnionAndRuntimeIdle(t *testing.T) {
	r := startActivity(t, filepath.Join(t.TempDir(), "activity.json"))
	item := func(method, id, kind, tool string, at int64) {
		activityEvent(r, "connection:1", method, nil, map[string]any{"threadId": "thread", "turnId": "turn", "item": map[string]any{"id": id, "type": kind, "tool": tool, "senderThreadId": "thread", "durationMs": float64(5000)}, "startedAtMs": at}, at)
	}
	item("item/started", "sleep", "sleep", "", 3000)
	activityEvent(r, "connection:1", "thread/status/changed", nil, map[string]any{"threadId": "thread", "status": map[string]any{"type": "idle"}}, 3500)
	r.reconcile("thread", "connection:1", activityTurn("inProgress", 0), map[string]any{"type": "idle"}, 4000, r.revision("thread"))
	got := r.snapshot("thread", activityTurn("inProgress", 0), "thread", 4000)
	if got.CurrentState != "waiting" || got.WaitReason != "sleep" || got.WaitUntilMS != 8000 || got.WorkingMS != 2000 || got.OpenWaitingMS != 1000 {
		t.Fatalf("sleep: %#v", got)
	}
	item("item/started", "wait", "collabAgentToolCall", "wait", 5000)
	item("item/completed", "sleep", "sleep", "", 6000)
	r.reconcile("thread", "connection:1", activityTurn("inProgress", 0), map[string]any{"type": "idle"}, 7000, r.revision("thread"))
	got = r.snapshot("thread", activityTurn("inProgress", 0), "thread", 7000)
	if got.WaitReason != "subagents" || got.OpenWaitingMS != 4000 {
		t.Fatalf("overlap: %#v", got)
	}
	item("item/completed", "wait", "collabAgentToolCall", "wait", 8000)
	activityEvent(r, "connection:1", "turn/completed", nil, map[string]any{"threadId": "thread", "turn": map[string]any{"id": "turn", "status": "interrupted"}}, 10000)
	got = r.snapshot("thread", activityTurn("interrupted", 10000), "thread", 12000)
	if got.CurrentState != "idle" || got.WaitReason != "" || got.WorkingMS != 4000 || got.WaitingMS != 5000 || got.IdleMS != 2000 {
		t.Fatalf("finished: %#v", got)
	}
}

func TestActivityReconnectDuringSleepRemainsUnclassified(t *testing.T) {
	r := startActivity(t, filepath.Join(t.TempDir(), "activity.json"))
	turns := activityTurn("inProgress", 0)
	turns[0].HasSleep = true
	r.disconnected("connection:1", "thread")
	r.connected("thread", "connection:2", 3000)
	r.reconcile("thread", "connection:2", turns, map[string]any{"type": "idle"}, 3000, 0)
	r.reconcile("thread", "connection:2", turns, map[string]any{"type": "idle"}, 6000, r.revision("thread"))
	got := r.snapshot("thread", turns, "thread", 6000)
	if got.CurrentState != "unclassified" || got.WorkingMS != 0 || got.WaitingMS != 0 || got.UnclassifiedMS != 5000 {
		t.Fatalf("invented sleep coverage: %#v", got)
	}
}

func TestActivityReconnectRecoversWorkAfterHistoricalSleep(t *testing.T) {
	for _, notification := range []bool{false, true} {
		t.Run(fmt.Sprint(notification), func(t *testing.T) {
			r := startActivity(t, filepath.Join(t.TempDir(), "activity.json"))
			turns := activityTurn("inProgress", 0)
			turns[0].HasSleep = true
			r.disconnected("connection:1", "thread")
			r.connected("thread", "connection:2", 3000)
			r.reconcile("thread", "connection:2", turns, map[string]any{"type": "idle"}, 3000, 0)
			if notification {
				activityEvent(r, "connection:2", "thread/status/changed", nil, map[string]any{"threadId": "thread", "status": map[string]any{"type": "active"}}, 6000)
			} else {
				r.reconcile("thread", "connection:2", turns, map[string]any{"type": "active"}, 6000, r.revision("thread"))
			}
			r.reconcile("thread", "connection:2", turns, map[string]any{"type": "active"}, 9000, r.revision("thread"))
			got := r.snapshot("thread", turns, "thread", 9000)
			if got.CurrentState != "working" || got.StateSinceMS != 6000 || got.WorkingMS != 3000 || got.UnclassifiedMS != 5000 || got.CoverageComplete {
				t.Fatalf("lost recovered work or invented earlier coverage: %#v", got)
			}
			activityEvent(r, "connection:2", "item/started", nil, map[string]any{"threadId": "thread", "turnId": "turn", "item": map[string]any{"id": "sleep", "type": "sleep"}}, 9000)
			r.reconcile("thread", "connection:2", turns, map[string]any{"type": "active"}, 10000, r.revision("thread"))
			if got := r.snapshot("thread", turns, "thread", 10000); got.CurrentState != "waiting" || got.WaitReason != "sleep" || got.WorkingMS != 3000 || got.OpenWaitingMS != 1000 {
				t.Fatalf("active status erased an explicit wait: %#v", got)
			}

			r.disconnected("connection:2", "thread")
			r.connected("thread", "connection:3", 10000)
			r.reconcile("thread", "connection:3", turns, map[string]any{"type": "idle"}, 10000, 0)
			if got := r.snapshot("thread", turns, "thread", 10000); got.CurrentState != "unclassified" {
				t.Fatalf("reused another connection's evidence: %#v", got)
			}
		})
	}
}

func TestActivityReconnectRestoresOngoingTeamWait(t *testing.T) {
	r := startActivity(t, filepath.Join(t.TempDir(), "activity.json"))
	turns := activityTurn("inProgress", 0)
	turns[0].AutomaticWaits = map[string]activityToolWait{"wait": {TurnID: "turn", Reason: "subagents"}}
	turns[0].CountsKnown = true
	r.disconnected("connection:1", "thread")
	r.connected("thread", "connection:2", 3000)
	r.reconcile("thread", "connection:2", turns, map[string]any{"type": "active"}, 3000, 0)
	r.reconcile("thread", "connection:2", turns, map[string]any{"type": "active"}, 6000, r.revision("thread"))
	got := r.snapshot("thread", turns, "thread", 6000)
	if got.CurrentState != "waiting" || got.WaitReason != "subagents" || got.WorkingMS != 0 || got.OpenWaitingMS != 3000 {
		t.Fatalf("lost ongoing team wait: %#v", got)
	}
}

func TestTurnMetadataAutomaticWaitEvidence(t *testing.T) {
	metadata := turnMetadata(map[string]any{"id": "turn", "items": []any{
		map[string]any{"id": "sleep", "type": "sleep", "durationMs": float64(5000)},
		map[string]any{"id": "active", "type": "collabAgentToolCall", "tool": "wait", "senderThreadId": "thread", "status": "inProgress"},
		map[string]any{"id": "done", "type": "collabAgentToolCall", "tool": "wait", "senderThreadId": "thread", "status": "completed"},
		map[string]any{"id": "foreign", "type": "collabAgentToolCall", "tool": "wait", "senderThreadId": "other", "status": "inProgress"},
	}}, "thread")
	if !metadata.HasSleep || len(metadata.AutomaticWaits) != 1 || metadata.AutomaticWaits["active"].Reason != "subagents" {
		t.Fatal(metadata)
	}
}

func TestActivityBlockingRequestProjection(t *testing.T) {
	r := startActivity(t, filepath.Join(t.TempDir(), "activity"))
	question := func(id int, item, turn string, blocking any) {
		params := map[string]any{"threadId": "thread", "turnId": turn, "itemId": item, "questions": "PRIVATE PROMPT"}
		if blocking != nil {
			params["isBlocking"] = blocking
		}
		activityEvent(r, "connection:1", "item/tool/requestUserInput", id, params, 2000)
	}
	question(1, "z-question", "turn", nil) // Native default is blocking.
	question(1, "z-question", "turn", nil) // A replay retains one identity.
	question(2, "optional", "turn", false)
	question(3, "", "turn", true) // Older records can lack identity.
	question(4, "other-turn", "old", true)
	activityEvent(r, "connection:1", "item/permissions/requestApproval", 5,
		map[string]any{"threadId": "thread", "turnId": "turn", "itemId": "a-approval", "permissions": "PRIVATE PERMISSIONS"}, 2000)
	want := []ActivityBlockingRequest{
		{TurnID: "turn", ItemID: "a-approval", Method: "item/permissions/requestApproval", Kind: "approval"},
		{TurnID: "turn", ItemID: "z-question", Method: "item/tool/requestUserInput", Kind: "userInput"},
	}
	got := r.snapshot("thread", activityTurn("inProgress", 0), "thread", 2000)
	if !reflect.DeepEqual(got.BlockingRequests, want) || got.WaitReason != "userInput" {
		t.Fatalf("blocking projection = %#v", got)
	}
	// A second question in the same turn has a distinct native identity.
	activityEvent(r, "connection:1", "serverRequest/resolved", nil, map[string]any{"threadId": "thread", "requestId": 1}, 3000)
	question(6, "next-question", "turn", true)
	want[1].ItemID = "next-question"
	got = r.snapshot("thread", activityTurn("inProgress", 0), "thread", 3000)
	if !reflect.DeepEqual(got.BlockingRequests, want) {
		t.Fatalf("resolved/replaced projection = %#v", got.BlockingRequests)
	}
	for _, status := range []string{"completed", "failed", "interrupted"} {
		if got := r.snapshot("thread", activityTurn(status, 3000), "thread", 3000); len(got.BlockingRequests) != 0 {
			t.Fatalf("terminal %s retained requests: %#v", status, got)
		}
	}
	if got := r.snapshot("thread", activityTurn("inProgress", 0), "unknown", 3000); len(got.BlockingRequests) != 0 {
		t.Fatal("unknown scope projected request identity")
	}
	activityEvent(r, "connection:1", "future/unsupported", 7, map[string]any{"threadId": "thread"}, 3000)
	if got := r.snapshot("thread", activityTurn("inProgress", 0), "thread", 3000); len(got.BlockingRequests) != 0 {
		t.Fatal("unclassified state projected request identity")
	}
	r.disconnected("connection:1", "thread")
	r.connected("thread", "connection:2", 4000)
	r.reconcile("thread", "connection:2", activityTurn("inProgress", 0), map[string]any{"type": "active", "activeFlags": []any{"waitingOnUserInput"}}, 4000, 0)
	if got := r.snapshot("thread", activityTurn("inProgress", 0), "thread", 4000); len(got.BlockingRequests) != 0 {
		t.Fatal("reconnect reused old request identities")
	}
}

func TestObserverActivityBlockingRequestWithoutResponseAuthority(t *testing.T) {
	done := make(chan struct{})
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for _, method := range []string{"thread/resume", "thread/read", "thread/turns/list"} {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != method {
				return fmt.Errorf("observer wrote an unexpected frame: %v", request)
			}
			var result any = map[string]any{}
			switch method {
			case "thread/resume":
				if err := writeObject(connection, map[string]any{"method": "turn/started", "params": map[string]any{"threadId": "thread", "turn": map[string]any{"id": "turn", "status": "inProgress", "startedAt": 1}}}); err != nil {
					return err
				}
				if err := writeObject(connection, map[string]any{"id": "plan-question", "method": "item/tool/requestUserInput", "params": map[string]any{
					"threadId": "thread", "turnId": "turn", "itemId": "plan-item", "questions": []any{map[string]any{"id": "q", "header": "Question", "question": "PRIVATE PLAN QUESTION"}},
				}}); err != nil {
					return err
				}
			case "thread/read":
				result = map[string]any{"thread": map[string]any{"id": "thread", "status": map[string]any{"type": "active", "activeFlags": []string{"waitingOnUserInput"}}}}
			case "thread/turns/list":
				result = map[string]any{"data": []any{map[string]any{"id": "turn", "status": "inProgress", "startedAt": 1, "items": []any{}}}}
			}
			if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
				return err
			}
		}
		<-done // Keep connection coverage until the snapshot is inspected.
		return nil
	})
	recorder, err := NewActivityRecorder(filepath.Join(t.TempDir(), "activity"))
	if err != nil {
		t.Fatal(err)
	}
	defer recorder.Close()
	client := NewWithOptions(socket, ClientOptions{ObserverOnly: true, ActivityRecorder: recorder})
	defer client.Close()
	defer close(done)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, unsubscribe, err := client.Subscribe(ctx, "thread")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	got, err := client.ReadActivity(ctx, "thread")
	if err != nil {
		t.Fatal(err)
	}
	want := []ActivityBlockingRequest{{TurnID: "turn", ItemID: "plan-item", Method: "item/tool/requestUserInput", Kind: "userInput"}}
	if got.CurrentState != "waiting" || got.WaitReason != "userInput" || !reflect.DeepEqual(got.BlockingRequests, want) {
		t.Fatalf("passive activity = %#v", got)
	}
	if len(client.Prompts("thread")) != 0 {
		t.Fatal("passive observer acquired interactive prompts")
	}
}

func TestActivityCompactionIsTurnScopedWork(t *testing.T) {
	r := startActivity(t, filepath.Join(t.TempDir(), "activity.json"))
	turns := activityTurn("inProgress", 0)
	item := func(method, id, turn, want string, at int64) {
		t.Helper()
		activityEvent(r, "connection:1", method, nil, map[string]any{"threadId": "thread", "turnId": turn, "item": map[string]any{"type": "contextCompaction", "id": id}}, at)
		r.reconcile("thread", "connection:1", turns, map[string]any{"type": "active"}, at+1, r.revision("thread"))
		got := r.snapshot("thread", turns, "thread", at+1)
		if got.TurnPhase != want || got.CurrentState != "working" || got.WaitReason != "" {
			t.Fatalf("%s %s: %#v", method, id, got)
		}
	}
	item("item/started", "compact", "other", "", 2000)
	item("item/started", "compact", "turn", "compacting", 3000)
	item("item/completed", "other", "turn", "compacting", 4000)
	item("item/completed", "compact", "turn", "", 5000)
	item("item/started", "next", "turn", "compacting", 6000)
	if got := r.snapshot("thread", activityTurn("failed", 7000), "thread", 7000); got.TurnPhase != "" {
		t.Fatal("terminal turn retained compaction")
	}
}
