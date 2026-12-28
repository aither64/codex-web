//go:build codex_integration

package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A private native daemon and synthetic provider exercise the loaded-settings
// TOCTOU at idle teardown. No installed socket, user home or real model is used.
func TestNativeFirstAssignmentIdleEviction(t *testing.T) {
	runNativeFirstAssignmentIdleEviction(t, "0.174.0", false)
}

func TestNativeQueuedAssignmentIdleEviction0177(t *testing.T) {
	runNativeFirstAssignmentIdleEviction(t, "0.177.3", true)
}

func TestNativeQueuedAssignmentIdleEviction0180(t *testing.T) {
	runNativeFirstAssignmentIdleEviction(t, "0.180.0", true)
}

func runNativeFirstAssignmentIdleEviction(t *testing.T, version string, queued bool) {
	for _, resumeFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("resume-first=%t", resumeFirst), func(t *testing.T) {
			var inference atomic.Int32
			h := newRecoveryIntegrationHarness(t, "thread_unload_delay_secs = 1\n[features]\ngoals=true\n", "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				inference.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				event := func(v any) { b, _ := json.Marshal(v); fmt.Fprintf(w, "data: %s\n\n", b) }
				event(map[string]any{"type": "response.created", "response": map[string]any{"id": "fixture"}})
				event(map[string]any{"type": "response.output_item.done", "item": map[string]any{"type": "message", "role": "assistant", "id": "answer", "phase": "final_answer", "content": []any{map[string]any{"type": "output_text", "text": "Fixture completed."}}}})
				event(map[string]any{"type": "response.completed", "response": map[string]any{"id": "fixture"}})
			}))
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			integrationRequireVersion(t, exec.CommandContext(ctx, h.binary, "--version"), "codex-cli "+version)
			h.command = exec.Command(h.binary, "app-server", "--strict-config", "--listen", "unix://"+h.socket)
			h.command.Dir = h.cwd
			h.command.Env = h.environment()
			for i, value := range h.command.Env {
				if strings.HasPrefix(value, "RUST_LOG=") {
					h.command.Env[i] = "RUST_LOG=codex_core=debug,codex_app_server=debug"
				}
			}
			h.command.Stdout, h.command.Stderr = h.log, h.log
			if err := h.command.Start(); err != nil {
				t.Fatal(err)
			}
			creator := NewWithOptions(h.socket, ClientOptions{ThreadSourceKinds: []string{"vscode"}})
			defer creator.Close()
			for {
				if err := creator.Ensure(ctx); err == nil {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(20 * time.Millisecond):
				}
			}
			project, err := creator.CreateProject(ctx, "Idle eviction fixture", "idle-eviction-fixture")
			if err != nil {
				t.Fatal(err)
			}
			policy := ThreadPolicy{Sandbox: "danger-full-access", ApprovalPolicy: "never"}
			thread, err := creator.StartThreadWithSettings(ctx, h.cwd, map[string]string{}, ThreadSettings{ProjectID: project.ID, Policy: policy})
			if err != nil {
				t.Fatal(err)
			}
			if err := creator.BootstrapHeadlessThread(ctx, thread, h.cwd, project.ID, "Internal fixture initialization for "+thread); err != nil {
				metadata, readErr := creator.ReadThreadMetadata(ctx, thread, false)
				t.Fatalf("bootstrap=%v metadata=%+v read=%v", err, metadata, readErr)
			}
			creator.Close() // Removing the creation subscriber arms the native idle timer.
			upstream := NewWithOptions(h.socket, ClientOptions{ThreadSourceKinds: []string{"vscode"}})
			defer upstream.Close()
			var intercepted atomic.Bool
			proxy := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				for {
					request, err := readObject(connection)
					if err != nil {
						return nil
					}
					method, _ := request["method"].(string)
					call, stop := context.WithTimeout(ctx, 3*time.Second)
					var result json.RawMessage
					err = upstream.Request(call, method, request["params"], &result)
					stop()
					t.Logf("proxy method=%s error=%v", method, err)
					// Delay the first successful loaded metadata reply, not the native
					// actor, until Shutdown has been submitted. Shutdown can finish before the next RPC.
					if method == "thread/read" && err == nil && intercepted.CompareAndSwap(false, true) {
						var response struct {
							Thread struct {
								ID     string         `json:"id"`
								Status map[string]any `json:"status"`
							} `json:"thread"`
						}
						if json.Unmarshal(result, &response) != nil || response.Thread.ID != thread || response.Thread.Status["type"] != "idle" {
							return fmt.Errorf("fixture did not capture a loaded idle thread: %s", result)
						}
						for {
							log, readErr := os.ReadFile(h.log.Name())
							if readErr != nil {
								return readErr
							}
							if strings.Contains(string(log), "has no subscribers and is idle; shutting down") {
								break
							}
							select {
							case <-ctx.Done():
								return nil
							case <-time.After(100 * time.Microsecond):
							}
						}
					}
					if err != nil {
						code, message := -32000, err.Error()
						var rpc *rpcCallError
						if errors.As(err, &rpc) {
							code, message = rpc.code, rpc.message
						}
						if e := writeObject(connection, map[string]any{"id": request["id"], "error": map[string]any{"code": code, "message": message}}); e != nil {
							return nil
						}
					} else if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
						return nil
					}
				}
			})
			client := NewWithOptions(proxy, ClientOptions{ThreadSourceKinds: []string{"vscode"}})
			defer client.Close()
			call, stop := context.WithTimeout(ctx, 5*time.Second)
			options := TurnOptions{ThreadPolicy: policy}
			if queued {
				if err := client.PrepareSendWithOptions(thread, "Fixture first assignment", "first", "fixture", false, options); err != nil {
					t.Fatal(err)
				}
				if resumeFirst {
					err = client.PinUnstartedThreadForQueue(call, thread, "Fixture first assignment", "first", "fixture", options)
				} else {
					_, err = client.QueueWithPolicy(call, thread, "Fixture first assignment", "first", policy)
				}
			} else if resumeFirst {
				used, refreshErr := client.ReconcileUnstartedThreadInstructionsWithPolicy(call, thread, policy)
				err = refreshErr
				if !used {
					t.Fatal("fresh initialized member did not use empty admission", err)
				}
			} else {
				err = client.ReconcileThreadInstructionsWithPolicy(call, thread, policy)
			}
			stop()
			t.Logf("thread=%s resume-first=%t refresh=%v", thread, resumeFirst, err)
			if resumeFirst {
				if inference.Load() != 0 {
					t.Fatal("resume released work before first assignment")
				}
				if err != nil {
					t.Fatal(err)
				}
				if queued {
					entry, err := client.QueueWithPolicy(ctx, thread, "Fixture first assignment", "first", policy)
					if err != nil || entry.ClientUserMessageID != "first" {
						t.Fatal("queue admission", entry.ID, err)
					}
					if err := client.ActivateThreadWithSettings(ctx, thread, ThreadSettings{Policy: policy}); err != nil {
						t.Fatal(err)
					}
					entries, err := client.ListQueue(ctx, thread)
					if err != nil {
						t.Fatal(err)
					}
					if len(entries) != 0 && entries[0].ID == entry.ID {
						if err := client.StartQueueWithPolicy(ctx, thread, entry.ID, policy); err != nil {
							t.Fatal(err)
						}
					}
				} else if _, err := client.SendWithOptions(ctx, thread, "Fixture first assignment", "first", "fixture", options); err != nil {
					t.Fatal(err)
				}
				for inference.Load() == 0 {
					select {
					case <-ctx.Done():
						t.Fatal("first task did not reach synthetic provider", ctx.Err())
					case <-time.After(20 * time.Millisecond):
					}
				}
			} else {
				if err == nil {
					t.Fatal("race did not reproduce a stalled settings update")
				}
				later, done := context.WithTimeout(ctx, time.Second)
				_, readErr := upstream.ReadThreadMetadata(later, thread, true)
				done()
				// Depending on when the native loop exits, a queued settings
				// update can stall behind Shutdown or reach an already dead actor.
				// In the latter case the thread must remain readable.
				var rpc *rpcCallError
				rejected := queued && errors.As(err, &rpc) &&
					((rpc.code == -32603 && rpc.message == "failed to update thread settings: internal error; agent loop died unexpectedly") ||
						(rpc.code == -32600 && rpc.message == "thread not found: "+thread))
				if rejected {
					if readErr != nil {
						t.Fatal("read after definite settings refusal", readErr)
					}
				} else if !errors.Is(readErr, context.DeadlineExceeded) {
					t.Fatalf("later thread read was not stalled: %v", readErr)
				}
				if inference.Load() != 0 {
					t.Fatal("failed admission released work")
				}
			}
			if !intercepted.Load() {
				t.Fatal("loaded observation was not intercepted")
			}
			t.Logf("synthetic inference requests=%d", inference.Load())
		})
	}
}
