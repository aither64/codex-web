package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const protocolFixtureVersion = "0.152.1"

var testThreadDefaults = ThreadSettings{Model: "gpt-6-astra", ReasoningEffort: "xhigh"}

const sessionLifecycleDeveloperInstructions = "Completing work, preparing a handoff, or setting " +
	"lifecycle state does not authorize archiving, deleting, stopping, finalizing, removing, " +
	"invoking private lifecycle helpers, or scheduling delayed or background cleanup for this " +
	"session. Perform a session lifecycle action only when the user explicitly requests that " +
	"exact action for this exact session in the current conversation; otherwise leave the " +
	"session open."

func newTestClient(socket string) *Client {
	return NewWithOptions(socket, ClientOptions{
		DeveloperInstructions: sessionLifecycleDeveloperInstructions,
		RuntimeWorkspaceRoots: []string{"/workspace"},
		ThreadSourceKinds:     []string{"vscode"},
		NonBlockingUserInput: &NonBlockingUserInputPolicy{
			HiddenGrace: 60 * time.Second, VisibleCountdown: 60 * time.Second,
		},
	})
}

func TestEmptyPromptsAreAJSONList(t *testing.T) {
	client := newTestClient("/tmp/codex-not-connected.sock")
	prompts := client.Prompts("thread-1")
	if prompts == nil {
		t.Fatal("empty prompts are nil")
	}
	encoded, err := json.Marshal(prompts)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != "[]" {
		t.Fatalf("empty prompts JSON = %s", encoded)
	}
}

func TestReadAccountRateLimits(t *testing.T) {
	tests := []struct {
		name   string
		result string
		check  func(*testing.T, AccountRateLimits)
	}{
		{
			name: "named buckets preserve reported window positions",
			result: `{
				"accountId": "not-exposed", "rateLimitResetCredits": {"availableCount": 5},
				"rateLimits": {"limitId": "legacy", "primary": {"usedPercent": 99}},
				"rateLimitsByLimitId": {
					"codex": {"limitId": "codex", "primary": {"usedPercent": 42, "windowDurationMins": 10080, "resetsAt": 1789730400}, "secondary": null},
					"model-specific": {"primary": {"usedPercent": 0, "windowDurationMins": 300, "resetsAt": null}, "secondary": {"usedPercent": 2, "windowDurationMins": 10080}}
				}
			}`,
			check: func(t *testing.T, limits AccountRateLimits) {
				if limits.RateLimits.LimitID != "legacy" || limits.RateLimits.Primary.UsedPercent != 99 {
					t.Fatalf("legacy snapshot = %#v", limits.RateLimits)
				}
				main := limits.RateLimitsByLimitID["codex"]
				if main.LimitID != "codex" || main.Primary == nil || main.Secondary != nil {
					t.Fatalf("main snapshot = %#v", main)
				}
				if main.Primary.UsedPercent != 42 || main.Primary.WindowDurationMins == nil ||
					*main.Primary.WindowDurationMins != 10080 || main.Primary.ResetsAt == nil ||
					*main.Primary.ResetsAt != 1789730400 {
					t.Fatalf("main window = %#v", main.Primary)
				}
				other := limits.RateLimitsByLimitID["model-specific"]
				if other.Primary == nil || other.Primary.UsedPercent != 0 ||
					other.Primary.WindowDurationMins == nil || *other.Primary.WindowDurationMins != 300 ||
					other.Primary.ResetsAt != nil || other.Secondary == nil {
					t.Fatalf("other snapshot = %#v", other)
				}
				encoded, err := json.Marshal(limits)
				if err != nil || limits.AccountID == nil || *limits.AccountID != "not-exposed" ||
					limits.ResetCredits == nil || limits.ResetCredits.AvailableCount != 5 {
					t.Fatalf("public result = %s, %v", encoded, err)
				}
			},
		},
		{
			name:   "legacy unlabelled window with unknown duration and reset",
			result: `{"rateLimits":{"limitId":null,"primary":{"usedPercent":0,"windowDurationMins":null,"resetsAt":null}},"rateLimitsByLimitId":null}`,
			check: func(t *testing.T, limits AccountRateLimits) {
				window := limits.RateLimits.Primary
				if limits.RateLimits.LimitID != "" || limits.RateLimitsByLimitID != nil ||
					window == nil || window.UsedPercent != 0 || window.WindowDurationMins != nil || window.ResetsAt != nil {
					t.Fatalf("limits = %#v, window = %#v", limits, window)
				}
			},
		},
		{
			name:   "no reported windows",
			result: `{"rateLimits":{}}`,
			check: func(t *testing.T, limits AccountRateLimits) {
				if limits.RateLimits.Primary != nil || limits.RateLimits.Secondary != nil || limits.RateLimitsByLimitID != nil {
					t.Fatalf("limits = %#v", limits)
				}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				request, err := readObject(connection)
				if err != nil {
					return err
				}
				if request["method"] != "account/rateLimits/read" || request["params"] != nil {
					return fmt.Errorf("invalid account read request: %#v", request)
				}
				return writeObject(connection, map[string]any{
					"id": request["id"], "result": json.RawMessage(test.result),
				})
			})
			client := newTestClient(socket)
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			limits, err := client.ReadAccountRateLimits(ctx)
			if err != nil {
				t.Fatal(err)
			}
			test.check(t, limits)
		})
	}
}

func TestReadAccountRateLimitsReturnsRPCError(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "error": map[string]any{"code": -32000, "message": "usage unavailable"},
		})
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.ReadAccountRateLimits(ctx); err == nil || !strings.Contains(err.Error(), "usage unavailable") {
		t.Fatalf("read error = %v", err)
	}
}

func TestHandshakeAndLargeThreadHistory(t *testing.T) {
	initialized := make(chan struct{}, 1)
	largeText := strings.Repeat("history", 8_000)
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "initialize" {
			return errors.New("first request was not initialize")
		}
		params, _ := request["params"].(map[string]any)
		clientInfo, _ := params["clientInfo"].(map[string]any)
		if clientInfo["name"] != "codex-web" || clientInfo["title"] != "Codex Web" ||
			clientInfo["version"] != "0.1.0" || clientInfo["Name"] != nil {
			return fmt.Errorf("invalid initialize clientInfo: %#v", clientInfo)
		}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"userAgent": "codex-cli/99.0.0"},
		}); err != nil {
			return err
		}
		notification, err := readObject(connection)
		if err != nil {
			return err
		}
		if notification["method"] != "initialized" {
			return errors.New("initialize was not followed by initialized")
		}
		initialized <- struct{}{}

		request, err = readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/read" {
			return errors.New("expected thread/read")
		}
		params, _ = request["params"].(map[string]any)
		if params["threadId"] != "thread-1" || params["excludeTurns"] != true {
			return fmt.Errorf("invalid thread/read params: %#v", params)
		}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"thread": map[string]any{"id": "thread-1", "status": "active"}},
		}); err != nil {
			return err
		}
		request, err = readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/turns/list" {
			return errors.New("expected thread/turns/list")
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"data": []any{
				map[string]any{"id": "new", "items": []any{map[string]any{"id": "large", "type": "agentMessage", "text": largeText}}},
				map[string]any{"id": "old", "items": []any{map[string]any{"id": "plan", "type": "plan", "text": "old"}}},
			}},
		})
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	payload, err := client.ReadThread(ctx, "thread-1")
	if err != nil {
		t.Fatal(err)
	}
	<-initialized
	if len(payload.Entries) != 2 || payload.Entries[1].Text != largeText {
		t.Fatalf("large history was not normalized: %#v", payload)
	}
	if payload.Entries[0].TurnID != "old" || payload.Entries[1].TurnID != "new" {
		t.Fatal("descending page was not restored to chronological order")
	}
}

func TestReadThreadTreatsFreshMissingSourceRolloutAsEmpty(t *testing.T) {
	rollout := filepath.Join(t.TempDir(), "not-created.jsonl")
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil || request["method"] != "thread/read" {
			return fmt.Errorf("expected thread/read: %v", err)
		}
		params, _ := request["params"].(map[string]any)
		if params["threadId"] != "thread-1" || params["excludeTurns"] != true {
			return fmt.Errorf("invalid thread/read params: %#v", params)
		}
		metadata := freshThreadMetadata("thread-1", "/workspace/work/example", rollout)
		metadata["model"] = "gpt-6-astra"
		metadata["reasoningEffort"] = "max"
		metadata["status"] = map[string]any{"type": "notLoaded"}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"thread": metadata},
		}); err != nil {
			return err
		}
		request, err = readObject(connection)
		if err != nil || request["method"] != "thread/turns/list" {
			return fmt.Errorf("expected thread/turns/list: %v", err)
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "error": map[string]any{
				"code":    -32600,
				"message": "invalid paginated history lineage for thread-1: missing source rollout",
			},
		})
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	transcript, err := client.ReadThread(ctx, "thread-1")
	if err != nil {
		t.Fatal(err)
	}
	if transcript.ThreadID != "thread-1" || transcript.Status != "notLoaded" ||
		transcript.Model != "gpt-6-astra" || transcript.ReasoningEffort != "max" {
		t.Fatalf("unexpected transcript metadata: %#v", transcript)
	}
	if transcript.Entries == nil || len(transcript.Entries) != 0 {
		t.Fatalf("empty transcript entries = %#v", transcript.Entries)
	}
}

func TestFreshMissingSourceRolloutDetectionFailsClosed(t *testing.T) {
	missingRollout := filepath.Join(t.TempDir(), "not-created.jsonl")
	matchingError := &rpcCallError{
		code:    -32600,
		message: "invalid paginated history lineage for thread-1: missing source rollout",
	}
	tests := map[string]func(map[string]any) error{
		"different RPC response": func(_ map[string]any) error {
			return &rpcCallError{code: -32600, message: "missing source rollout"}
		},
		"active thread": func(thread map[string]any) error {
			thread["status"] = map[string]any{"type": "active"}
			return matchingError
		},
		"terminal source": func(thread map[string]any) error {
			thread["source"] = "cli"
			return matchingError
		},
		"existing rollout": func(thread map[string]any) error {
			if err := os.WriteFile(missingRollout, []byte("materialized\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return matchingError
		},
		"nonempty history": func(thread map[string]any) error {
			thread["turns"] = []any{map[string]any{"id": "turn-1"}}
			return matchingError
		},
		"missing history": func(thread map[string]any) error {
			delete(thread, "turns")
			return matchingError
		},
		"null history": func(thread map[string]any) error {
			thread["turns"] = nil
			return matchingError
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			if name == "existing rollout" {
				t.Cleanup(func() { _ = os.Remove(missingRollout) })
			}
			thread := freshThreadMetadata("thread-1", "/workspace/work/example", missingRollout)
			err := mutate(thread)
			client := newTestClient("/tmp/codex-not-connected.sock")
			if client.freshThreadMissingSourceRollout(thread, "thread-1", err) {
				t.Fatal("invalid thread metadata was accepted as a fresh missing rollout")
			}
		})
	}
}

func TestVerifyThreadBindsIDToCanonicalWorkingDirectory(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index := 0; index < 2; index++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != "thread/read" {
				return errors.New("expected thread/read")
			}
			if err := writeObject(connection, map[string]any{
				"id": request["id"], "result": map[string]any{"thread": map[string]any{
					"id": "thread-1", "cwd": "/workspace/work/example",
				}},
			}); err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.VerifyThread(ctx, "thread-1", "/workspace/work/example"); err != nil {
		t.Fatal(err)
	}
	if err := client.VerifyThread(ctx, "thread-1", "/workspace/work/other"); err == nil {
		t.Fatal("cross-mapped thread directory was accepted")
	}
}

func TestStartThreadRejectsWrongWorkingDirectory(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/start" {
			return errors.New("expected thread/start")
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"thread": map[string]any{
				"id": "thread-1", "cwd": "/workspace/work/other",
			}},
		})
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := client.StartThread(ctx, "/workspace/work/example", map[string]string{
		"DEV_SESSION_WORKSPACE": "/workspace",
	})
	if err == nil || !strings.Contains(err.Error(), "working directory") {
		t.Fatalf("wrong-directory start result = %v", err)
	}
}

func TestThreadLifecycleInstructionsCoverStartResumeAndFork(t *testing.T) {
	for _, sandbox := range []string{"read-only", "danger-full-access"} {
		t.Run(sandbox, func(t *testing.T) {
			policy := ThreadPolicy{
				DeveloperInstructions: "Review the assigned change. Do not edit source.", Sandbox: sandbox, ApprovalPolicy: "never",
				MCPServer: &ThreadMCPServer{Name: "team_bus", Command: "/usr/bin/team-bus", Args: []string{"--member", "reviewer0"}, Tool: "report"},
			}
			combined := sessionLifecycleDeveloperInstructions + "\n\n" + policy.DeveloperInstructions
			methods := []string{
				"thread/start",
				"thread/resume",
				"thread/resume",
				"thread/resume",
				"thread/turns/list",
				"thread/resume",
				"thread/turns/list",
				"thread/fork",
			}
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				for index, method := range methods {
					if index == 1 {
						if err := acceptWarmExecutionPreparation(connection, policy); err != nil {
							return err
						}
					}
					request, err := readObject(connection)
					if err != nil {
						return err
					}
					if request["method"] != method {
						return fmt.Errorf("request %d = %#v, want %s", index, request, method)
					}
					params, _ := request["params"].(map[string]any)
					switch index {
					case 0, 1, 7:
						if params["developerInstructions"] != combined || params["sandbox"] != sandbox || params["approvalPolicy"] != "never" {
							return fmt.Errorf("%s omitted member policy: %#v", method, params)
						}
						if err := checkThreadMCPConfig(params, policy.MCPServer); err != nil {
							return fmt.Errorf("%s: %w", method, err)
						}
					case 5:
						if params["developerInstructions"] != sessionLifecycleDeveloperInstructions {
							return fmt.Errorf("root reconciliation omitted lifecycle instructions: %#v", params)
						}
					case 2, 3:
						if _, exists := params["developerInstructions"]; exists {
							return fmt.Errorf("generic resume replaced retained instructions: %#v", params)
						}
						if _, exists := params["config"]; exists {
							return fmt.Errorf("generic resume gained member MCP config: %#v", params)
						}
					}
					result := map[string]any{}
					switch index {
					case 0:
						result["thread"] = map[string]any{
							"id": "thread-1", "cwd": "/workspace/work/example",
						}
					case 1:
						result["thread"] = map[string]any{
							"id": "thread-1", "cwd": "/workspace/work/example",
						}
					case 4, 6:
						result["data"] = []any{}
					case 7:
						result["thread"] = map[string]any{
							"id": "thread-fork", "cwd": "/workspace/work/fork",
							"forkedFromId": "thread-1",
						}
					}
					if err := writeObject(connection, map[string]any{
						"id": request["id"], "result": result,
					}); err != nil {
						return err
					}
				}
				return nil
			})
			client := NewWithOptions(socket, ClientOptions{
				DeveloperInstructions:              sessionLifecycleDeveloperInstructions,
				PreserveThreadInstructionsOnResume: true,
			})
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			environment := map[string]string{"DEV_SESSION_WORKSPACE": "/workspace"}
			if _, err := client.StartThreadWithSettings(ctx, "/workspace/work/example", environment,
				ThreadSettings{Policy: policy}); err != nil {
				t.Fatal(err)
			}
			if _, err := client.ResumeThreadWithSettings(ctx, "thread-1", "/workspace/work/example", environment,
				ThreadSettings{Policy: policy}); err != nil {
				t.Fatal(err)
			}
			if err := client.resumeThread(ctx, "thread-1"); err != nil {
				t.Fatal(err)
			}
			client.watchedMu.Lock()
			client.watched["thread-1"] = 1
			client.retainTurnHistory("thread-1", true)
			client.watchedMu.Unlock()
			if err := client.resumeWatched(ctx, "thread-1"); err != nil {
				t.Fatal(err)
			}
			if err := client.ReconcileThreadInstructions(ctx, "thread-1"); err != nil {
				t.Fatal(err)
			}
			if _, err := client.ForkThread(
				ctx, "thread-1", "/workspace/work/fork", environment, ThreadSettings{Policy: policy},
			); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func acceptWarmExecutionPreparation(connection *websocket.Conn, policy ThreadPolicy) error {
	request, err := readObject(connection)
	if err != nil || request["method"] != "thread/read" {
		return fmt.Errorf("missing passive execution lookup: %#v, %v", request, err)
	}
	if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{"thread": map[string]any{"id": "thread-1", "status": map[string]any{"type": "idle"}}}}); err != nil {
		return err
	}
	return acceptExecutionPolicyUpdate(connection, policy)
}

func acceptExecutionPolicyUpdate(connection *websocket.Conn, policy ThreadPolicy) error {
	request, err := readObject(connection)
	if err != nil {
		return err
	}
	params, _ := request["params"].(map[string]any)
	if request["method"] != "thread/settings/update" || params["threadId"] != "thread-1" || params["approvalPolicy"] != policy.ApprovalPolicy {
		return fmt.Errorf("missing warm-thread execution update: %#v", request)
	}
	if policy.Sandbox == "danger-full-access" {
		sandbox, _ := params["sandboxPolicy"].(map[string]any)
		if sandbox["type"] != "dangerFullAccess" {
			return fmt.Errorf("missing full-access permission update: %#v", params)
		}
	} else if _, exists := params["sandboxPolicy"]; exists {
		return fmt.Errorf("legacy sandbox policy was changed: %#v", params)
	}
	return writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{}})
}

func checkThreadMCPConfig(params map[string]any, expected *ThreadMCPServer) error {
	config, ok := params["config"].(map[string]any)
	if !ok {
		return fmt.Errorf("missing thread config: %#v", params)
	}
	servers, ok := config["mcp_servers"].(map[string]any)
	if !ok || len(servers) != 1 {
		return fmt.Errorf("MCP servers = %#v", config["mcp_servers"])
	}
	server, ok := servers[expected.Name].(map[string]any)
	if !ok || server["command"] != expected.Command || server["required"] != true {
		return fmt.Errorf("MCP server = %#v", servers[expected.Name])
	}
	args, ok := server["args"].([]any)
	if !ok || len(args) != len(expected.Args) {
		return fmt.Errorf("MCP args = %#v", server["args"])
	}
	for i, arg := range expected.Args {
		if args[i] != arg {
			return fmt.Errorf("MCP arg %d = %#v", i, args[i])
		}
	}
	enabled, ok := server["enabled_tools"].([]any)
	if !ok || len(enabled) != 1 || enabled[0] != expected.Tool {
		return fmt.Errorf("enabled MCP tools = %#v", server["enabled_tools"])
	}
	tools, ok := server["tools"].(map[string]any)
	if !ok || len(tools) != 1 {
		return fmt.Errorf("MCP tools = %#v", server["tools"])
	}
	tool, ok := tools[expected.Tool].(map[string]any)
	if !ok || len(tool) != 1 || tool["approval_mode"] != "approve" {
		return fmt.Errorf("MCP tool policy = %#v", tools[expected.Tool])
	}
	return nil
}

func TestValidateThreadMCPServer(t *testing.T) {
	valid := ThreadMCPServer{Name: "team_bus", Command: "/usr/bin/team-bus", Args: []string{"--member", "reviewer0"}, Tool: "report"}
	for _, test := range []struct {
		name   string
		change func(*ThreadMCPServer)
	}{
		{"unsafe server name", func(s *ThreadMCPServer) { s.Name = "team.bus" }},
		{"unsafe tool name", func(s *ThreadMCPServer) { s.Tool = "report/work" }},
		{"relative command", func(s *ThreadMCPServer) { s.Command = "team-bus" }},
		{"unclean command", func(s *ThreadMCPServer) { s.Command = "/usr/../bin/team-bus" }},
		{"missing args", func(s *ThreadMCPServer) { s.Args = nil }},
		{"empty arg", func(s *ThreadMCPServer) { s.Args = []string{""} }},
		{"NUL arg", func(s *ThreadMCPServer) { s.Args = []string{"x\x00y"} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := valid
			test.change(&server)
			if err := validateThreadPolicy(ThreadPolicy{MCPServer: &server}); err == nil {
				t.Fatal("invalid MCP server accepted")
			}
		})
	}
	if err := validateThreadPolicy(ThreadPolicy{MCPServer: &valid}); err != nil {
		t.Fatalf("valid MCP server rejected: %v", err)
	}
}

func TestUnscopedSettingsResumePreservesPersistedMemberPolicy(t *testing.T) {
	client := NewWithOptions("/tmp/unconnected-team-policy.sock", ClientOptions{
		DeveloperInstructions:              sessionLifecycleDeveloperInstructions,
		PreserveThreadInstructionsOnResume: true,
	})
	params := client.threadResumeParams("thread-member")
	client.settingsParams(ThreadSettings{Model: "gpt-6-sol"}, params, map[string]any{})
	if _, exists := params["developerInstructions"]; exists {
		t.Fatalf("unscoped settings resume overwrote retained role instructions: %#v", params)
	}
	if _, exists := params["sandbox"]; exists {
		t.Fatalf("unscoped settings resume overwrote retained sandbox: %#v", params)
	}
	if err := validateThreadPolicy(ThreadPolicy{Sandbox: "unknown"}); err == nil {
		t.Fatal("unsupported member sandbox was accepted")
	}
}

func TestProjectIDStartsAndListsOnlyMatchingThreads(t *testing.T) {
	const projectID = "00000000-0000-7000-8000-000000000001"
	const projectKey = "dev-workspace-member:example:reviewer0"
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index, method := range []string{"project/create", "project/read", "thread/start", "thread/list"} {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			params := request["params"].(map[string]any)
			if request["method"] != method {
				return fmt.Errorf("project request %d = %#v", index, request)
			}
			result := map[string]any{}
			switch method {
			case "project/create":
				if params["idempotencyKey"] != projectKey || params["name"] != "example reviewer0" || len(params["roots"].([]any)) != 0 {
					return fmt.Errorf("project/create params = %#v", params)
				}
				result["project"] = map[string]any{"id": projectID, "name": "example reviewer0"}
			case "project/read":
				if params["projectId"] != projectID {
					return fmt.Errorf("project/read params = %#v", params)
				}
				result["project"] = map[string]any{"id": projectID, "name": "example reviewer0"}
			case "thread/start":
				if params["projectId"] != projectID {
					return fmt.Errorf("thread/start params = %#v", params)
				}
				result["thread"] = map[string]any{"id": "thread-1", "cwd": "/workspace/work/example", "projectId": projectID}
			case "thread/list":
				if params["projectId"] != projectID {
					return fmt.Errorf("thread/list params = %#v", params)
				}
				result["data"] = []any{map[string]any{"id": "thread-1", "cwd": "/workspace/work/example", "projectId": projectID}}
			}
			if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	created, err := client.CreateProject(ctx, "example reviewer0", projectKey)
	if err != nil || created.ID != projectID {
		t.Fatalf("created project = %#v, %v", created, err)
	}
	read, err := client.ReadProject(ctx, projectID)
	if err != nil || read.ID != projectID {
		t.Fatalf("read project = %#v, %v", read, err)
	}
	if _, err := client.StartThreadWithSettings(ctx, "/workspace/work/example", nil, ThreadSettings{ProjectID: projectID}); err != nil {
		t.Fatal(err)
	}
	threads, _, err := client.ListThreads(ctx, ThreadListOptions{ProjectID: projectID})
	if err != nil || len(threads) != 1 || threads[0].ProjectID == nil || *threads[0].ProjectID != projectID {
		t.Fatalf("project threads = %#v, %v", threads, err)
	}
	if _, err := client.ResumeThreadWithSettings(ctx, "thread-1", "/workspace/work/example", nil, ThreadSettings{ProjectID: projectID}); err == nil {
		t.Fatal("resume silently ignored project ID")
	}
}

func TestListThreadsStateDBOnly(t *testing.T) {
	const projectID = "00000000-0000-7000-8000-000000000001"
	archived := true
	filtered := ThreadListOptions{
		Cwd: "/workspace/work/example", ProjectID: projectID,
		SourceKinds: []string{"vscode"}, Archived: &archived,
		Limit: 100, SortDirection: "asc", Cursor: "next-page",
	}
	databaseOnly := filtered
	databaseOnly.UseStateDBOnly = true
	for _, test := range []struct {
		name       string
		options    ThreadListOptions
		wantParams string
	}{
		{"default omits field", ThreadListOptions{}, `{}`},
		{"all providers", ThreadListOptions{ModelProviders: []string{}}, `{"modelProviders":[]}`},
		{"selected providers", ThreadListOptions{ModelProviders: []string{"previous", "current"}}, `{"modelProviders":["previous","current"]}`},
		{"false omits field", filtered, `{"archived":true,"cursor":"next-page","cwd":"/workspace/work/example","limit":100,"projectId":"00000000-0000-7000-8000-000000000001","sortDirection":"asc","sourceKinds":["vscode"]}`},
		{"true preserves filters", databaseOnly, `{"archived":true,"cursor":"next-page","cwd":"/workspace/work/example","limit":100,"projectId":"00000000-0000-7000-8000-000000000001","sortDirection":"asc","sourceKinds":["vscode"],"useStateDbOnly":true}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				request, err := readObject(connection)
				if err != nil {
					return err
				}
				params, err := json.Marshal(request["params"])
				if err != nil {
					return err
				}
				if request["method"] != "thread/list" || string(params) != test.wantParams {
					return fmt.Errorf("thread/list request = %#v", request)
				}
				return writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{
						"data": []any{map[string]any{
							"id": "thread-1", "cwd": "/workspace/work/example", "projectId": projectID,
						}},
						"nextCursor": "older-page",
					},
				})
			})
			client := newTestClient(socket)
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			threads, cursor, err := client.ListThreads(ctx, test.options)
			if err != nil {
				t.Fatal(err)
			}
			if len(threads) != 1 || threads[0].ID != "thread-1" || threads[0].Cwd != filtered.Cwd ||
				threads[0].ProjectID == nil || *threads[0].ProjectID != projectID ||
				cursor == nil || *cursor != "older-page" {
				t.Fatalf("thread/list result = %#v, %v", threads, cursor)
			}
		})
	}
}

func TestReadProjectClassifiesOnlyExactMissingIdentity(t *testing.T) {
	const projectID = "dev-workspace-member:missing"
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "project/read" {
			return fmt.Errorf("project lookup = %#v", request)
		}
		return writeObject(connection, map[string]any{"id": request["id"],
			"error": map[string]any{"code": -32602, "message": "project not found: " + projectID}})
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := client.ReadProject(ctx, projectID)
	if !IsProjectNotFound(err, projectID) || IsProjectNotFound(err, "another-project") {
		t.Fatalf("project/read missing classification = %v", err)
	}
}

func TestReadThreadMetadataClassifiesOnlyExactMissingThread(t *testing.T) {
	const threadID = "thread-missing"
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/read" {
			return fmt.Errorf("thread lookup = %#v", request)
		}
		return writeObject(connection, map[string]any{"id": request["id"],
			"error": map[string]any{"code": -32001, "message": "thread not found"}})
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := client.ReadThreadMetadata(ctx, threadID, false)
	if !IsThreadNotFound(err, threadID) || IsThreadNotFound(err, "another-thread") ||
		IsThreadNotFound(&rpcCallError{code: -32001, message: "another error"}, threadID) ||
		IsThreadNotFound(&rpcCallError{code: -32602, message: "thread not found"}, threadID) {
		t.Fatalf("thread/read missing classification = %v", err)
	}
}

func TestReconcileThreadInstructionsDoesNotResumeAnActiveTurn(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/turns/list" {
			return fmt.Errorf("expected idle check, got %#v", request)
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{
				"data": []any{map[string]any{"id": "turn-active", "status": "inProgress"}},
			},
		})
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.ReconcileThreadInstructions(ctx, "thread-1"); err == nil ||
		!strings.Contains(err.Error(), "not idle") {
		t.Fatalf("active reconciliation result = %v", err)
	}
}

func TestReconcileThreadInstructionsWithPolicyPreservesCommonInstructions(t *testing.T) {
	policy := ThreadPolicy{DeveloperInstructions: "Coordinate the ready team members."}
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for _, method := range []string{"thread/turns/list", "thread/resume"} {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != method {
				return fmt.Errorf("expected %s, got %#v", method, request)
			}
			params, _ := request["params"].(map[string]any)
			result := map[string]any{}
			if method == "thread/turns/list" {
				result["data"] = []any{}
			} else if params["developerInstructions"] != sessionLifecycleDeveloperInstructions+"\n\n"+policy.DeveloperInstructions {
				return fmt.Errorf("reconciled policy = %#v", params)
			}
			if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
				return err
			}
		}
		return nil
	})
	client := NewWithOptions(socket, ClientOptions{
		DeveloperInstructions:              sessionLifecycleDeveloperInstructions,
		PreserveThreadInstructionsOnResume: true,
	})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.ReconcileThreadInstructionsWithPolicy(ctx, "thread-1", policy); err != nil {
		t.Fatal(err)
	}
}

func TestResolveNewThreadSettingsDefaultsToXhigh(t *testing.T) {
	models := []Model{
		{
			Model: testThreadDefaults.Model, DisplayName: "GPT-6 Astra",
			DefaultReasoningEffort: "medium",
			SupportedReasoningEfforts: []ReasoningEffortOption{
				{ReasoningEffort: "medium"}, {ReasoningEffort: "xhigh"},
			},
		},
		{
			Model: "bounded", DisplayName: "Bounded", DefaultReasoningEffort: "high",
			SupportedReasoningEfforts: []ReasoningEffortOption{
				{ReasoningEffort: "medium"}, {ReasoningEffort: "high"},
			},
		},
	}

	settings, err := ResolveNewThreadSettings(models, ThreadSettings{}, testThreadDefaults)
	if err != nil || settings.Model != testThreadDefaults.Model || settings.ReasoningEffort != "xhigh" {
		t.Fatalf("default settings = %#v, %v", settings, err)
	}
	settings, err = ResolveNewThreadSettings(models, ThreadSettings{Model: "bounded"}, testThreadDefaults)
	if err != nil || settings.Model != "bounded" || settings.ReasoningEffort != "high" {
		t.Fatalf("bounded settings = %#v, %v", settings, err)
	}
	settings, err = ResolveNewThreadSettings(models, ThreadSettings{
		Model: testThreadDefaults.Model, ReasoningEffort: "medium",
	}, testThreadDefaults)
	if err != nil || settings.ReasoningEffort != "medium" {
		t.Fatalf("explicit settings = %#v, %v", settings, err)
	}
}

func TestResolveNewThreadSettingsRejectsInvalidCatalogAndSelections(t *testing.T) {
	defaultModel := Model{
		Model: testThreadDefaults.Model, DisplayName: "GPT-6 Astra",
		DefaultReasoningEffort:    "medium",
		SupportedReasoningEfforts: []ReasoningEffortOption{{ReasoningEffort: "medium"}},
	}
	for _, testCase := range []struct {
		name      string
		models    []Model
		requested ThreadSettings
		message   string
	}{
		{"no default", []Model{{Model: "other"}}, ThreadSettings{}, "required default Codex model"},
		{"duplicate default", []Model{defaultModel, defaultModel}, ThreadSettings{}, "more than one"},
		{"default lacks xhigh", []Model{defaultModel}, ThreadSettings{}, "required default reasoning effort"},
		{"missing model", []Model{defaultModel}, ThreadSettings{Model: "missing"}, "not available"},
		{"unsupported effort", []Model{defaultModel}, ThreadSettings{Model: testThreadDefaults.Model, ReasoningEffort: "max"}, "not available"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := ResolveNewThreadSettings(testCase.models, testCase.requested, testThreadDefaults)
			if err == nil || !strings.Contains(err.Error(), testCase.message) {
				t.Fatalf("resolution error = %v", err)
			}
		})
	}
}

func TestResolveForkThreadSettingsUsesInheritedSourceSettings(t *testing.T) {
	models := []Model{
		{
			Model: testThreadDefaults.Model, DisplayName: "GPT-6 Astra",
			SupportedReasoningEfforts: []ReasoningEffortOption{
				{ReasoningEffort: "medium"}, {ReasoningEffort: "xhigh"},
			},
		},
		{
			Model: "source-model", DisplayName: "Source Model",
			SupportedReasoningEfforts: []ReasoningEffortOption{
				{ReasoningEffort: "medium"}, {ReasoningEffort: "high"},
			},
		},
	}
	source := ThreadSettings{Model: "source-model", ReasoningEffort: "medium"}

	settings, err := ResolveForkThreadSettings(
		models, source, ThreadSettings{ReasoningEffort: "high"},
	)
	if err != nil || settings.Model != "source-model" || settings.ReasoningEffort != "high" {
		t.Fatalf("effort-only fork settings = %#v, %v", settings, err)
	}
	settings, err = ResolveForkThreadSettings(
		models, source, ThreadSettings{Model: testThreadDefaults.Model},
	)
	if err != nil || settings.Model != testThreadDefaults.Model || settings.ReasoningEffort != "medium" {
		t.Fatalf("model-only fork settings = %#v, %v", settings, err)
	}
	_, err = ResolveForkThreadSettings(
		models, source, ThreadSettings{ReasoningEffort: "xhigh"},
	)
	if err == nil || !strings.Contains(err.Error(), "Source Model") {
		t.Fatalf("unsupported inherited-model effort error = %v", err)
	}
	source.ReasoningEffort = "high"
	_, err = ResolveForkThreadSettings(
		models, source, ThreadSettings{Model: testThreadDefaults.Model},
	)
	if err == nil || !strings.Contains(err.Error(), "GPT-6 Astra") {
		t.Fatalf("unsupported inherited effort on overridden model error = %v", err)
	}
}

func TestModelsSettingsAndForkUseSupportedAppServerContracts(t *testing.T) {
	rollout := settingsRollout(t, "default")
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index := 0; index < 7; index++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			params, _ := request["params"].(map[string]any)
			switch index {
			case 0:
				if request["method"] != "model/list" {
					return fmt.Errorf("expected model/list, got %v", request["method"])
				}
				err = writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{
					"data": []any{map[string]any{
						"id": "model-id", "model": "gpt-test", "displayName": "GPT Test",
						"isDefault": true, "defaultReasoningEffort": "high",
						"supportedReasoningEfforts": []any{map[string]any{"reasoningEffort": "high"}},
					}}, "nextCursor": nil,
				}})
			case 1:
				if request["method"] != "thread/resume" || params["threadId"] != "thread-source" ||
					params["developerInstructions"] != sessionLifecycleDeveloperInstructions {
					return fmt.Errorf("expected settings subscription, got %#v", request)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{
						"thread": map[string]any{"id": "thread-source"},
					},
				})
			case 2, 3:
				if request["method"] != "thread/read" || params["threadId"] != "thread-source" {
					return fmt.Errorf("expected settings read, got %#v", request)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"thread": map[string]any{
						"id": "thread-source", "model": "old-model", "reasoningEffort": "medium", "path": rollout,
					}},
				})
			case 4:
				if request["method"] != "thread/settings/update" || params["model"] != "gpt-test" ||
					params["effort"] != "high" {
					return fmt.Errorf("invalid settings request: %#v", request)
				}
				if _, exists := params["collaborationMode"]; exists {
					return fmt.Errorf("model update overwrote collaboration mode: %#v", request)
				}
				if err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{},
				}); err == nil {
					err = writeObject(connection, map[string]any{
						"method": "thread/settings/updated", "params": map[string]any{
							"threadId": "thread-source", "threadSettings": map[string]any{
								"model": "gpt-test", "effort": "high",
								"collaborationMode": map[string]any{"mode": "default"},
							},
						},
					})
				}
			case 5:
				if request["method"] != "thread/turns/list" || params["threadId"] != "thread-source" {
					return fmt.Errorf("expected source idle check, got %#v", request)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": []any{}},
				})
			case 6:
				if request["method"] != "thread/fork" || params["threadId"] != "thread-source" ||
					params["cwd"] != "/workspace/work/fork" || params["model"] != "gpt-test" ||
					params["developerInstructions"] != sessionLifecycleDeveloperInstructions {
					return fmt.Errorf("invalid fork request: %#v", request)
				}
				err = writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{
					"thread": map[string]any{
						"id": "thread-fork", "cwd": "/workspace/work/fork", "forkedFromId": "thread-source",
					},
				}})
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	models, err := client.ListModels(ctx)
	if err != nil || len(models) != 1 || models[0].Model != "gpt-test" {
		t.Fatalf("models = %#v, %v", models, err)
	}
	model, effort := "gpt-test", "high"
	update := ThreadSettingsUpdate{Model: &model, ReasoningEffort: &effort}
	if _, err := client.UpdateThreadSettings(ctx, "thread-source", update); err != nil {
		t.Fatal(err)
	}
	settings := ThreadSettings{Model: model, ReasoningEffort: effort}
	id, err := client.ForkThread(ctx, "thread-source", "/workspace/work/fork", map[string]string{
		"DEV_SESSION_WORKSPACE": "/workspace",
	}, settings)
	if err != nil || id != "thread-fork" {
		t.Fatalf("fork = %q, %v", id, err)
	}
}

func TestCollaborationModesAndNotifications(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil || request["method"] != "collaborationMode/list" {
			return fmt.Errorf("expected collaborationMode/list: %v", err)
		}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"data": []any{
				map[string]any{"name": "Plan", "mode": "plan", "reasoning_effort": "medium"},
				map[string]any{"name": "Default", "mode": "default"},
				map[string]any{"name": "Review", "mode": "review"},
			}},
		}); err != nil {
			return err
		}
		if err := writeObject(connection, map[string]any{
			"method": "thread/settings/updated", "params": map[string]any{
				"threadId": "thread-1", "threadSettings": map[string]any{
					"model": "gpt-6-astra", "effort": "xhigh",
					"collaborationMode": map[string]any{"mode": "plan"},
				},
			},
		}); err != nil {
			return err
		}
		request, err = readObject(connection)
		if err != nil || request["method"] != "thread/read" {
			return fmt.Errorf("expected thread/read: %v", err)
		}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"thread": map[string]any{
				"id": "thread-1", "status": "idle", "model": "terminal-model", "reasoningEffort": "high",
			}},
		}); err != nil {
			return err
		}
		request, err = readObject(connection)
		if err != nil || request["method"] != "thread/turns/list" {
			return fmt.Errorf("expected thread/turns/list: %v", err)
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"data": []any{}},
		})
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	modes, err := client.ListCollaborationModes(ctx)
	if err != nil || len(modes) != 3 || modes[0].Mode != "plan" ||
		modes[1].Mode != "default" || modes[2].Mode != "review" {
		t.Fatalf("collaboration modes = %#v, %v", modes, err)
	}
	thread, err := client.ReadThread(ctx, "thread-1")
	if err != nil {
		t.Fatal(err)
	}
	if thread.Model != "terminal-model" || thread.ReasoningEffort != "high" ||
		thread.CollaborationMode != "plan" {
		t.Fatalf("cached thread settings = %#v", thread)
	}
}

func TestCollaborationModeFromRolloutUsesLatestPersistedSettings(t *testing.T) {
	path := settingsRollout(t, "default")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	entry := map[string]any{
		"type": "event_msg", "payload": map[string]any{
			"type": "thread_settings_applied",
			"thread_settings": map[string]any{
				"collaboration_mode": map[string]any{"mode": "plan"},
			},
		},
	}
	data, err := json.Marshal(entry)
	if err == nil {
		_, err = file.Write(append(data, '\n'))
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	mode, err := collaborationModeFromRollout(path)
	if err != nil || mode != "plan" {
		t.Fatalf("latest rollout mode = %q, %v", mode, err)
	}
}

func TestCollaborationModeUpdatePreservesModelAndReasoningEffort(t *testing.T) {
	rollout := settingsRollout(t, "default")
	updateAcknowledged := make(chan struct{})
	sendInterleavedNotification := make(chan struct{})
	interleavedNotificationObserved := make(chan struct{})
	sendMatchingNotification := make(chan struct{})
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		if err := writeObject(connection, map[string]any{
			"method": "thread/settings/updated", "params": map[string]any{
				"threadId": "thread-1", "threadSettings": map[string]any{
					"model": "stale-model", "effort": "medium",
					"collaborationMode": map[string]any{"mode": "default"},
				},
			},
		}); err != nil {
			return err
		}
		for index := 0; index < 4; index++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			params, _ := request["params"].(map[string]any)
			if index == 0 {
				if request["method"] != "thread/resume" || params["threadId"] != "thread-1" ||
					params["developerInstructions"] != sessionLifecycleDeveloperInstructions {
					return fmt.Errorf("expected settings subscription: %#v", request)
				}
				if err := writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{
						"thread": map[string]any{"id": "thread-1"},
					},
				}); err != nil {
					return err
				}
				continue
			}
			if index == 1 || index == 2 {
				if request["method"] != "thread/read" || params["threadId"] != "thread-1" {
					return fmt.Errorf("expected settings read: %#v", request)
				}
				if err := writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"thread": map[string]any{
						"id": "thread-1", "model": "gpt-6-astra", "reasoningEffort": "xhigh", "path": rollout,
					}},
				}); err != nil {
					return err
				}
				continue
			}
			mode, _ := params["collaborationMode"].(map[string]any)
			settings, _ := mode["settings"].(map[string]any)
			if request["method"] != "thread/settings/update" || mode["mode"] != "plan" ||
				settings["model"] != "gpt-6-astra" || settings["reasoning_effort"] != "xhigh" {
				return fmt.Errorf("mode update changed current settings: %#v", request)
			}
			if instructions, exists := settings["developer_instructions"]; !exists || instructions != nil {
				return fmt.Errorf("mode update replaced built-in instructions: %#v", request)
			}
			if _, exists := params["model"]; exists {
				return fmt.Errorf("mode update redundantly overwrote model: %#v", request)
			}
			if _, exists := params["effort"]; exists {
				return fmt.Errorf("mode update redundantly overwrote effort: %#v", request)
			}
			if err := writeObject(connection, map[string]any{
				"id": request["id"], "result": map[string]any{},
			}); err != nil {
				return err
			}
			close(updateAcknowledged)
			<-sendInterleavedNotification
			if err := writeObject(connection, map[string]any{
				"method": "thread/settings/updated", "params": map[string]any{
					"threadId": "thread-1", "threadSettings": map[string]any{
						"model": "other-model", "effort": "high",
						"collaborationMode": map[string]any{"mode": "plan"},
					},
				},
			}); err != nil {
				return err
			}
			close(interleavedNotificationObserved)
			<-sendMatchingNotification
			return writeObject(connection, map[string]any{
				"method": "thread/settings/updated", "params": map[string]any{
					"threadId": "thread-1", "threadSettings": map[string]any{
						"model": "gpt-6-astra", "effort": "xhigh",
						"collaborationMode": map[string]any{"mode": "plan"},
					},
				},
			})
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	defer closeTestChannel(sendInterleavedNotification)
	defer closeTestChannel(sendMatchingNotification)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mode := "plan"
	type result struct {
		settings ThreadSettings
		err      error
	}
	resultChannel := make(chan result, 1)
	go func() {
		settings, err := client.UpdateThreadSettings(
			ctx, "thread-1", ThreadSettingsUpdate{CollaborationMode: &mode},
		)
		resultChannel <- result{settings: settings, err: err}
	}()
	select {
	case <-updateAcknowledged:
	case <-ctx.Done():
		t.Fatal("settings update was not acknowledged")
	}
	select {
	case result := <-resultChannel:
		t.Fatalf("settings update returned before notification: %#v, %v", result.settings, result.err)
	case <-time.After(50 * time.Millisecond):
	}
	close(sendInterleavedNotification)
	select {
	case <-interleavedNotificationObserved:
	case <-ctx.Done():
		t.Fatal("interleaved settings notification was not delivered")
	}
	select {
	case result := <-resultChannel:
		t.Fatalf("settings update accepted an interleaved snapshot: %#v, %v", result.settings, result.err)
	case <-time.After(50 * time.Millisecond):
	}
	close(sendMatchingNotification)
	var outcome result
	select {
	case outcome = <-resultChannel:
	case <-ctx.Done():
		t.Fatal("settings update did not return after notification")
	}
	settings, err := outcome.settings, outcome.err
	if err != nil || settings.Model != "gpt-6-astra" ||
		settings.ReasoningEffort != "xhigh" || settings.CollaborationMode != "plan" {
		t.Fatalf("updated settings = %#v, %v", settings, err)
	}
}

func TestCollaborationModeUpdateUsesAStableSettingsSnapshot(t *testing.T) {
	rollout := settingsRollout(t, "default")
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index := 0; index < 6; index++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			params, _ := request["params"].(map[string]any)
			if index == 0 {
				if request["method"] != "thread/resume" || params["threadId"] != "thread-1" ||
					params["developerInstructions"] != sessionLifecycleDeveloperInstructions {
					return fmt.Errorf("expected settings subscription: %#v", request)
				}
				if err := writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{},
				}); err != nil {
					return err
				}
				continue
			}
			if index < 5 {
				if request["method"] != "thread/read" || params["threadId"] != "thread-1" {
					return fmt.Errorf("expected stable settings read: %#v", request)
				}
				model, effort := "gpt-new", "xhigh"
				if index == 1 {
					model, effort = "gpt-old", "medium"
				}
				if err := writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"thread": map[string]any{
						"id": "thread-1", "model": model, "reasoningEffort": effort, "path": rollout,
					}},
				}); err != nil {
					return err
				}
				continue
			}
			mode, _ := params["collaborationMode"].(map[string]any)
			settings, _ := mode["settings"].(map[string]any)
			if request["method"] != "thread/settings/update" || mode["mode"] != "plan" ||
				settings["model"] != "gpt-new" || settings["reasoning_effort"] != "xhigh" {
				return fmt.Errorf("mode update used a torn settings snapshot: %#v", request)
			}
			if instructions, exists := settings["developer_instructions"]; !exists || instructions != nil {
				return fmt.Errorf("mode update replaced built-in instructions: %#v", request)
			}
			if err := writeObject(connection, map[string]any{
				"id": request["id"], "result": map[string]any{},
			}); err != nil {
				return err
			}
			return writeObject(connection, map[string]any{
				"method": "thread/settings/updated", "params": map[string]any{
					"threadId": "thread-1", "threadSettings": map[string]any{
						"model": "gpt-new", "effort": "xhigh",
						"collaborationMode": map[string]any{"mode": "plan"},
					},
				},
			})
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mode := "plan"
	settings, err := client.UpdateThreadSettings(
		ctx, "thread-1", ThreadSettingsUpdate{CollaborationMode: &mode},
	)
	if err != nil || settings.Model != "gpt-new" ||
		settings.ReasoningEffort != "xhigh" || settings.CollaborationMode != "plan" {
		t.Fatalf("updated stable settings = %#v, %v", settings, err)
	}
}

func TestSettingsUpdateRejectsClearingReasoningEffort(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "missing.sock")
	client := newTestClient(socket)
	defer client.Close()
	ctx := context.Background()
	model, automatic := "gpt-new", ""
	_, err := client.UpdateThreadSettings(
		ctx,
		"thread-1",
		ThreadSettingsUpdate{Model: &model, ReasoningEffort: &automatic},
	)
	if err == nil || !strings.Contains(err.Error(), "cannot clear reasoning effort") {
		t.Fatalf("automatic settings error = %v", err)
	}
}

func TestNoOpCollaborationModeUpdateReturnsWithoutWaitingForANotification(t *testing.T) {
	rollout := settingsRollout(t, "default")
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index, method := range []string{"thread/resume", "thread/read", "thread/read"} {
			request, err := readObject(connection)
			if err != nil || request["method"] != method {
				return fmt.Errorf("request %d = %#v, %v", index, request, err)
			}
			result := map[string]any{}
			if method == "thread/read" {
				result["thread"] = map[string]any{
					"id": "thread-1", "model": "gpt-6-astra", "reasoningEffort": "xhigh", "path": rollout,
				}
			}
			if err := writeObject(connection, map[string]any{
				"id": request["id"], "result": result,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mode := "default"
	settings, err := client.UpdateThreadSettings(
		ctx,
		"thread-1",
		ThreadSettingsUpdate{CollaborationMode: &mode},
	)
	if err != nil || settings.CollaborationMode != mode {
		t.Fatalf("no-op settings = %#v, %v", settings, err)
	}
}

func TestQueueUsesFIFOAppServerContracts(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index := 0; index < 10; index++ {
			if index == 7 {
				if err := acceptWarmExecutionPreparation(connection, ThreadPolicy{Sandbox: "danger-full-access", ApprovalPolicy: "never"}); err != nil {
					return err
				}
			}
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			params, _ := request["params"].(map[string]any)
			switch index {
			case 0, 1:
				if request["method"] != "thread/queue/list" || params["threadId"] != "thread-1" {
					return fmt.Errorf("invalid queue list: %#v", request)
				}
				if index == 1 && params["cursor"] != "next" {
					return fmt.Errorf("invalid queue cursor: %#v", params)
				}
				result := map[string]any{
					"data": []any{map[string]any{
						"id": "queued-1", "clientUserMessageId": "client-1",
						"input": []any{map[string]any{"type": "text", "text": "first"}},
					}},
					"nextCursor": "next",
				}
				if index == 1 {
					result = map[string]any{
						"data": []any{map[string]any{
							"id": "queued-2", "clientUserMessageId": "client-2",
							"input": []any{map[string]any{"type": "text", "text": "second"}},
						}},
						"nextCursor": nil,
					}
				}
				err = writeObject(connection, map[string]any{"id": request["id"], "result": result})
			case 2:
				if request["method"] != "thread/queue/add" || params["threadId"] != "thread-1" {
					return fmt.Errorf("invalid queue add: %#v", request)
				}
				clientID, _ := params["clientUserMessageId"].(string)
				if clientID == "" {
					return errors.New("queue add omitted client message id")
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "error": map[string]any{
						"code": -32603, "message": "response was lost after queue persistence",
					},
				})
			case 3:
				if request["method"] != "thread/queue/list" || params["threadId"] != "thread-1" {
					return fmt.Errorf("invalid queue reconciliation: %#v", request)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": []any{map[string]any{
						"id": "queued-3", "clientUserMessageId": "queue-attempt-1",
						"input": []any{map[string]any{"type": "text", "text": "third"}},
					}}, "nextCursor": nil},
				})
			case 4:
				if request["method"] != "thread/queue/list" || params["threadId"] != "thread-1" {
					return fmt.Errorf("invalid queue delete lookup: %#v", request)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": []any{map[string]any{
						"id": "queued-1", "clientUserMessageId": "client-1",
						"input": []any{map[string]any{"type": "text", "text": "first"}},
					}}, "nextCursor": nil},
				})
			case 5:
				if request["method"] != "thread/queue/delete" || params["queuedSubmissionId"] != "queued-1" {
					return fmt.Errorf("invalid queue delete: %#v", request)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"deleted": true},
				})
			case 6:
				if request["method"] != "thread/queue/list" || params["threadId"] != "thread-1" {
					return fmt.Errorf("invalid start target lookup: %#v", request)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": []any{map[string]any{
						"id": "queued-2", "clientUserMessageId": "client-2",
						"input": []any{map[string]any{"type": "text", "text": "second"}},
					}}, "nextCursor": nil},
				})
			case 7:
				if request["method"] != "thread/resume" || params["threadId"] != "thread-1" ||
					!strings.Contains(stringValue(params["developerInstructions"]), "member queue policy") ||
					params["sandbox"] != "danger-full-access" || params["approvalPolicy"] != "never" {
					return fmt.Errorf("invalid queue resume: %#v", request)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"thread": map[string]any{"id": "thread-1"}},
				})
			case 8:
				if request["method"] != "thread/items/list" || params["threadId"] != "thread-1" {
					return fmt.Errorf("invalid queue start reconciliation: %#v", request)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": []any{}, "nextCursor": nil},
				})
			case 9:
				if request["method"] != "thread/queue/start" || params["threadId"] != "thread-1" ||
					params["queuedSubmissionId"] != "queued-2" {
					return fmt.Errorf("invalid queue start: %#v", request)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"turn": map[string]any{
						"id": "turn-1", "status": "inProgress",
					}},
				})
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entries, err := client.ListQueue(ctx, "thread-1")
	if err != nil || len(entries) != 2 || entries[0].Text != "first" || entries[1].Text != "second" {
		t.Fatalf("queue = %#v, %v", entries, err)
	}
	queued, err := client.Queue(ctx, "thread-1", "third", "queue-attempt-1")
	if err != nil || queued.ID != "queued-3" || queued.Text != "third" {
		t.Fatalf("queued = %#v, %v", queued, err)
	}
	if err := client.DeleteQueueEntry(ctx, "thread-1", "queued-1"); err != nil {
		t.Fatal(err)
	}
	if err := client.StartQueueWithPolicy(ctx, "thread-1", "queued-2", ThreadPolicy{DeveloperInstructions: "member queue policy", Sandbox: "danger-full-access", ApprovalPolicy: "never"}); err != nil {
		t.Fatal(err)
	}
}

func TestSendReturnsAClientCorrelatedReceipt(t *testing.T) {
	tests := []struct {
		name       string
		activeTurn string
		method     string
		steered    bool
	}{
		{name: "idle thread", method: "turn/start"},
		{name: "active turn", activeTurn: "turn-active", method: "turn/steer", steered: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				for index, expected := range []string{
					"thread/resume", "thread/turns/list", test.method,
				} {
					request, err := readObject(connection)
					if err != nil {
						return err
					}
					if request["method"] != expected {
						return fmt.Errorf("request %d = %#v, want %s", index, request, expected)
					}
					params := request["params"].(map[string]any)
					result := map[string]any{}
					switch index {
					case 1:
						turns := []any{}
						if test.activeTurn != "" {
							turns = append(turns, map[string]any{
								"id": test.activeTurn, "status": "inProgress",
							})
						}
						result = map[string]any{"data": turns}
					case 2:
						if params["threadId"] != "thread-1" ||
							params["clientUserMessageId"] != "client-message-1" {
							return fmt.Errorf("uncorrelated message request: %#v", request)
						}
						if test.steered {
							if params["expectedTurnId"] != test.activeTurn {
								return fmt.Errorf("wrong steer turn: %#v", request)
							}
							result = map[string]any{"turnId": test.activeTurn}
						} else {
							result = map[string]any{"turn": map[string]any{"id": "turn-new"}}
						}
					}
					if err := writeObject(connection, map[string]any{
						"id": request["id"], "result": result,
					}); err != nil {
						return err
					}
				}
				return nil
			})
			client := newTestClient(socket)
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			receipt, err := client.Send(ctx, "thread-1", "message", "client-message-1", "")
			if err != nil {
				t.Fatal(err)
			}
			wantTurn := "turn-new"
			if test.steered {
				wantTurn = test.activeTurn
			}
			if receipt.TurnID != wantTurn || receipt.ClientUserMessageID != "client-message-1" ||
				receipt.Steered != test.steered {
				t.Fatalf("send receipt = %#v", receipt)
			}
		})
	}
}

func TestSendRetryReconcilesARecordedAttemptWithoutSubmittingAgain(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/items/list" {
			return fmt.Errorf("retry submitted instead of reconciling: %#v", request)
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{
				"data": []any{map[string]any{
					"turnId": "turn-accepted", "item": map[string]any{
						"id": "message-accepted", "type": "userMessage",
						"clientId": "client-message-retry",
						"content":  []any{map[string]any{"type": "text", "text": "message"}},
					},
				}},
				"nextCursor": nil,
			},
		})
	})
	client := newTestClient(socket)
	defer client.Close()
	if err := client.recordSendAttempt(
		"thread-1", "client-message-retry", "message", "", true,
	); err != nil {
		t.Fatal(err)
	}
	if err := client.markSendSubmitting("thread-1", "client-message-retry"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	receipt, err := client.Send(ctx, "thread-1", "message", "client-message-retry", "")
	if err != nil || receipt.TurnID != "turn-accepted" ||
		receipt.ClientUserMessageID != "client-message-retry" || !receipt.Steered {
		t.Fatalf("reconciled send = %#v, %v", receipt, err)
	}
}

func TestSendRetryReconcilesBeyondTenHistoryPages(t *testing.T) {
	const pageCount = 12
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for pageNumber := 0; pageNumber < pageCount; pageNumber++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != "thread/items/list" {
				return fmt.Errorf("history page %d request = %#v", pageNumber, request)
			}
			params := request["params"].(map[string]any)
			if pageNumber > 0 && params["cursor"] != fmt.Sprintf("page-%d", pageNumber) {
				return fmt.Errorf("history page %d cursor = %v", pageNumber, params["cursor"])
			}
			item := map[string]any{
				"turnId": fmt.Sprintf("turn-%d", pageNumber),
				"item": map[string]any{
					"id": fmt.Sprintf("item-%d", pageNumber), "type": "agentMessage",
				},
			}
			if pageNumber == pageCount-1 {
				item = map[string]any{
					"turnId": "turn-accepted", "item": map[string]any{
						"id": "message-accepted", "type": "userMessage",
						"clientId": "client-long-retry",
						"content":  []any{map[string]any{"type": "text", "text": "message"}},
					},
				}
			}
			var nextCursor any
			if pageNumber+1 < pageCount {
				nextCursor = fmt.Sprintf("page-%d", pageNumber+1)
			}
			if err := writeObject(connection, map[string]any{
				"id": request["id"], "result": map[string]any{
					"data": []any{item}, "nextCursor": nextCursor,
				},
			}); err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	if err := client.recordSendAttempt(
		"thread-1", "client-long-retry", "message", "", false,
	); err != nil {
		t.Fatal(err)
	}
	if err := client.markSendSubmitting("thread-1", "client-long-retry"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	receipt, err := client.Send(ctx, "thread-1", "message", "client-long-retry", "")
	if err != nil || receipt.TurnID != "turn-accepted" || receipt.Steered {
		t.Fatalf("long-history retry = %#v, %v", receipt, err)
	}
}

func TestThreadItemWalkerRejectsMalformedPagination(t *testing.T) {
	item := func(turnID, itemID string) map[string]any {
		return map[string]any{
			"turnId": turnID, "item": map[string]any{"id": itemID, "type": "agentMessage"},
		}
	}
	tests := []struct {
		name  string
		pages []map[string]any
		want  string
	}{
		{
			name: "invalid item",
			pages: []map[string]any{{
				"data": []any{item("", "item-1")}, "nextCursor": nil,
			}},
			want: "invalid item entry",
		},
		{
			name: "repeated item",
			pages: []map[string]any{
				{"data": []any{item("turn-1", "item-1")}, "nextCursor": "page-2"},
				{"data": []any{item("turn-1", "item-1")}, "nextCursor": nil},
			},
			want: `repeated item "item-1"`,
		},
		{
			name: "empty cursor",
			pages: []map[string]any{{
				"data": []any{item("turn-1", "item-1")}, "nextCursor": "",
			}},
			want: "empty pagination cursor",
		},
		{
			name: "repeated cursor",
			pages: []map[string]any{
				{"data": []any{item("turn-1", "item-1")}, "nextCursor": "same"},
				{"data": []any{item("turn-2", "item-2")}, "nextCursor": "same"},
			},
			want: "repeated a pagination cursor",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				for _, page := range test.pages {
					request, err := readObject(connection)
					if err != nil {
						return err
					}
					if request["method"] != "thread/items/list" {
						return fmt.Errorf("history request = %#v", request)
					}
					if err := writeObject(connection, map[string]any{
						"id": request["id"], "result": page,
					}); err != nil {
						return err
					}
				}
				return nil
			})
			client := newTestClient(socket)
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := client.walkThreadItems(ctx, "thread-1", func(threadItemEntry) (bool, error) {
				return false, nil
			})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("walker error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestSendRetryFailsClosedWhileRecordedAttemptIsAbsent(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/items/list" {
			return fmt.Errorf("retry submitted instead of reconciling: %#v", request)
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{
				"data": []any{}, "nextCursor": nil,
			},
		})
	})
	client := newTestClient(socket)
	defer client.Close()
	if err := client.recordSendAttempt(
		"thread-1", "client-message-unknown", "message", "", false,
	); err != nil {
		t.Fatal(err)
	}
	if err := client.markSendSubmitting("thread-1", "client-message-unknown"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := client.Send(ctx, "thread-1", "message", "client-message-unknown", "")
	var unknown *UnknownSendOutcomeError
	if !errors.As(err, &unknown) {
		t.Fatalf("unknown send outcome = %v", err)
	}
}

func TestPreparedSendSurvivesRestartAndRetainsAcceptanceReceipt(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index, expected := range []string{
			"thread/resume", "thread/turns/list", "turn/start",
		} {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != expected {
				return fmt.Errorf("request %d = %#v, want %s", index, request, expected)
			}
			result := map[string]any{}
			if index == 1 {
				result = map[string]any{"data": []any{}}
			} else if index == 2 {
				result = map[string]any{"turn": map[string]any{"id": "turn-plan"}}
			}
			if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
				return err
			}
		}
		return nil
	})
	first := newTestClient(socket)
	if err := first.PrepareSend(
		"thread-1", "Implement the plan.", "client-plan", "plan:digest", false,
	); err != nil {
		t.Fatal(err)
	}
	first.Close()
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.Send(
		ctx, "thread-1", "Implement the plan.", "client-plan", "",
	); err == nil || !strings.Contains(err.Error(), "another action") {
		t.Fatalf("generic replay of plan send error = %v", err)
	}
	if _, err := client.Send(
		ctx, "thread-1", "Implement the plan.", "client-plan", "plan:other",
	); err == nil || !strings.Contains(err.Error(), "another action") {
		t.Fatalf("different-plan replay error = %v", err)
	}
	receipt, err := client.Send(
		ctx, "thread-1", "Implement the plan.", "client-plan", "plan:digest",
	)
	if err != nil || receipt.TurnID != "turn-plan" || receipt.Steered {
		t.Fatalf("prepared send = %#v, %v", receipt, err)
	}
	attempt, found, err := client.sendAttempt(
		"thread-1", "client-plan", "Implement the plan.", "plan:digest",
	)
	if err != nil || !found || attempt.State != "accepted" || attempt.TurnID != "turn-plan" {
		t.Fatalf("accepted receipt = %#v, %t, %v", attempt, found, err)
	}
}

func TestAcceptedSendRetryUsesDurableReceipt(t *testing.T) {
	var guarded atomic.Bool
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index, expected := range []string{
			"thread/resume", "thread/turns/list", "turn/start",
		} {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != expected {
				return fmt.Errorf("request %d = %#v, want %s", index, request, expected)
			}
			result := map[string]any{}
			switch index {
			case 1:
				result = map[string]any{"data": []any{}}
			case 2:
				result = map[string]any{"turn": map[string]any{"id": "turn-1"}}
			}
			if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	client.options.LifecycleRequestSettings = func(context.Context, LifecycleRequest) (ThreadSettings, error) {
		return ThreadSettings{DisableNativeAgents: guarded.Load(), RuntimeInstructions: map[bool]string{true: "Use the saved team."}[guarded.Load()]}, nil
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, err := client.Send(ctx, "thread-1", "message", "client-1", "")
	if err != nil || first.TurnID != "turn-1" {
		t.Fatalf("first send = %#v, %v", first, err)
	}
	attempt, found, err := client.sendAttempt("thread-1", "client-1", "message", "")
	if err != nil || !found || attempt.State != "accepted" || attempt.TurnID != "turn-1" {
		t.Fatalf("accepted send receipt = %#v, %t, %v", attempt, found, err)
	}
	// Installing load policy must not invalidate or resend an accepted tuple.
	guarded.Store(true)
	retry, err := client.Send(ctx, "thread-1", "message", "client-1", "")
	if err != nil || retry.TurnID != "turn-1" || retry.Steered {
		t.Fatalf("stale retry = %#v, %v", retry, err)
	}
	after, found, err := client.sendAttempt("thread-1", "client-1", "message", "")
	if err != nil || !found || !reflect.DeepEqual(attempt, after) {
		t.Fatal("load policy changed accepted options/receipt", err)
	}
}

func TestAcknowledgingTranscriptMessagesReleasesOnlyProvenReceipts(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil || request["method"] != "thread/items/list" {
			return fmt.Errorf("acknowledgement request = %#v, %v", request, err)
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{
				"data": []any{map[string]any{
					"turnId": "turn-1", "item": map[string]any{
						"id": "item-user", "type": "userMessage", "clientId": "accepted",
						"content": []any{map[string]any{"type": "text", "text": "accepted text"}},
					},
				}},
				"nextCursor": nil,
			},
		})
	})
	client := newTestClient(socket)
	for _, clientID := range []string{"accepted", "submitting"} {
		if err := client.recordSendAttempt("thread-1", clientID, clientID+" text", "", false); err != nil {
			t.Fatal(err)
		}
		if err := client.markSendSubmitting("thread-1", clientID); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.markSendAccepted("thread-1", "accepted", SendReceipt{
		TurnID: "turn-1", ClientUserMessageID: "accepted",
	}); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(socket + ".submission-attempts-v3.json")
	if err != nil {
		t.Fatal(err)
	}
	acknowledged, err := client.AcknowledgeSends(
		context.Background(), "thread-1", []SendAcknowledgement{{
			ClientUserMessageID: "accepted", Digest: queueTextDigest("accepted text"),
		}},
	)
	if err != nil || len(acknowledged) != 1 || acknowledged[0] != "accepted" {
		t.Fatalf("acknowledged identities = %#v, %v", acknowledged, err)
	}
	after, err := os.Stat(socket + ".submission-attempts-v3.json")
	if err != nil || after.Size() >= before.Size() {
		t.Fatalf("compacted ledger size = %v after %v, error %v", before.Size(), after, err)
	}
	if _, found, err := client.sendAttempt("thread-1", "accepted", "accepted text", ""); err != nil || found {
		t.Fatalf("acknowledged receipt = found %t, error %v", found, err)
	}
	attempt, found, err := client.sendAttempt("thread-1", "submitting", "submitting text", "")
	if err != nil || !found || attempt.State != "submitting" {
		t.Fatalf("unresolved attempt = %#v, found %t, error %v", attempt, found, err)
	}
	client.Close()

	restarted := newTestClient(socket)
	defer restarted.Close()
	if _, found, err := restarted.sendAttempt(
		"thread-1", "accepted", "accepted text", "",
	); err != nil || found {
		t.Fatalf("restarted acknowledged receipt = found %t, error %v", found, err)
	}
	attempt, found, err = restarted.sendAttempt(
		"thread-1", "submitting", "submitting text", "",
	)
	if err != nil || !found || attempt.State != "submitting" {
		t.Fatalf("restarted unresolved attempt = %#v, found %t, error %v", attempt, found, err)
	}
}

func TestAcceptedAcknowledgementRequiresItsRecordedTranscriptTurn(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		data       []any
		wantError  string
		wantProven bool
	}{
		{name: "missing history", data: []any{}},
		{
			name: "different turn",
			data: []any{map[string]any{
				"turnId": "turn-other", "item": map[string]any{
					"id": "item-user", "type": "userMessage", "clientId": "client-accepted",
					"content": []any{map[string]any{"type": "text", "text": "message"}},
				},
			}},
			wantError: "accepted by another turn",
		},
		{
			name: "different text",
			data: []any{map[string]any{
				"turnId": "turn-accepted", "item": map[string]any{
					"id": "item-user", "type": "userMessage", "clientId": "client-accepted",
					"content": []any{map[string]any{"type": "text", "text": "other message"}},
				},
			}},
			wantError: "reused with different text",
		},
		{
			name: "exact turn",
			data: []any{map[string]any{
				"turnId": "turn-accepted", "item": map[string]any{
					"id": "item-user", "type": "userMessage", "clientId": "client-accepted",
					"content": []any{map[string]any{"type": "text", "text": "message"}},
				},
			}},
			wantProven: true,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				request, err := readObject(connection)
				if err != nil || request["method"] != "thread/items/list" {
					return fmt.Errorf("acknowledgement request = %#v, %v", request, err)
				}
				return writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{
						"data": testCase.data, "nextCursor": nil,
					},
				})
			})
			client := newTestClient(socket)
			defer client.Close()
			if err := client.recordSendAttempt(
				"thread-1", "client-accepted", "message", "", false,
			); err != nil {
				t.Fatal(err)
			}
			if err := client.markSendSubmitting("thread-1", "client-accepted"); err != nil {
				t.Fatal(err)
			}
			if err := client.markSendAccepted("thread-1", "client-accepted", SendReceipt{
				TurnID: "turn-accepted", ClientUserMessageID: "client-accepted",
			}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			acknowledged, err := client.AcknowledgeSends(
				ctx, "thread-1", []SendAcknowledgement{{
					ClientUserMessageID: "client-accepted", Digest: queueTextDigest("message"),
				}},
			)
			if testCase.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), testCase.wantError) {
					t.Fatalf("acknowledgement error = %v, want %q", err, testCase.wantError)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if got := len(acknowledged) == 1; got != testCase.wantProven {
				t.Fatalf("acknowledged = %#v, want proven %t", acknowledged, testCase.wantProven)
			}
			_, retained, attemptErr := client.sendAttempt(
				"thread-1", "client-accepted", "message", "",
			)
			if attemptErr != nil || retained == testCase.wantProven {
				t.Fatalf("retained receipt = %t, error %v", retained, attemptErr)
			}
		})
	}
}

func TestAcknowledgementReconcilesAcceptanceLostBeforeReceiptWasRecorded(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for requestNumber := 0; requestNumber < 2; requestNumber++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != "thread/items/list" {
				return fmt.Errorf("acknowledgement request = %#v", request)
			}
			if err := writeObject(connection, map[string]any{
				"id": request["id"], "result": map[string]any{
					"data": []any{map[string]any{
						"turnId": "turn-accepted", "item": map[string]any{
							"id": "item-user", "type": "userMessage", "clientId": "client-lost",
							"content": []any{map[string]any{"type": "text", "text": "message"}},
						},
					}},
					"nextCursor": nil,
				},
			}); err != nil {
				return err
			}
		}
		return nil
	})
	first := newTestClient(socket)
	if err := first.recordSendAttempt("thread-1", "client-lost", "message", "", false); err != nil {
		t.Fatal(err)
	}
	if err := first.markSendSubmitting("thread-1", "client-lost"); err != nil {
		t.Fatal(err)
	}
	first.Close()

	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	acknowledgement := []SendAcknowledgement{{
		ClientUserMessageID: "client-lost", Digest: queueTextDigest("message"),
	}}
	for attempt := 0; attempt < 2; attempt++ {
		acknowledged, err := client.AcknowledgeSends(ctx, "thread-1", acknowledgement)
		if err != nil || len(acknowledged) != 1 || acknowledged[0] != "client-lost" {
			t.Fatalf("acknowledgement %d = %#v, %v", attempt, acknowledged, err)
		}
	}
	if _, found, err := client.sendAttempt("thread-1", "client-lost", "message", ""); err != nil || found {
		t.Fatalf("reconciled attempt = found %t, error %v", found, err)
	}
}

func TestRetryAfterAcknowledgementRebuildsTheReceiptWithoutResubmitting(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for requestNumber := 0; requestNumber < 2; requestNumber++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != "thread/items/list" {
				return fmt.Errorf("stale retry submitted instead of reconciling: %#v", request)
			}
			if err := writeObject(connection, map[string]any{
				"id": request["id"], "result": map[string]any{
					"data": []any{map[string]any{
						"turnId": "turn-accepted", "item": map[string]any{
							"id": "item-user", "type": "userMessage", "clientId": "client-stale",
							"content": []any{map[string]any{"type": "text", "text": "message"}},
						},
					}},
					"nextCursor": nil,
				},
			}); err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	if err := client.recordSendAttempt("thread-1", "client-stale", "message", "", false); err != nil {
		t.Fatal(err)
	}
	if err := client.markSendSubmitting("thread-1", "client-stale"); err != nil {
		t.Fatal(err)
	}
	if err := client.markSendAccepted("thread-1", "client-stale", SendReceipt{
		TurnID: "turn-accepted", ClientUserMessageID: "client-stale",
	}); err != nil {
		t.Fatal(err)
	}
	acknowledgement := []SendAcknowledgement{{
		ClientUserMessageID: "client-stale", Digest: queueTextDigest("message"),
	}}
	if acknowledged, err := client.AcknowledgeSends(
		context.Background(), "thread-1", acknowledgement,
	); err != nil || len(acknowledged) != 1 {
		t.Fatalf("acknowledgement = %#v, %v", acknowledged, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	attempted, err := client.SendAttempted(ctx, "thread-1", "message", "client-stale", "")
	if err != nil || !attempted {
		t.Fatalf("stale retry detection = %t, %v", attempted, err)
	}
	receipt, err := client.Send(ctx, "thread-1", "message", "client-stale", "")
	if err != nil || receipt.TurnID != "turn-accepted" || receipt.ClientUserMessageID != "client-stale" {
		t.Fatalf("stale retry receipt = %#v, %v", receipt, err)
	}
}

func TestTranscriptEntriesExposeClientMessageIdentityAndPlanCompletion(t *testing.T) {
	entries := transcriptEntries(map[string]any{
		"id": "turn-1", "status": "completed", "items": []any{
			map[string]any{
				"id": "item-user", "type": "userMessage",
				"clientId": "client-1",
				"content":  []any{map[string]any{"type": "text", "text": "hello"}},
			},
			map[string]any{"id": "item-plan", "type": "plan", "text": "the plan"},
		},
	})
	if len(entries) != 2 || entries[0].ClientUserMessageID != "client-1" ||
		entries[0].ClientUserMessageDigest != queueTextDigest("hello") ||
		entries[0].ItemID != "item-user" || entries[1].TurnStatus != "completed" ||
		entries[1].ItemID != "item-plan" {
		t.Fatalf("transcript entries = %#v", entries)
	}
}

func TestTranscriptEntriesExposeReadableTurnFailure(t *testing.T) {
	entries := transcriptEntries(map[string]any{
		"id": "turn-1", "status": "failed", "items": []any{},
		"error": map[string]any{
			"codexErrorInfo": "serverOverloaded",
			"message":        "Selected model is at capacity. Please try a different model.",
		},
	})
	if len(entries) != 1 || entries[0].Kind != "error" || entries[0].Summary != "Turn failed" ||
		entries[0].Text != "Selected model is at capacity. Please try a different model." ||
		entries[0].Details != "" {
		t.Fatalf("failure transcript entry = %#v", entries)
	}

	entries = transcriptEntries(map[string]any{
		"id": "turn-2", "status": "failed", "items": []any{},
		"error": map[string]any{"code": "unknown", "message": "New failure"},
	})
	if len(entries) != 1 || entries[0].Text != "New failure" ||
		!strings.Contains(entries[0].Details, `"code": "unknown"`) {
		t.Fatalf("unknown failure transcript entry = %#v", entries)
	}
}

func TestTranscriptEntriesOmitEmptyReasoningSummaries(t *testing.T) {
	entries := transcriptEntries(map[string]any{
		"id": "turn-1", "status": "completed", "items": []any{
			map[string]any{"id": "empty", "type": "reasoning", "summary": []any{}},
			map[string]any{"id": "blank", "type": "reasoning", "summary": []any{" \n"}},
			map[string]any{"id": "visible", "type": "reasoning", "summary": []any{"First", "Second"}},
		},
	})
	if len(entries) != 1 || entries[0].ItemID != "visible" ||
		entries[0].Summary != "Reasoning summary" || entries[0].Text != "First\nSecond" {
		t.Fatalf("reasoning transcript entries = %#v", entries)
	}
}

func TestStartQueueRejectsANonHeadSubmission(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil || request["method"] != "thread/queue/list" {
			return fmt.Errorf("expected queue head lookup: %#v, %v", request, err)
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"data": []any{
				map[string]any{
					"id": "queued-1", "clientUserMessageId": "client-1",
					"input": []any{map[string]any{"type": "text", "text": "first"}},
				},
				map[string]any{
					"id": "queued-2", "clientUserMessageId": "client-2",
					"input": []any{map[string]any{"type": "text", "text": "second"}},
				},
			}, "nextCursor": nil},
		})
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.StartQueue(ctx, "thread-1", "queued-2"); err == nil ||
		!strings.Contains(err.Error(), "only the first queued message") {
		t.Fatalf("non-head queue start error = %v", err)
	}
}

func TestQueueRetryFindsAnAlreadyStartedMessage(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index := 0; index < 5; index++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			params, _ := request["params"].(map[string]any)
			var result map[string]any
			switch index {
			case 1, 3:
				if request["method"] != "thread/queue/list" {
					return fmt.Errorf("expected queue reconciliation: %#v", request)
				}
				result = map[string]any{"data": []any{}, "nextCursor": nil}
			case 2:
				if request["method"] != "thread/items/list" {
					return fmt.Errorf("expected history reconciliation: %#v", request)
				}
				result = map[string]any{"data": []any{}, "nextCursor": nil}
			case 0:
				if request["method"] != "thread/queue/add" ||
					params["clientUserMessageId"] != "client-retry" {
					return fmt.Errorf("invalid queue submission: %#v", request)
				}
				result = map[string]any{"queuedSubmission": map[string]any{}}
			case 4:
				if request["method"] != "thread/items/list" {
					return fmt.Errorf("expected retry history lookup: %#v", request)
				}
				result = map[string]any{"data": []any{map[string]any{
					"turnId": "turn-1", "item": map[string]any{
						"id": "message-1", "type": "userMessage", "clientId": "client-retry",
						"content": []any{map[string]any{"type": "text", "text": "queued text"}},
					},
				}}, "nextCursor": nil}
			}
			if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.Queue(ctx, "thread-1", "queued text", "client-retry"); err == nil ||
		!strings.Contains(err.Error(), "unknown outcome") {
		t.Fatalf("first queue error = %v", err)
	}
	entry, err := client.Queue(ctx, "thread-1", "queued text", "client-retry")
	if err != nil || entry.ID != "message-1" || entry.ClientUserMessageID != "client-retry" {
		t.Fatalf("reconciled queue entry = %#v, %v", entry, err)
	}
}

func TestQueueRetryFailsClosedWhileOutcomeIsUnknown(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index := 0; index < 5; index++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if index == 0 {
				if request["method"] != "thread/queue/add" {
					return fmt.Errorf("expected queue submission: %#v", request)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"queuedSubmission": map[string]any{}},
				})
			} else {
				expected := "thread/queue/list"
				if index == 2 || index == 4 {
					expected = "thread/items/list"
				}
				if request["method"] != expected {
					return fmt.Errorf("expected %s: %#v", expected, request)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": []any{}, "nextCursor": nil},
				})
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.Queue(ctx, "thread-1", "queued text", "client-unknown"); err == nil {
		t.Fatal("ambiguous queue submission succeeded")
	}
	if _, err := client.Queue(ctx, "thread-1", "queued text", "client-unknown"); err == nil ||
		!strings.Contains(err.Error(), "outcome is still unknown") {
		t.Fatalf("retry error = %v", err)
	}
}

func TestQueueAttemptsSurviveClientRestart(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "app-server.sock")
	first := newTestClient(socket)
	if err := first.recordQueueAttempt("thread-1", "client-1", "queued text"); err != nil {
		t.Fatal(err)
	}
	if err := first.PrepareSend(
		"thread-1", "sent text", "message-1", "plan:digest", false,
	); err != nil {
		t.Fatal(err)
	}
	if err := first.markSendSubmitting("thread-1", "message-1"); err != nil {
		t.Fatal(err)
	}
	if err := first.markSendAccepted("thread-1", "message-1", SendReceipt{
		TurnID: "turn-1", ClientUserMessageID: "message-1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := first.RecordThreadOperationAttempt("/workspace/work/example", "thread-1"); err != nil {
		t.Fatal(err)
	}
	first.Close()

	second := newTestClient(socket)
	defer second.Close()
	attempted, err := second.queueAttempt("thread-1", "client-1", "queued text")
	if err != nil || !attempted {
		t.Fatalf("restored queue attempt = %v, %v", attempted, err)
	}
	if _, err := second.queueAttempt("thread-1", "client-1", "different text"); err == nil {
		t.Fatal("restored queue attempt accepted different text")
	}
	messageAttempted, err := second.SendAttempted(
		context.Background(), "thread-1", "sent text", "message-1", "plan:digest",
	)
	if err != nil || !messageAttempted {
		t.Fatalf("restored send attempt = %v, %v", messageAttempted, err)
	}
	restoredSend, found, err := second.sendAttempt(
		"thread-1", "message-1", "sent text", "plan:digest",
	)
	if err != nil || !found || restoredSend.State != "accepted" || restoredSend.TurnID != "turn-1" {
		t.Fatalf("restored accepted receipt = %#v, %t, %v", restoredSend, found, err)
	}
	retiringThread, err := second.ThreadOperationAttempt("/workspace/work/example")
	if err != nil || retiringThread != "thread-1" {
		t.Fatalf("restored retirement attempt = %q, %v", retiringThread, err)
	}
	info, err := os.Stat(socket + ".submission-attempts-v3.json")
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("queue ledger mode = %v, %v", info, err)
	}
}

func TestSubmissionLedgerReloadsBetweenCooperatingClients(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "app-server.sock")
	first := newTestClient(socket)
	defer first.Close()
	second := newTestClient(socket)
	defer second.Close()
	if err := first.recordQueueAttempt("thread-1", "queued-1", "queued text"); err != nil {
		t.Fatal(err)
	}
	if err := second.PrepareSend("thread-1", "sent text", "sent-1", "", false); err != nil {
		t.Fatal(err)
	}
	if attempted, err := first.queueAttempt("thread-1", "queued-1", "queued text"); err != nil || !attempted {
		t.Fatalf("reloaded queue attempt = %t, %v", attempted, err)
	}
	if _, found, err := first.sendAttempt(
		"thread-1", "sent-1", "sent text", "",
	); err != nil || !found {
		t.Fatalf("reloaded send attempt = %t, %v", found, err)
	}
}

func TestSubmissionLedgerUsesApplicationOwnedPath(t *testing.T) {
	socket := serveUnixWebsocket(t, handshake)
	socketDirectory := filepath.Dir(socket)
	if err := os.Chmod(socketDirectory, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(socketDirectory, 0o700); err != nil {
			t.Errorf("restore socket directory mode: %v", err)
		}
	})
	ledgerPath := filepath.Join(t.TempDir(), "submission-attempts.json")
	client := NewWithOptions(socket, ClientOptions{SubmissionLedgerPath: ledgerPath})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := client.PrepareSend("thread-1", "sent text", "sent-1", "", false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(ledgerPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("application-owned ledger mode = %v, %v", info, err)
	}
	if _, err := os.Stat(socket + ".submission-attempts-v3.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("compatibility ledger path was used: %v", err)
	}
}

func TestSubmissionLedgerTransactionReleasesLockAfterCallbackError(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "app-server.sock")
	first := newTestClient(socket)
	defer first.Close()
	second := newTestClient(socket)
	defer second.Close()
	sentinel := errors.New("transaction failed")
	if err := queueLedgerAction(first, func() error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("transaction error = %v", err)
	}
	finished := make(chan error, 1)
	go func() {
		finished <- second.recordQueueAttempt("thread-1", "queued-1", "queued text")
	}()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("callback error retained the submission ledger lock")
	}
}

func TestSubmissionLedgerSupportsCrossProcessRetirementRecovery(t *testing.T) {
	if os.Getenv("CODEX_WEB_LEDGER_HELPER") == "1" {
		socket := os.Getenv("CODEX_WEB_LEDGER_SOCKET")
		directory := os.Getenv("CODEX_WEB_LEDGER_DIRECTORY")
		client := newTestClient(socket)
		defer client.Close()
		attempted, err := client.SendAttempted(
			context.Background(), "thread-1", "sent text", "message-1", "plan:digest",
		)
		if err != nil || !attempted {
			t.Fatalf("response-loss retry = %t, %v", attempted, err)
		}
		retiringThread, err := client.ThreadOperationAttempt(directory)
		if err != nil || retiringThread != "thread-1" {
			t.Fatalf("restored retirement attempt = %q, %v", retiringThread, err)
		}
		if err := client.ClearConversationAttempts("thread-1", directory); err != nil {
			t.Fatal(err)
		}
		return
	}
	directory := t.TempDir()
	socket := filepath.Join(directory, "app-server.sock")
	workingDirectory := "/workspace/work/example"
	serving := newTestClient(socket)
	defer serving.Close()
	if err := serving.PrepareSend(
		"thread-1", "sent text", "message-1", "plan:digest", false,
	); err != nil {
		t.Fatal(err)
	}
	if err := serving.markSendSubmitting("thread-1", "message-1"); err != nil {
		t.Fatal(err)
	}
	if err := serving.markSendAccepted("thread-1", "message-1", SendReceipt{
		TurnID: "turn-1", ClientUserMessageID: "message-1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := serving.RecordThreadOperationAttempt(workingDirectory, "thread-1"); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[0], "-test.run=^TestSubmissionLedgerSupportsCrossProcessRetirementRecovery$")
	command.Env = append(os.Environ(),
		"CODEX_WEB_LEDGER_HELPER=1",
		"CODEX_WEB_LEDGER_SOCKET="+socket,
		"CODEX_WEB_LEDGER_DIRECTORY="+workingDirectory,
	)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("ledger helper failed: %v\n%s", err, output)
	}
	if _, found, err := serving.sendAttempt(
		"thread-1", "message-1", "sent text", "plan:digest",
	); err != nil || found {
		t.Fatalf("retired send attempt = %t, %v", found, err)
	}
	if retiringThread, err := serving.ThreadOperationAttempt(workingDirectory); err != nil || retiringThread != "" {
		t.Fatalf("retired operation attempt = %q, %v", retiringThread, err)
	}
}

func TestClosedClientCannotRetakeOrMutateSubmissionLedger(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "app-server.sock")
	first := newTestClient(socket)
	first.queueMu.Lock()
	err := first.loadQueueLedgerLocked()
	first.queueMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	first.Close()
	second := newTestClient(socket)
	defer second.Close()
	second.queueMu.Lock()
	err = second.loadQueueLedgerLocked()
	second.releaseQueueLedgerLocked()
	second.queueMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	first.queueMu.Lock()
	err = first.loadQueueLedgerLocked()
	first.queueMu.Unlock()
	if err == nil ||
		!strings.Contains(err.Error(), "client is closed") {
		t.Fatalf("closed client ledger mutation error = %v", err)
	}
}

func TestThreadOperationAttemptRequiresCanonicalIdentity(t *testing.T) {
	client := newTestClient(filepath.Join(t.TempDir(), "app-server.sock"))
	defer client.Close()
	if err := client.RecordThreadOperationAttempt("relative", "thread-1"); err == nil {
		t.Fatal("relative operation directory was accepted")
	}
	if err := client.RecordThreadOperationAttempt("/workspace/work/one", ""); err == nil {
		t.Fatal("empty operation thread was accepted")
	}
}

func TestQueueDeletionResponseLossReconcilesAfterClientRestart(t *testing.T) {
	directory := t.TempDir()
	socket := filepath.Join(directory, "app-server.sock")
	first := newTestClient(socket)
	if err := first.recordQueueAttempt("thread-1", "client-1", "queued text"); err != nil {
		t.Fatal(err)
	}
	if _, err := first.recordQueueDeletionAttempt("thread-1", QueueEntry{
		ID: "queued-1", Text: "queued text", ClientUserMessageID: "client-1",
	}); err != nil {
		t.Fatal(err)
	}
	first.Close()

	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, acceptErr := websocket.Accept(w, r, nil)
		if acceptErr != nil {
			t.Errorf("accept websocket: %v", acceptErr)
			return
		}
		go func() {
			defer connection.Close(websocket.StatusNormalClosure, "")
			if handshakeErr := handshake(connection); handshakeErr != nil {
				t.Errorf("handshake: %v", handshakeErr)
				return
			}
			for _, method := range []string{"thread/queue/list", "thread/items/list"} {
				request, readErr := readObject(connection)
				if readErr != nil {
					t.Errorf("read %s: %v", method, readErr)
					return
				}
				if request["method"] != method {
					t.Errorf("request = %#v, want %s", request, method)
					return
				}
				if writeErr := writeObject(connection, map[string]any{
					"id":     request["id"],
					"result": map[string]any{"data": []any{}, "nextCursor": nil},
				}); writeErr != nil {
					t.Errorf("write %s: %v", method, writeErr)
					return
				}
			}
		}()
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })

	second := newTestClient(socket)
	defer second.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := second.DeleteQueueEntry(ctx, "thread-1", "queued-1"); err != nil {
		t.Fatal(err)
	}
	if attempted, err := second.queueAttempt(
		"thread-1", "client-1", "queued text",
	); err != nil || attempted {
		t.Fatalf("queue attempt after deletion reconciliation = %v, %v", attempted, err)
	}
	if _, attempted, err := second.queueDeletionAttempt(
		"thread-1", "queued-1",
	); err != nil || attempted {
		t.Fatalf("deletion attempt after reconciliation = %v, %v", attempted, err)
	}
}

func TestOpenThreadDoesNotReplaceMissingPersistedThread(t *testing.T) {
	var startCalls atomic.Int32
	done := make(chan struct{})
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		defer close(done)
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/resume" {
			return fmt.Errorf("expected thread/resume, got %v", request["method"])
		}
		if err := writeObject(connection, map[string]any{
			"id":    request["id"],
			"error": map[string]any{"code": -32001, "message": "thread not found"},
		}); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		defer cancel()
		_, data, err := connection.Read(ctx)
		if err != nil {
			return nil
		}
		var followUp map[string]any
		if err := json.Unmarshal(data, &followUp); err != nil {
			return err
		}
		if followUp["method"] == "thread/start" {
			startCalls.Add(1)
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := client.OpenThread(
		ctx,
		"persisted-thread",
		"/workspace/work/example",
		map[string]string{"DEV_SESSION_WORKSPACE": "/workspace"},
	)
	if err == nil || !strings.Contains(err.Error(), "thread not found") {
		t.Fatalf("missing persisted thread result = %v", err)
	}
	<-done
	if startCalls.Load() != 0 {
		t.Fatal("missing persisted thread was replaced")
	}
}

func TestLoadedThreadIDsFollowsEveryPage(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for pageNumber := 0; pageNumber < 2; pageNumber++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != "thread/loaded/list" {
				return fmt.Errorf("expected thread/loaded/list, got %v", request["method"])
			}
			params, _ := request["params"].(map[string]any)
			if params["limit"] != float64(100) {
				return fmt.Errorf("loaded-thread limit = %v", params["limit"])
			}
			result := map[string]any{"data": []any{"thread-1"}, "nextCursor": "page-2"}
			if pageNumber == 1 {
				if params["cursor"] != "page-2" {
					return fmt.Errorf("loaded-thread cursor = %v", params["cursor"])
				}
				result = map[string]any{"data": []any{"thread-2"}, "nextCursor": nil}
			}
			if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ids, err := client.LoadedThreadIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "thread-1,thread-2" {
		t.Fatalf("loaded threads = %#v", ids)
	}
}

func TestListResponsesFailClosedWhenDataIsMissing(t *testing.T) {
	rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(rollout, []byte("materialized\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		run  func(context.Context, *Client) error
	}{
		{
			name: "thread turns for transcript",
			run: func(ctx context.Context, client *Client) error {
				_, err := client.ReadThread(ctx, "thread-1")
				return err
			},
		},
		{
			name: "thread turns for idle check",
			run: func(ctx context.Context, client *Client) error {
				return client.RequireThreadIdle(ctx, "thread-1", "/workspace/work/example")
			},
		},
		{
			name: "initial message turns",
			run: func(ctx context.Context, client *Client) error {
				return client.EnsureInitialMessage(ctx, "thread-1", "/workspace/work/example", "initial request", false)
			},
		},
		{
			name: "active turn lookup",
			run: func(ctx context.Context, client *Client) error {
				_, err := client.Send(ctx, "thread-1", "follow-up", "client-1", "")
				return err
			},
		},
		{
			name: "thread items",
			run: func(ctx context.Context, client *Client) error {
				_, err := client.threadItems(ctx, "thread-1", "item-1")
				return err
			},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				for {
					request, err := readObject(connection)
					if err != nil {
						return err
					}
					result := map[string]any{}
					switch request["method"] {
					case "thread/read":
						result["thread"] = map[string]any{
							"id": "thread-1", "cwd": "/workspace/work/example", "path": rollout,
						}
					case "thread/resume":
						result["thread"] = map[string]any{
							"id": "thread-1", "cwd": "/workspace/work/example",
						}
					}
					if err := writeObject(connection, map[string]any{
						"id": request["id"], "result": result,
					}); err != nil {
						return err
					}
					if strings.HasSuffix(request["method"].(string), "/list") {
						return nil
					}
				}
			})
			client := newTestClient(socket)
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := testCase.run(ctx, client); err == nil || !strings.Contains(err.Error(), "returned no data") {
				t.Fatalf("missing data result = %v", err)
			}
		})
	}
}

func TestRequireThreadIdleRejectsAnActiveTurn(t *testing.T) {
	for _, testCase := range []struct {
		status string
		ok     bool
	}{{"completed", true}, {"failed", true}, {"interrupted", true}, {"inProgress", false}, {"waiting", false}} {
		t.Run(testCase.status, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				request, err := readObject(connection)
				if err != nil || request["method"] != "thread/read" {
					return fmt.Errorf("expected thread/read: %v", err)
				}
				if err := writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"thread": map[string]any{
						"id": "thread-1", "cwd": "/workspace/work/example",
					}},
				}); err != nil {
					return err
				}
				request, err = readObject(connection)
				if err != nil || request["method"] != "thread/turns/list" {
					return fmt.Errorf("expected thread/turns/list: %v", err)
				}
				if err := writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": []any{
						map[string]any{"id": "turn-1", "status": testCase.status},
					}},
				}); err != nil || !testCase.ok {
					return err
				}
				request, err = readObject(connection)
				if err != nil || request["method"] != "thread/queue/list" {
					return fmt.Errorf("expected thread/queue/list: %v", err)
				}
				return writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": []any{}, "nextCursor": nil},
				})
			})
			client := newTestClient(socket)
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := client.RequireThreadIdle(ctx, "thread-1", "/workspace/work/example")
			if (err == nil) != testCase.ok {
				t.Fatalf("idle = %t, want %t: %v", err == nil, testCase.ok, err)
			}
		})
	}
}

func TestRequireThreadIdleRejectsPendingRequestsAndQueuedMessages(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		pending bool
		queued  bool
		want    string
	}{
		{name: "pending request", pending: true, want: "pending request"},
		{name: "queued message", queued: true, want: "queued message"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				for _, method := range []string{"thread/read", "thread/turns/list"} {
					request, err := readObject(connection)
					if err != nil || request["method"] != method {
						return fmt.Errorf("expected %s: %v", method, err)
					}
					result := map[string]any{"data": []any{}}
					if method == "thread/read" {
						result = map[string]any{"thread": map[string]any{
							"id": "thread-1", "cwd": "/workspace/work/example",
						}}
					}
					if err := writeObject(connection, map[string]any{
						"id": request["id"], "result": result,
					}); err != nil {
						return err
					}
				}
				if testCase.pending {
					return nil
				}
				request, err := readObject(connection)
				if err != nil || request["method"] != "thread/queue/list" {
					return fmt.Errorf("expected thread/queue/list: %v", err)
				}
				queue := []any{}
				if testCase.queued {
					queue = append(queue, map[string]any{
						"id": "queue-1", "clientUserMessageId": "client-1",
						"input": []any{map[string]any{"type": "text", "text": "later"}},
					})
				}
				return writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{
						"data": queue, "nextCursor": nil,
					},
				})
			})
			client := newTestClient(socket)
			defer client.Close()
			if testCase.pending {
				if err := client.Ensure(context.Background()); err != nil {
					t.Fatal(err)
				}
				params, err := json.Marshal(map[string]any{
					"threadId": "thread-1", "turnId": "turn-1", "itemId": "item-1",
					"questions": []any{map[string]any{
						"id": "choice", "header": "Choice", "question": "Continue?",
						"options": []any{map[string]any{"label": "Yes", "description": "Continue."}},
					}},
				})
				if err != nil {
					t.Fatal(err)
				}
				client.connectionMu.Lock()
				request := PendingRequest{
					ID: "request-1", Method: "item/tool/requestUserInput", Params: params,
					connection: client.connection, generation: client.generation,
				}
				client.connectionMu.Unlock()
				client.admitPrompt(&request)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := client.RequireThreadIdle(ctx, "thread-1", "/workspace/work/example")
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("idle check = %v, want %q", err, testCase.want)
			}
		})
	}
}

func TestRequireThreadIdleRejectsUnresolvedDurableSubmissionAttempts(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		queue bool
		want  string
	}{
		{name: "send attempt", want: "unresolved message attempt"},
		{name: "queue attempt", queue: true, want: "unresolved queued message attempt"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				methods := []string{"thread/read", "thread/turns/list", "thread/queue/list"}
				if testCase.queue {
					methods = append(methods, "thread/items/list")
				}
				for _, method := range methods {
					request, err := readObject(connection)
					if err != nil || request["method"] != method {
						return fmt.Errorf("expected %s: %v", method, err)
					}
					result := map[string]any{"data": []any{}, "nextCursor": nil}
					if method == "thread/read" {
						result = map[string]any{"thread": map[string]any{
							"id": "thread-1", "cwd": "/workspace/work/example",
						}}
					}
					if err := writeObject(connection, map[string]any{
						"id": request["id"], "result": result,
					}); err != nil {
						return err
					}
				}
				return nil
			})
			client := newTestClient(socket)
			defer client.Close()
			if testCase.queue {
				if err := client.recordQueueAttempt("thread-1", "client-1", "queued text"); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := client.recordSendAttempt(
					"thread-1", "client-1", "message text", "", false,
				); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := client.RequireThreadIdle(ctx, "thread-1", "/workspace/work/example")
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("idle check = %v, want %q", err, testCase.want)
			}
		})
	}
}

func TestRequireThreadIdleAllowsAcceptedSendReceipts(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for _, method := range []string{"thread/read", "thread/turns/list", "thread/queue/list"} {
			request, err := readObject(connection)
			if err != nil || request["method"] != method {
				return fmt.Errorf("expected %s: %v", method, err)
			}
			result := map[string]any{"data": []any{}, "nextCursor": nil}
			if method == "thread/read" {
				result = map[string]any{"thread": map[string]any{
					"id": "thread-1", "cwd": "/workspace/work/example",
				}}
			}
			if err := writeObject(connection, map[string]any{
				"id": request["id"], "result": result,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	if err := client.recordSendAttempt("thread-1", "client-1", "message", "", false); err != nil {
		t.Fatal(err)
	}
	if err := client.markSendSubmitting("thread-1", "client-1"); err != nil {
		t.Fatal(err)
	}
	if err := client.markSendAccepted("thread-1", "client-1", SendReceipt{
		TurnID: "turn-1", ClientUserMessageID: "client-1",
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.RequireThreadIdle(ctx, "thread-1", "/workspace/work/example"); err != nil {
		t.Fatalf("accepted receipt blocked idle thread: %v", err)
	}
}

func TestRequireThreadIdleAcceptsAQueuedAttemptPresentInCompletedHistory(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for _, method := range []string{
			"thread/read", "thread/turns/list", "thread/queue/list", "thread/items/list",
		} {
			request, err := readObject(connection)
			if err != nil || request["method"] != method {
				return fmt.Errorf("expected %s: %v", method, err)
			}
			result := map[string]any{"data": []any{}, "nextCursor": nil}
			switch method {
			case "thread/read":
				result = map[string]any{"thread": map[string]any{
					"id": "thread-1", "cwd": "/workspace/work/example",
				}}
			case "thread/items/list":
				result = map[string]any{"data": []any{map[string]any{
					"turnId": "turn-1", "item": map[string]any{
						"id": "item-1", "type": "userMessage", "clientId": "client-1",
						"content": []any{map[string]any{"type": "text", "text": "queued text"}},
					},
				}}, "nextCursor": nil}
			}
			if err := writeObject(connection, map[string]any{
				"id": request["id"], "result": result,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	if err := client.recordQueueAttempt("thread-1", "client-1", "queued text"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.RequireThreadIdle(ctx, "thread-1", "/workspace/work/example"); err != nil {
		t.Fatalf("resolved queue attempt rejected: %v", err)
	}
}

func TestApprovalAuthorityAndResolvedRequests(t *testing.T) {
	ready := make(chan *websocket.Conn, 1)
	response := make(chan map[string]any, 1)
	resolvedSent := make(chan struct{}, 1)
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		ready <- connection
		message, err := readObject(connection)
		if err != nil {
			return err
		}
		if message["method"] != "thread/items/list" {
			return errors.New("expected approval authority lookup")
		}
		if err := writeObject(connection, map[string]any{
			"id": message["id"], "result": map[string]any{"data": []any{map[string]any{
				"turnId": "turn-1", "item": map[string]any{
					"id": "item-1", "type": "commandExecution", "command": "dangerous command",
				},
			}}, "nextCursor": "older-items"},
		}); err != nil {
			return err
		}
		message, err = readObject(connection)
		if err != nil {
			return err
		}
		response <- message
		if err := writeObject(connection, map[string]any{
			"id": "approval-2", "method": "item/fileChange/requestApproval", "params": map[string]any{
				"threadId": "thread-1", "turnId": "turn-1", "itemId": "item-2", "startedAtMs": 2,
			},
		}); err != nil {
			return err
		}
		if err := writeObject(connection, map[string]any{
			"method": "serverRequest/resolved", "params": map[string]any{"requestId": "approval-2", "threadId": "thread-1"},
		}); err != nil {
			return err
		}
		resolvedSent <- struct{}{}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	connection := <-ready
	params := map[string]any{
		"threadId": "thread-1", "turnId": "turn-1", "itemId": "item-1", "startedAtMs": 1,
		"command": "dangerous command", "cwd": "/workspace", "reason": "needs access",
		"availableDecisions": []string{"accept", "decline"},
	}
	if err := writeObject(connection, map[string]any{
		"id": "approval-1", "method": "item/commandExecution/requestApproval", "params": params,
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(client.Prompts("thread-1")) == 1 })
	prompt := client.Prompts("thread-1")[0]
	if prompt.Params["command"] != "dangerous command" || prompt.Params["cwd"] != "/workspace" {
		t.Fatalf("approval context was lost: %#v", prompt.Params)
	}
	if got := strings.Join(prompt.AvailableDecisions, ","); got != "accept,decline" {
		t.Fatalf("available decisions = %q", got)
	}
	if err := client.RespondDecision(ctx, prompt.ID, "thread-1", "cancel"); err == nil {
		t.Fatal("unoffered decision was accepted")
	}
	if err := client.RespondDecision(ctx, prompt.ID, "thread-1", "accept"); err != nil {
		t.Fatal(err)
	}
	if err := client.RespondDecision(ctx, prompt.ID, "thread-1", "accept"); err == nil {
		t.Fatal("approval could be answered twice")
	}
	answered := <-response
	result := answered["result"].(map[string]any)
	if result["decision"] != "accept" {
		t.Fatalf("response = %#v", answered)
	}

	// A resolved notification must remove a prompt even if the browser never
	// answered it.
	<-resolvedSent
	waitFor(t, func() bool { return len(client.Prompts("thread-1")) == 0 })
}

func TestFileChangeApprovalRequiresTheMatchingThreadItem(t *testing.T) {
	ready := make(chan *websocket.Conn, 1)
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		ready <- connection
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/items/list" {
			return errors.New("expected approval authority lookup")
		}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"data": []any{}},
		}); err != nil {
			return err
		}
		_, _, _ = connection.Read(context.Background())
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	connection := <-ready
	if err := writeObject(connection, map[string]any{
		"id": "file-1", "method": "item/fileChange/requestApproval", "params": map[string]any{
			"threadId": "thread-1", "turnId": "turn-1", "itemId": "missing-item",
		},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(client.Prompts("thread-1")) == 1 })
	prompt := client.Prompts("thread-1")[0]
	err := client.RespondDecision(ctx, prompt.ID, "thread-1", "accept")
	if err == nil || !strings.Contains(err.Error(), "matching approval item is unavailable") {
		t.Fatalf("missing authority result = %v", err)
	}
}

func TestEnsureInitialMessageIsRetrySafe(t *testing.T) {
	var turnStarted atomic.Int32
	var historyAttempts atomic.Int32
	var rolloutReadAttempts atomic.Int32
	rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		initialExists := false
		for requestNumber := 0; requestNumber < 15; requestNumber++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			switch request["method"] {
			case "thread/resume":
				if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{}}); err != nil {
					return err
				}
			case "thread/read":
				if initialExists && rolloutReadAttempts.Add(1) == 1 {
					if err := writeObject(connection, map[string]any{
						"id": request["id"], "error": map[string]any{
							"code": -32603,
							"message": "failed to read thread: thread-store internal error: " +
								"failed to read session metadata " + rollout + ": rollout at " + rollout + " is empty",
						},
					}); err != nil {
						return err
					}
					if err := os.WriteFile(rollout, []byte("materialized\n"), 0o600); err != nil {
						return err
					}
					continue
				}
				if err := writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{
						"thread": freshThreadMetadata("thread-1", "/workspace/work/example", rollout),
					},
				}); err != nil {
					return err
				}
			case "thread/turns/list":
				if !initialExists {
					return errors.New("history was listed before the first turn materialized it")
				}
				historyAttempt := historyAttempts.Add(1)
				if historyAttempt == 1 {
					if err := writeObject(connection, map[string]any{
						"id": request["id"],
						"error": map[string]any{
							"code": -32601, "message": "list_turns is not supported yet",
						},
					}); err != nil {
						return err
					}
					continue
				}
				if historyAttempt == 2 {
					if err := writeObject(connection, map[string]any{
						"id": request["id"], "result": map[string]any{
							"data": []any{map[string]any{"items": []any{}}},
						},
					}); err != nil {
						return err
					}
					continue
				}
				turns := []any{}
				if initialExists {
					turns = []any{map[string]any{"items": []any{map[string]any{
						"type": "userMessage", "content": []any{map[string]any{"type": "text", "text": "initial goal"}},
					}}}}
				}
				if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{"data": turns}}); err != nil {
					return err
				}
			case "turn/start":
				turnStarted.Add(1)
				initialExists = true
				if err := os.WriteFile(rollout, nil, 0o600); err != nil {
					return err
				}
				if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{}}); err != nil {
					return err
				}
			default:
				return errors.New("unexpected request")
			}
		}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.EnsureInitialMessage(ctx, "thread-1", "/workspace/work/example", "initial goal", true); err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureInitialMessage(ctx, "thread-1", "/workspace/work/example", "initial goal", false); err != nil {
		t.Fatal(err)
	}
	if turnStarted.Load() != 1 {
		t.Fatalf("initial turn started %d times", turnStarted.Load())
	}
}

func TestConfiguredCodexFreshThreadContract(t *testing.T) {
	binary := os.Getenv("CODEX_WEB_TEST_BINARY")
	if binary == "" {
		t.Skip("CODEX_WEB_TEST_BINARY is not configured")
	}
	directory, err := os.MkdirTemp("/tmp", "workspace-codex-contract-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(directory)
	home := filepath.Join(directory, "home")
	codexHome := filepath.Join(home, ".codex")
	cwd := filepath.Join(directory, "workspace", "work", "example")
	for _, path := range []string{codexHome, cwd} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	socket := filepath.Join(directory, "app-server.sock")
	command := exec.Command(binary, "app-server", "--listen", "unix://"+socket)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "HOME=") && !strings.HasPrefix(entry, "CODEX_HOME=") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, "HOME="+home, "CODEX_HOME="+codexHome)
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
		}
		_ = command.Wait()
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		if info, statErr := os.Stat(socket); statErr == nil && info.Mode()&os.ModeSocket != 0 {
			break
		}
		if command.ProcessState != nil || time.Now().After(deadline) {
			t.Fatalf("Codex App Server did not create its socket: %s", output.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	client := NewWithOptions(socket, ClientOptions{
		DeveloperInstructions: sessionLifecycleDeveloperInstructions,
		RuntimeWorkspaceRoots: []string{filepath.Join(directory, "workspace")},
		ThreadSourceKinds:     []string{"vscode"},
	})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	models, err := client.ListModels(ctx)
	if err != nil {
		t.Fatalf("list configured Codex models: %v\n%s", err, output.String())
	}
	settings, err := ResolveNewThreadSettings(models, ThreadSettings{}, testThreadDefaults)
	if err != nil || settings.ReasoningEffort != testThreadDefaults.ReasoningEffort {
		t.Fatalf("resolve configured Codex defaults: %#v, %v\n%s", settings, err, output.String())
	}
	threadID, err := client.StartThreadWithSettings(ctx, cwd, map[string]string{
		"DEV_SESSION_WORKSPACE": filepath.Join(directory, "workspace"),
	}, settings)
	if err != nil {
		t.Fatalf("start exact Codex thread: %v\n%s", err, output.String())
	}
	// Naming a loaded no-turn thread can flush only its session metadata. Team
	// setup can likewise leave enough time for that write before the first turn.
	if err := client.SetName(ctx, threadID, "initial metadata contract"); err != nil {
		t.Fatal(err)
	}
	var materialized bool
	deadline = time.Now().Add(5 * time.Second)
	for {
		materialized, err = client.HistoryMaterialized(ctx, threadID, cwd)
		if err == nil && materialized {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("exact Codex did not persist metadata before its initial turn: %v\n%s", err, output.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	const goal = "workspace portal protocol contract"
	if err := client.EnsureInitialMessage(ctx, threadID, cwd, goal, true); err != nil {
		t.Fatalf("start exact Codex initial turn: %v\n%s", err, output.String())
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		materialized, err = client.HistoryMaterialized(ctx, threadID, cwd)
		if err == nil && materialized {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("exact Codex did not materialize initial history: %v\n%s", err, output.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		err = client.EnsureInitialMessage(ctx, threadID, cwd, goal, false)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("verify exact Codex initial history: %v\n%s", err, output.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	var history struct {
		Data []struct {
			Items []struct {
				Type    string `json:"type"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := client.Request(ctx, "thread/turns/list", map[string]any{
		"threadId": threadID, "limit": 10, "sortDirection": "asc", "itemsView": "full",
	}, &history); err != nil {
		t.Fatalf("list exact Codex initial history: %v\n%s", err, output.String())
	}
	var userRequests []string
	for _, turn := range history.Data {
		for _, item := range turn.Items {
			if item.Type != "userMessage" {
				continue
			}
			var parts []string
			for _, content := range item.Content {
				if content.Type == "text" {
					parts = append(parts, content.Text)
				}
			}
			userRequests = append(userRequests, strings.TrimSpace(strings.Join(parts, "\n")))
		}
	}
	if len(userRequests) != 1 || userRequests[0] != goal {
		t.Fatalf("exact Codex initial user requests = %#v", userRequests)
	}
}

func TestEnsureInitialMessageRejectsInvalidUnmaterializedThreads(t *testing.T) {
	loop := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	missing := filepath.Join(t.TempDir(), "rollout.jsonl")
	tests := []struct {
		name    string
		prepare func(map[string]any)
		message string
	}{
		{"wrong id", func(thread map[string]any) { thread["id"] = "thread-2" }, "wrong thread"},
		{"wrong cwd", func(thread map[string]any) { thread["cwd"] = "/workspace/work/other" }, "working directory"},
		{"missing path", func(thread map[string]any) { delete(thread, "path") }, "no rollout path"},
		{"null path", func(thread map[string]any) { thread["path"] = nil }, "no rollout path"},
		{"relative path", func(thread map[string]any) { thread["path"] = "relative/rollout.jsonl" }, "invalid rollout path"},
		{"stat error", func(thread map[string]any) { thread["path"] = loop }, "inspect Codex thread rollout"},
		{"nonregular path", func(thread map[string]any) { thread["path"] = directory }, "not a regular file"},
		{"wrong source", func(thread map[string]any) { thread["source"] = "cli" }, "not a fresh idle"},
		{"structured source", func(thread map[string]any) {
			thread["source"] = map[string]any{"custom": "other-client"}
		}, "not a fresh idle"},
		{"missing ephemeral", func(thread map[string]any) { delete(thread, "ephemeral") }, "not a fresh idle"},
		{"ephemeral", func(thread map[string]any) { thread["ephemeral"] = true }, "not a fresh idle"},
		{"wrong history mode", func(thread map[string]any) { thread["historyMode"] = "loaded" }, "not a fresh idle"},
		{"nonempty preview", func(thread map[string]any) { thread["preview"] = "started" }, "not a fresh idle"},
		{"active", func(thread map[string]any) {
			thread["status"] = map[string]any{"type": "active", "activeFlags": []any{}}
		}, "not a fresh idle"},
		{"missing turns", func(thread map[string]any) { delete(thread, "turns") }, "not a fresh idle"},
		{"existing turn", func(thread map[string]any) { thread["turns"] = []any{map[string]any{"id": "turn-1"}} }, "not a fresh idle"},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			var turnStarted atomic.Bool
			thread := freshThreadMetadata("thread-1", "/workspace/work/example", missing)
			testCase.prepare(thread)
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				for requestNumber := 0; requestNumber < 1; requestNumber++ {
					request, err := readObject(connection)
					if err != nil {
						return err
					}
					switch request["method"] {
					case "thread/resume":
						err = writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{}})
					case "thread/read":
						err = writeObject(connection, map[string]any{
							"id": request["id"], "result": map[string]any{"thread": thread},
						})
					case "turn/start":
						turnStarted.Store(true)
						return errors.New("invalid thread started a turn")
					default:
						return fmt.Errorf("unexpected request %v", request["method"])
					}
					if err != nil {
						return err
					}
				}
				return nil
			})
			client := newTestClient(socket)
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := client.EnsureInitialMessage(
				ctx, "thread-1", "/workspace/work/example", "initial goal", true,
			)
			if err == nil || !strings.Contains(err.Error(), testCase.message) {
				t.Fatalf("invalid thread result = %v, want %q", err, testCase.message)
			}
			if turnStarted.Load() {
				t.Fatal("invalid thread started a turn")
			}
		})
	}
}

func TestEnsureInitialMessageDoesNotRepeatAfterAnAmbiguousSubmission(t *testing.T) {
	var connections atomic.Int32
	var turnStarted atomic.Int32
	rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		connectionNumber := connections.Add(1)
		if err := handshake(connection); err != nil {
			return err
		}
		for requestNumber := 0; requestNumber < 3; requestNumber++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			switch request["method"] {
			case "thread/resume":
				err = writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{}})
			case "thread/read":
				thread := freshThreadMetadata("thread-1", "/workspace/work/example", rollout)
				if connectionNumber > 1 {
					return writeObject(connection, map[string]any{
						"id": request["id"], "result": map[string]any{"thread": thread},
					})
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"thread": thread},
				})
			case "turn/start":
				turnStarted.Add(1)
				return connection.Close(websocket.StatusInternalError, "lost turn/start response")
			default:
				return fmt.Errorf("unexpected request %v", request["method"])
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first := newTestClient(socket)
	if err := first.EnsureInitialMessage(ctx, "thread-1", "/workspace/work/example", "initial goal", true); err == nil {
		t.Fatal("lost turn/start response unexpectedly succeeded")
	}
	first.Close()
	second := newTestClient(socket)
	defer second.Close()
	err := second.EnsureInitialMessage(ctx, "thread-1", "/workspace/work/example", "initial goal", false)
	if err == nil || !strings.Contains(err.Error(), "may already have been accepted") {
		t.Fatalf("ambiguous unmaterialized retry result = %v", err)
	}
	if turnStarted.Load() != 1 {
		t.Fatalf("initial turn started %d times", turnStarted.Load())
	}
}

func TestEnsureInitialMessageRejectsConflictingMaterializedHistory(t *testing.T) {
	rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(rollout, []byte("materialized\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		items   []any
		empty   bool
		message string
	}{
		{
			"different request",
			[]any{map[string]any{
				"type": "userMessage", "content": []any{map[string]any{"type": "text", "text": "different"}},
			}},
			false,
			"different initial request",
		},
		{
			"multiple matching user requests",
			[]any{
				map[string]any{"type": "userMessage", "content": []any{map[string]any{"type": "text", "text": "initial goal"}}},
				map[string]any{"type": "userMessage", "content": []any{map[string]any{"type": "text", "text": "initial goal"}}},
			},
			false,
			"different initial request",
		},
		{
			"non-text initial request",
			[]any{map[string]any{
				"type": "userMessage", "content": []any{map[string]any{"type": "image", "url": "file:///tmp/input.png"}},
			}},
			false,
			"non-text initial request",
		},
		{"missing user request", []any{map[string]any{"type": "agentMessage", "text": "reply"}}, false, "no initial user request"},
		{"missing initial turn", nil, true, "no initial user request"},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			var turnStarted atomic.Bool
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				for requestNumber := 0; requestNumber < 3; requestNumber++ {
					request, err := readObject(connection)
					if err != nil {
						return err
					}
					switch request["method"] {
					case "thread/resume":
						err = writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{}})
					case "thread/read":
						err = writeObject(connection, map[string]any{
							"id": request["id"], "result": map[string]any{
								"thread": freshThreadMetadata("thread-1", "/workspace/work/example", rollout),
							},
						})
					case "thread/turns/list":
						turns := []any{map[string]any{"items": testCase.items}}
						if testCase.empty {
							turns = []any{}
						}
						err = writeObject(connection, map[string]any{
							"id": request["id"], "result": map[string]any{"data": turns},
						})
					case "turn/start":
						turnStarted.Store(true)
						return errors.New("conflicting history started a turn")
					default:
						return fmt.Errorf("unexpected request %v", request["method"])
					}
					if err != nil {
						return err
					}
				}
				return nil
			})
			client := newTestClient(socket)
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := client.EnsureInitialMessage(
				ctx, "thread-1", "/workspace/work/example", "initial goal", false,
			)
			if err == nil || !strings.Contains(err.Error(), testCase.message) {
				t.Fatalf("conflicting history result = %v, want %q", err, testCase.message)
			}
			if turnStarted.Load() {
				t.Fatal("conflicting history started a turn")
			}
		})
	}
}

func TestStaleDisconnectDoesNotClearReplacementConnection(t *testing.T) {
	var connections atomic.Int32
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		connections.Add(1)
		if err := handshake(connection); err != nil {
			return err
		}
		_, _, _ = connection.Read(context.Background())
		return nil
	})
	client := newTestClient(socket)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	client.connectionMu.Lock()
	first := client.connection
	firstGeneration := client.generation
	client.connectionMu.Unlock()
	request := questionRequest(first, firstGeneration)
	if !client.admitPrompt(&request) {
		t.Fatal("current request not admitted")
	}
	priorRevision := client.PendingRevision("thread-1")
	client.markDisconnected(first, firstGeneration, errors.New("test replacement"))
	resetRevision := client.PendingRevision("thread-1")
	if resetRevision <= priorRevision || len(client.Prompts("thread-1")) != 0 {
		t.Fatal("disconnect did not invalidate the pending projection")
	}
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	client.connectionMu.Lock()
	replacement := client.connection
	client.connectionMu.Unlock()
	client.markDisconnected(first, firstGeneration, errors.New("stale reader"))
	if client.PendingRevision("thread-1") != resetRevision {
		t.Fatal("retired disconnect invalidated the replacement projection")
	}
	client.connectionMu.Lock()
	actual := client.connection
	client.connectionMu.Unlock()
	if actual != replacement || connections.Load() != 2 {
		t.Fatal("stale disconnect cleared the replacement connection")
	}
	first.CloseNow()
	client.Close()
}

func TestWriteRejectsAStaleConnectionGeneration(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		_, _, _ = connection.Read(context.Background())
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	client.connectionMu.Lock()
	stale := client.connection
	staleGeneration := client.generation
	client.connectionMu.Unlock()
	client.markDisconnected(stale, staleGeneration, errors.New("roll over"))
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := client.writeOn(ctx, stale, staleGeneration, []byte(`{"method":"stale"}`)); err == nil {
		t.Fatal("stale write was accepted")
	}
	stale.CloseNow()
}

func TestPromptNormalizationMatchesPinnedProtocolDefaults(t *testing.T) {
	commandFixture := readProtocolFixture(t, "command-approval")
	command, err := normalizePrompt(PendingRequest{
		ID: "1", Method: commandFixture.Method, Params: commandFixture.Params,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(command.AvailableDecisions, ","); got != "accept,acceptForSession,decline,cancel" {
		t.Fatalf("default decisions = %q", got)
	}
	if !command.IsBlocking {
		t.Fatalf("command approval is not blocking: %#v", command)
	}

	inputFixture := readProtocolFixture(t, "request-user-input")
	input, err := normalizePrompt(PendingRequest{
		ID: "2", Method: inputFixture.Method, Params: inputFixture.Params,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(input.Questions) != 1 || !input.Questions[0].IsOther ||
		input.Questions[0].Options[0].Label != "First" || !input.AuthorityAvailable {
		t.Fatalf("free-form input metadata was lost: %#v", input)
	}

	fileChange, err := normalizePrompt(PendingRequest{
		ID: "3", Method: "item/fileChange/requestApproval",
		Params: json.RawMessage(`{"threadId":"thread-1","changes":{}}`),
	})
	if err != nil || fileChange.Kind != "fileChange" || !fileChange.IsBlocking {
		t.Fatalf("file change approval result = %#v, %v", fileChange, err)
	}

	permission, err := normalizePrompt(PendingRequest{
		ID: "4", Method: "item/permissions/requestApproval",
		Params: json.RawMessage(`{"threadId":"thread-1","permissions":{"network":true}}`),
	})
	if err != nil || permission.Kind != "terminalOnly" || permission.AuthorityAvailable || !permission.IsBlocking {
		t.Fatalf("permission approval result = %#v, %v", permission, err)
	}
}

func TestRequestPolicyKeepsPromptAndActivityBlockingMethodsAligned(t *testing.T) {
	for _, test := range []struct {
		method   string
		category string
		blocking bool
	}{
		{"item/commandExecution/requestApproval", "approval", true},
		{"item/fileChange/requestApproval", "approval", true},
		{"item/permissions/requestApproval", "approval", true},
		{"mcpServer/elicitation/request", "unsupported", false},
		{"item/tool/requestUserInput", "userInput", true},
		{"future/unsupported", "unknown", false},
	} {
		policy := requestPolicyFor(test.method)
		if policy.category != test.category || policy.blocking != test.blocking {
			t.Fatalf("policy for %s = %#v", test.method, policy)
		}
	}
}

func TestRequestUserInputAnswerShapesMatchTheCLI(t *testing.T) {
	prompt := Prompt{Questions: []Question{
		{ID: "choice", IsOther: true, Options: []Option{{Label: "First"}, {Label: "Second"}}},
		{ID: "freeform"},
		{ID: "skipped"},
	}}
	valid := map[string]map[string][]string{
		"choice":   {"answers": {"First", "user_note: because"}},
		"freeform": {"answers": {"user_note: my answer"}},
		"skipped":  {"answers": {}},
	}
	if err := validateAnswers(prompt, valid); err != nil {
		t.Fatalf("valid answer shapes rejected: %v", err)
	}
	valid["choice"] = map[string][]string{"answers": {"user_note: custom"}}
	if err := validateAnswers(prompt, valid); err != nil {
		t.Fatalf("other answer rejected: %v", err)
	}

	invalid := []map[string]map[string][]string{
		{
			"choice": {"answers": {"Not offered"}}, "freeform": {"answers": {}},
			"skipped": {"answers": {}},
		},
		{
			"choice": {"answers": {"First", "plain note"}}, "freeform": {"answers": {}},
			"skipped": {"answers": {}},
		},
		{
			"choice": {"answers": {}}, "freeform": {"answers": {"plain answer"}},
			"skipped": {"answers": {}},
		},
		{
			"choice": {"answers": {}}, "freeform": {"answers": {"user_note: "}},
			"skipped": {"answers": {}},
		},
	}
	for _, answers := range invalid {
		if err := validateAnswers(prompt, answers); err == nil {
			t.Fatalf("invalid answers accepted: %#v", answers)
		}
	}
}

type protocolFixture struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func readProtocolFixture(t *testing.T, name string) protocolFixture {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+"-"+protocolFixtureVersion+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture protocolFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func TestPermissionRequestRemainsUnansweredUntilTerminalResolution(t *testing.T) {
	responses := make(chan map[string]any, 1)
	requestSent := make(chan struct{}, 1)
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		if err := writeObject(connection, map[string]any{
			"id": "permission-1", "method": "item/permissions/requestApproval",
			"params": map[string]any{"threadId": "thread-1", "permissions": map[string]any{"network": true}},
		}); err != nil {
			return err
		}
		requestSent <- struct{}{}
		go func() {
			message, err := readObject(connection)
			if err == nil {
				responses <- message
			}
		}()
		time.Sleep(200 * time.Millisecond)
		return writeObject(connection, map[string]any{
			"method": "serverRequest/resolved", "params": map[string]any{"requestId": "permission-1"},
		})
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	<-requestSent
	waitFor(t, func() bool { return len(client.Prompts("thread-1")) == 1 })
	if prompt := client.Prompts("thread-1")[0]; prompt.Kind != "terminalOnly" {
		t.Fatalf("permission prompt = %#v", prompt)
	}
	select {
	case response := <-responses:
		t.Fatalf("portal answered terminal-only permission: %#v", response)
	case <-time.After(100 * time.Millisecond):
	}
	waitFor(t, func() bool { return len(client.Prompts("thread-1")) == 0 })
}

func TestUnsupportedServerRequestIsRejectedAndSurfaced(t *testing.T) {
	response := make(chan map[string]any, 1)
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		if err := writeObject(connection, map[string]any{
			"id": "mcp-1", "method": "mcpServer/elicitation/request", "params": map[string]any{
				"threadId": "thread-1", "turnId": "turn-1", "serverName": "example",
				"message": "Need a value", "mode": "form", "requestedSchema": map[string]any{},
			},
		}); err != nil {
			return err
		}
		message, err := readObject(connection)
		if err != nil {
			return nil
		}
		response <- message
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	message := <-response
	errorValue, ok := message["error"].(map[string]any)
	if !ok || errorValue["code"] != float64(-32601) {
		t.Fatalf("unsupported response = %#v", message)
	}
	waitFor(t, func() bool { return len(client.Prompts("thread-1")) == 1 })
	if client.Prompts("thread-1")[0].Kind != "unsupported" {
		t.Fatalf("unsupported request was not surfaced: %#v", client.Prompts("thread-1"))
	}
}

func TestNonblockingUserInputUsesTheFixedGraceAndCanBeSnoozed(t *testing.T) {
	response := make(chan map[string]any, 1)
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		if err := writeObject(connection, map[string]any{
			"id": "input-1", "method": "item/tool/requestUserInput",
			"params": map[string]any{
				"threadId": "thread-1", "turnId": "turn-1", "itemId": "item-1",
				"isBlocking": false, "autoResolutionMs": 5,
				"questions": []any{map[string]any{
					"id": "choice", "header": "Choice", "question": "Choose",
					"isOther": true, "options": []any{map[string]any{
						"label": "First", "description": "Use the first option",
					}},
				}},
			},
		}); err != nil {
			return err
		}
		message, err := readObject(connection)
		if err == nil {
			response <- message
		}
		return err
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(client.Prompts("thread-1")) == 1 })
	prompt := client.Prompts("thread-1")[0]
	if prompt.IsBlocking ||
		prompt.AutoResolutionVisibleAtMS < time.Now().Add(40*time.Second).UnixMilli() ||
		prompt.AutoResolutionAtMS < time.Now().Add(100*time.Second).UnixMilli() ||
		prompt.AutoResolutionVisibleAtMS >= prompt.AutoResolutionAtMS {
		t.Fatalf("nonblocking prompt deadline = %#v", prompt)
	}
	select {
	case message := <-response:
		t.Fatalf("prompt auto-resolved without the fixed grace: %#v", message)
	case <-time.After(100 * time.Millisecond):
	}
	if err := client.SnoozeUserInput(prompt.ID, "thread-1"); err != nil {
		t.Fatal(err)
	}
	if prompt = client.Prompts("thread-1")[0]; !prompt.AutoResolveSnoozed {
		t.Fatalf("snoozed prompt = %#v", prompt)
	}
	if err := client.RespondAnswers(ctx, prompt.ID, "thread-1", map[string]map[string][]string{
		"choice": {"answers": nil},
	}); err != nil {
		t.Fatal(err)
	}
	message := <-response
	result, ok := message["result"].(map[string]any)
	answers, answersOK := result["answers"].(map[string]any)
	if !ok || !answersOK || len(answers) != 1 {
		t.Fatalf("manual response = %#v", message)
	}
}

func TestNonblockingUserInputPolicyIsOptIn(t *testing.T) {
	response := make(chan map[string]any, 1)
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		if err := writeObject(connection, map[string]any{
			"id": "input-1", "method": "item/tool/requestUserInput",
			"params": map[string]any{
				"threadId": "thread-1", "turnId": "turn-1", "itemId": "item-1",
				"isBlocking": false, "autoResolutionMs": 5,
				"questions": []any{map[string]any{
					"id": "choice", "header": "Choice", "question": "Choose",
				}},
			},
		}); err != nil {
			return err
		}
		message, err := readObject(connection)
		if err != nil {
			return nil
		}
		response <- message
		return nil
	})
	client := New(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(client.Prompts("thread-1")) == 1 })
	prompt := client.Prompts("thread-1")[0]
	if prompt.AutoResolutionVisibleAtMS != 0 || prompt.AutoResolutionAtMS != 0 {
		t.Fatalf("default client added an auto-resolution deadline: %#v", prompt)
	}
	select {
	case message := <-response:
		t.Fatalf("default client auto-resolved a nonblocking prompt: %#v", message)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRequestUserInputDefaultsMissingBlockingStateToBlocking(t *testing.T) {
	prompt, err := normalizePrompt(PendingRequest{
		ID:     "input-1",
		Method: "item/tool/requestUserInput",
		Params: json.RawMessage(`{
			"threadId":"thread-1",
			"questions":[{"id":"choice","header":"Choice","question":"Choose"}]
		}`),
		receivedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	policy := requestPolicyFor("item/tool/requestUserInput")
	if !policy.blocking || prompt.IsBlocking != policy.blocking ||
		prompt.AutoResolutionVisibleAtMS != 0 || prompt.AutoResolutionAtMS != 0 {
		t.Fatalf("missing blocking state = %#v", prompt)
	}
}

func TestRequestUserInputRejectsMalformedBlockingState(t *testing.T) {
	_, err := normalizePrompt(PendingRequest{
		ID:     "input-1",
		Method: "item/tool/requestUserInput",
		Params: json.RawMessage(`{
			"threadId":"thread-1",
			"isBlocking":"false",
			"questions":[{"id":"choice","header":"Choice","question":"Choose"}]
		}`),
	})
	if err == nil || !strings.Contains(err.Error(), "invalid isBlocking") {
		t.Fatalf("malformed blocking state error = %v", err)
	}
}

func TestWatchedThreadIsResumedAfterReconnect(t *testing.T) {
	var connectionCount atomic.Int32
	resumed := make(chan int32, 2)
	handlerErrors := make(chan error, 2)
	handler := func(connection *websocket.Conn) error {
		generation := connectionCount.Add(1)
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/resume" {
			return fmt.Errorf("watched thread was not resumed: got %v", request["method"])
		}
		if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{}}); err != nil {
			return err
		}
		resumed <- generation
		if err := writeObject(connection, map[string]any{
			"method": "item/agentMessage/delta", "params": map[string]any{"threadId": "thread-1"},
		}); err != nil {
			return err
		}
		if generation == 1 {
			return connection.Close(websocket.StatusInternalError, "force reconnect")
		}
		_, _, _ = connection.Read(context.Background())
		return nil
	}
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		err := handler(connection)
		if err != nil {
			handlerErrors <- err
		}
		return err
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	events, unsubscribe, err := client.Subscribe(ctx, "thread-1")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	select {
	case generation := <-resumed:
		if generation != 1 {
			t.Fatalf("first resume generation = %d", generation)
		}
	case err := <-handlerErrors:
		t.Fatalf("first connection failed: %v", err)
	case <-ctx.Done():
		t.Fatal("first watched thread was not resumed")
	}
	select {
	case <-events:
	case <-ctx.Done():
		t.Fatal("first watched event was not broadcast")
	}
	waitFor(t, func() bool {
		client.connectionMu.Lock()
		defer client.connectionMu.Unlock()
		return client.connection == nil
	})
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case generation := <-resumed:
		if generation != 2 {
			t.Fatalf("restored resume generation = %d", generation)
		}
	case err := <-handlerErrors:
		t.Fatalf("reconnected App Server failed: %v", err)
	case <-ctx.Done():
		t.Fatal("reconnected watched thread was not resumed")
	}
	select {
	case <-events:
	case <-ctx.Done():
		t.Fatal("reconnected watched event was not broadcast")
	}
}

func TestStaleWatchedThreadDoesNotBreakHealthyThreadReconnect(t *testing.T) {
	var connectionCount atomic.Int32
	restoredHealthy := make(chan struct{}, 1)
	restoredStale := make(chan struct{}, 1)
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		generation := connectionCount.Add(1)
		if err := handshake(connection); err != nil {
			return err
		}
		requests := make([]map[string]any, 0, 2)
		for index := 0; index < 2; index++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != "thread/resume" {
				return errors.New("expected thread/resume")
			}
			requests = append(requests, request)
			if generation == 1 {
				if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{}}); err != nil {
					return err
				}
			}
		}
		if generation == 2 {
			// Wait for both restore requests before answering either one. A stale
			// thread must not serialize or prevent restoration of another thread.
			for _, request := range requests {
				params := request["params"].(map[string]any)
				threadID := params["threadId"]
				if threadID == "thread-stale" {
					if err := writeObject(connection, map[string]any{
						"id": request["id"], "error": map[string]any{"code": -32001, "message": "thread not found"},
					}); err != nil {
						return err
					}
					restoredStale <- struct{}{}
				} else {
					if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{}}); err != nil {
						return err
					}
					if threadID == "thread-healthy" {
						restoredHealthy <- struct{}{}
					}
				}
			}
		}
		if generation == 1 {
			return connection.Close(websocket.StatusInternalError, "force reconnect")
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		return writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{"data": []any{}}})
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, unsubscribeStale, err := client.Subscribe(ctx, "thread-stale")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribeStale()
	_, unsubscribeHealthy, err := client.Subscribe(ctx, "thread-healthy")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribeHealthy()
	waitFor(t, func() bool {
		client.connectionMu.Lock()
		defer client.connectionMu.Unlock()
		return client.connection == nil
	})
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-restoredHealthy:
	case <-ctx.Done():
		t.Fatal("healthy watched thread was not restored")
	}
	select {
	case <-restoredStale:
	case <-ctx.Done():
		t.Fatal("stale watched thread was not attempted")
	}
	waitFor(t, func() bool { return len(client.Prompts("thread-stale")) == 1 })
	if client.Prompts("thread-stale")[0].Kind != "connection" {
		t.Fatalf("stale thread notice = %#v", client.Prompts("thread-stale"))
	}
	var result map[string]any
	if err := client.Request(ctx, "thread/list", map[string]any{}, &result); err != nil {
		t.Fatalf("healthy connection was lost: %v", err)
	}
}

func TestLastSubscriberUnsubscribesFromThread(t *testing.T) {
	unsubscribed := make(chan struct{}, 1)
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/resume" {
			return errors.New("expected thread/resume")
		}
		if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{}}); err != nil {
			return err
		}
		request, err = readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/unsubscribe" {
			return errors.New("expected thread/unsubscribe")
		}
		if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{}}); err != nil {
			return err
		}
		unsubscribed <- struct{}{}
		return nil
	})
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, unsubscribe, err := client.Subscribe(ctx, "thread-1")
	if err != nil {
		t.Fatal(err)
	}
	client.connectionMu.Lock()
	generation := client.generation
	client.connectionMu.Unlock()
	client.cacheThreadSettings("thread-1", ThreadSettings{
		Model: "stale-model", ReasoningEffort: "medium", CollaborationMode: "default",
	}, generation)
	if _, _, ok := client.cachedSettings("thread-1"); !ok {
		t.Fatal("thread settings were not cached")
	}
	unsubscribe()
	if _, _, ok := client.cachedSettings("thread-1"); ok {
		t.Fatal("last subscriber left stale thread settings cached")
	}
	select {
	case <-unsubscribed:
	case <-ctx.Done():
		t.Fatal("thread was not unsubscribed")
	}
}

func TestLastSubscriberInvalidatesSettingsAfterAConcurrentWatchTransition(t *testing.T) {
	client := newTestClient(filepath.Join(t.TempDir(), "missing.sock"))
	defer client.Close()
	client.watched["thread-1"] = 1
	client.retainTurnHistory("thread-1", true)
	client.cacheThreadSettings("thread-1", ThreadSettings{
		Model: "stale-model", ReasoningEffort: "medium", CollaborationMode: "default",
	}, 0)
	transition := client.watchLock("thread-1")
	transition.Lock()
	removed := make(chan struct{})
	go func() {
		client.removeWatch("thread-1")
		close(removed)
	}()
	client.cacheThreadSettings("thread-1", ThreadSettings{
		Model: "new-model", ReasoningEffort: "xhigh", CollaborationMode: "plan",
	}, 0)
	if _, _, ok := client.cachedSettings("thread-1"); !ok {
		t.Fatal("concurrent transition unexpectedly invalidated settings before it completed")
	}
	transition.Unlock()
	select {
	case <-removed:
	case <-time.After(5 * time.Second):
		t.Fatal("last subscriber removal did not complete")
	}
	if _, _, ok := client.cachedSettings("thread-1"); ok {
		t.Fatal("last subscriber left settings cached after the watch transition")
	}
}

func TestReplacementSubscriberPreventsUnsubscribeDuringTransition(t *testing.T) {
	releaseServer := make(chan struct{})
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		if request["method"] != "thread/resume" {
			return fmt.Errorf("expected thread/resume, got %v", request["method"])
		}
		if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{}}); err != nil {
			return err
		}
		<-releaseServer
		return nil
	})
	defer closeTestChannel(releaseServer)
	client := newTestClient(socket)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, unsubscribe, err := client.Subscribe(ctx, "thread-1")
	if err != nil {
		t.Fatal(err)
	}
	transition := client.watchLock("thread-1")
	transition.Lock()
	removed := make(chan struct{})
	go func() {
		unsubscribe()
		close(removed)
	}()
	replacement := make(chan error, 1)
	go func() {
		_, _, err := client.Subscribe(ctx, "thread-1")
		replacement <- err
	}()
	waitFor(t, func() bool {
		client.watchedMu.Lock()
		defer client.watchedMu.Unlock()
		return client.watched["thread-1"] == 2
	})
	transition.Unlock()
	select {
	case <-removed:
	case <-ctx.Done():
		t.Fatal("original subscriber was not removed")
	}
	if err := <-replacement; err != nil {
		t.Fatal(err)
	}
	client.watchedMu.Lock()
	watchers := client.watched["thread-1"]
	generation := client.watchedGeneration["thread-1"]
	client.watchedMu.Unlock()
	if watchers != 1 || generation == 0 {
		t.Fatalf("replacement subscription = %d watchers at generation %d", watchers, generation)
	}
}

func handshake(connection *websocket.Conn) error {
	request, err := readObject(connection)
	if err != nil {
		return err
	}
	params, _ := request["params"].(map[string]any)
	capabilities, _ := params["capabilities"].(map[string]any)
	if capabilities["experimentalApi"] != true {
		return errors.New("initialize did not enable the experimental API")
	}
	if err := writeObject(connection, map[string]any{
		"id": request["id"], "result": map[string]any{"userAgent": "codex-cli/99.0.0"},
	}); err != nil {
		return err
	}
	_, err = readObject(connection)
	return err
}

func serveUnixWebsocket(t *testing.T, handler func(*websocket.Conn) error) string {
	t.Helper()
	directory, err := os.MkdirTemp("/tmp", "wpc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(directory) })
	socket := filepath.Join(directory, "app-server.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	errorsChannel := make(chan error, 8)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, err := websocket.Accept(w, r, nil)
		if err != nil {
			errorsChannel <- err
			return
		}
		connection.SetReadLimit(readLimit)
		go func() {
			if err := handler(connection); err != nil {
				errorsChannel <- err
			}
		}()
	})}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errorsChannel <- err
		}
	}()
	t.Cleanup(func() {
		server.Close()
		select {
		case err := <-errorsChannel:
			t.Errorf("fake App Server: %v", err)
		default:
		}
	})
	return socket
}

func readObject(connection *websocket.Conn) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, data, err := connection.Read(ctx)
	if err != nil {
		return nil, err
	}
	var value map[string]any
	err = json.Unmarshal(data, &value)
	return value, err
}

func writeObject(connection *websocket.Conn, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return connection.Write(ctx, websocket.MessageText, data)
}

func closeTestChannel(channel chan struct{}) {
	select {
	case <-channel:
	default:
		close(channel)
	}
}

func settingsRollout(t *testing.T, mode string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	entry := map[string]any{
		"type": "turn_context", "payload": map[string]any{
			"collaboration_mode": map[string]any{"mode": mode},
		},
	}
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func freshThreadMetadata(threadID, cwd string, path any) map[string]any {
	return map[string]any{
		"id": threadID, "cwd": cwd, "path": path, "preview": "", "source": "vscode",
		"ephemeral": false, "historyMode": "paginated", "status": map[string]any{"type": "idle"},
		"turns": []any{},
	}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition was not met")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestQueueDeletionCompletionSurvivesRestart(t *testing.T) {
	for _, failure := range []string{"provider", "ledger", "started"} {
		t.Run(failure, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "app.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			var deleted atomic.Bool
			var started atomic.Bool
			var deletes atomic.Int32
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				connection, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer connection.Close(websocket.StatusNormalClosure, "")
				if err := handshake(connection); err != nil {
					return
				}
				for {
					request, err := readObject(connection)
					if err != nil {
						return
					}
					result := map[string]any{"data": []any{}, "nextCursor": nil}
					switch request["method"] {
					case "thread/queue/list":
						if !deleted.Load() {
							result["data"] = []any{map[string]any{"id": "queued-1", "clientUserMessageId": "client-1", "input": []any{map[string]any{"type": "text", "text": "queued text"}}}}
						}
					case "thread/queue/delete":
						deleted.Store(true)
						deletes.Add(1)
						result = map[string]any{"deleted": true}
					case "thread/items/list":
						if started.Load() {
							result["data"] = []any{map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "user-1", "type": "userMessage", "clientId": "client-1", "content": []any{map[string]any{"type": "text", "text": "queued text"}}}}}
						}
					default:
						t.Errorf("unexpected request: %v", request["method"])
						return
					}
					if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
						return
					}
				}
			})}
			go server.Serve(listener)
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			first := newTestClient(socket)
			if err := first.recordQueueAttempt("thread-1", "client-1", "queued text"); err != nil {
				t.Fatal(err)
			}
			err = first.DeleteQueueEntryWithCompletion(ctx, "thread-1", "queued-1", func() error {
				if failure == "ledger" {
					if err := os.Rename(first.queueLedgerPath, first.queueLedgerPath+".saved"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(first.queueLedgerPath, 0700); err != nil {
						t.Fatal(err)
					}
					return nil
				}
				return errors.New("catalog persistence failed")
			})
			if err == nil {
				t.Fatal("completion failure was hidden")
			}
			if failure == "ledger" {
				if err := os.Remove(first.queueLedgerPath); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(first.queueLedgerPath+".saved", first.queueLedgerPath); err != nil {
					t.Fatal(err)
				}
			}
			if err := first.RequireSubmissionAttemptsResolved(ctx, "thread-1"); err == nil {
				t.Fatal("lifecycle check forgot unfinished deletion")
			}
			first.Close()
			second := newTestClient(socket)
			defer second.Close()
			if failure == "started" {
				started.Store(true)
			}
			completed := 0
			err = second.ReconcileQueueDeletionsWithCompletion(ctx, "thread-1", func(id string) error {
				if id != "queued-1" {
					t.Fatal(id)
				}
				completed++
				return nil
			})
			if failure == "started" {
				if err == nil || !strings.Contains(err.Error(), "was started") || completed != 0 {
					t.Fatal("started message was cancelled", err, completed)
				}
			} else if err != nil || completed != 1 {
				t.Fatal("deletion did not recover", err, completed)
			}
			if deletes.Load() != 1 {
				t.Fatal("refresh mutated App Server queue", deletes.Load())
			}
			if _, attempted, err := second.queueDeletionAttempt("thread-1", "queued-1"); err != nil || attempted {
				t.Fatal("completed deletion retained intent", err)
			}
		})
	}
}

func TestThreadPolicyRejectsUnknownApprovalPolicy(t *testing.T) {
	if err := validateThreadPolicy(ThreadPolicy{ApprovalPolicy: "approve-everything"}); err == nil {
		t.Fatal("unsupported approval policy accepted")
	}
}
