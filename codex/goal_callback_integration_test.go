package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// Test-only stdio MCP peer. Native metadata, not model arguments, selects the
// disposable thread. Exit directly so the Go test runner emits no protocol noise.
func TestGoalMCPHelperProcess(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "goal-mcp-helper" {
		return
	}
	defer os.Exit(0)
	input := bufio.NewScanner(os.Stdin)
	for input.Scan() {
		var call struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(input.Bytes(), &call) != nil || len(call.ID) == 0 {
			continue
		}
		var result any
		switch call.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "goal-callback-fixture", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "maintain_goal", "description": "Amend this disposable fixture's active objective", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}}}}
		case "tools/call":
			response, err := http.Post(os.Args[len(os.Args)-1], "application/json", bytes.NewReader(call.Params))
			if err != nil {
				result = map[string]any{"isError": true, "content": []any{map[string]string{"type": "text", "text": err.Error()}}}
			} else {
				body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
				response.Body.Close()
				result = map[string]any{"isError": response.StatusCode != 200, "content": []any{map[string]string{"type": "text", "text": string(body)}}}
			}
		default:
			result = map[string]any{}
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"jsonrpc": "2.0", "id": call.ID, "result": result})
	}
}

// A deliberately bounded feasibility test, independent of production policy or
// goal helpers: active native MCP -> scoped callback -> raw goal mutation. The
// only synthetic component is inference; the App Server and MCP transport run.
func TestPinnedCodexGoalCallback(t *testing.T) {
	if os.Getenv("CODEX_WEB_TEST_BINARY") == "" {
		t.Skip("CODEX_WEB_TEST_BINARY is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	var selected atomic.Value
	selected.Store("")
	var client *Client
	callbackDone := make(chan error, 1)
	type snapshot struct {
		Goal struct {
			Objective, Status, ThreadID            string
			TokenBudget                            *int64
			TokensUsed, TimeUsedSeconds, CreatedAt int64
		} `json:"goal"`
	}
	callback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call struct {
			Meta struct {
				ThreadID string `json:"threadId"`
			} `json:"_meta"`
		}
		err := json.NewDecoder(r.Body).Decode(&call)
		thread := selected.Load().(string)
		if err == nil && (thread == "" || call.Meta.ThreadID != thread) {
			err = fmt.Errorf("callback did not carry exact native thread metadata")
		}
		if err == nil {
			// Flush native in-flight accounting before comparing amendment counters.
			err = client.Request(ctx, "thread/goal/set", map[string]any{"threadId": thread, "objective": "Original fixture objective", "origin": "automatic"}, nil)
		}
		var before, after snapshot
		if err == nil {
			err = client.Request(ctx, "thread/goal/get", map[string]any{"threadId": thread}, &before)
		}
		if err == nil {
			err = client.Request(ctx, "thread/goal/set", map[string]any{"threadId": thread, "objective": "Amended fixture objective", "origin": "automatic"}, &after)
		}
		if err == nil && (after.Goal.ThreadID != thread || after.Goal.Status != "active" || after.Goal.Objective != "Amended fixture objective" ||
			before.Goal.TokensUsed <= 0 || after.Goal.TokensUsed != before.Goal.TokensUsed || after.Goal.TimeUsedSeconds != before.Goal.TimeUsedSeconds ||
			after.Goal.CreatedAt != before.Goal.CreatedAt || after.Goal.TokenBudget == nil || *after.Goal.TokenBudget != 10000) {
			err = fmt.Errorf("amendment reset goal accounting: before=%+v after=%+v", before, after)
		}
		callbackDone <- err
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		fmt.Fprint(w, "objective amended with counters retained")
	}))
	defer callback.Close()
	release := make(chan struct{})
	defer close(release)
	var hits atomic.Int64
	second := make(chan struct{}, 1)
	fixture := newRecoveryIntegrationHarness(t, "[features]\ngoals=true\n", "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		index := hits.Add(1)
		if index > 1 {
			select {
			case second <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(value any) { data, _ := json.Marshal(value); fmt.Fprintf(w, "data: %s\n\n", data) }
		event(map[string]any{"type": "response.created", "response": map[string]any{"id": "goal-response"}})
		event(map[string]any{"type": "response.output_item.done", "item": map[string]any{"type": "function_call", "id": "goal-call", "call_id": "goal-call", "namespace": "mcp__fixture", "name": "maintain_goal", "arguments": "{}"}})
		event(map[string]any{"type": "response.completed", "response": map[string]any{"id": "goal-response", "usage": map[string]any{"input_tokens": 5, "output_tokens": 7, "total_tokens": 12}}})
	}))
	fixture.start()
	client = NewWithOptions(fixture.socket, ClientOptions{ThreadSourceKinds: []string{"vscode"}})
	defer client.Close()
	project, err := client.CreateProject(ctx, "Goal callback fixture", "goal-callback-fixture")
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	thread, err := client.StartThreadWithSettings(ctx, fixture.cwd, map[string]string{}, ThreadSettings{ProjectID: project.ID, Policy: ThreadPolicy{
		Sandbox: "danger-full-access", ApprovalPolicy: "never", MCPServer: &ThreadMCPServer{Name: "fixture", Command: executable, Args: []string{"-test.run=^TestGoalMCPHelperProcess$", "--", "goal-mcp-helper", callback.URL}, Tool: "maintain_goal"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	selected.Store(thread)
	if err = client.BootstrapHeadlessThread(ctx, thread, fixture.cwd, project.ID, "Synthetic goal callback fixture for thread "+thread); err != nil {
		t.Fatal(err)
	}
	if err = client.Request(ctx, "thread/goal/set", map[string]any{"threadId": thread, "objective": "Original fixture objective", "status": "active", "tokenBudget": 10000, "origin": "user"}, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-callbackDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("native MCP callback did not finish: ", ctx.Err())
	}
	select {
	case <-second:
	case <-ctx.Done():
		t.Fatal("native turn did not continue after MCP callback")
	}
	var paused snapshot
	if err = client.Request(ctx, "thread/goal/set", map[string]any{"threadId": thread, "status": "paused", "origin": "user"}, &paused); err != nil {
		t.Fatal(err)
	}
	if paused.Goal.Status != "paused" {
		t.Fatal("goal did not pause", paused)
	}
	if err = client.Interrupt(ctx, thread); err != nil {
		t.Fatal(err)
	}
	var turns struct {
		Data []struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	if err = client.Request(ctx, "thread/turns/list", map[string]any{"threadId": thread, "limit": 10, "itemsView": "notLoaded"}, &turns); err != nil {
		t.Fatal(err)
	}
	if len(turns.Data) != 1 || turns.Data[0].Status != "interrupted" || hits.Load() != 2 {
		t.Fatalf("unexpected extra goal turn: turns=%+v requests=%d", turns, hits.Load())
	}
	if err = client.Request(ctx, "thread/goal/get", map[string]any{"threadId": thread}, &paused); err != nil || paused.Goal.Status != "paused" {
		t.Fatalf("stopped goal=%+v err=%v", paused, err)
	}
	t.Log("native callback amended active objective with counters retained; pause-before-interrupt left one interrupted turn and a paused goal; version=" + strconv.Quote("0.174.0"))
}
