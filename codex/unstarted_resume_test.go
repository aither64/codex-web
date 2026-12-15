package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestUnstartedResumeKeepsPolicyAndEmptyAdmission(t *testing.T) {
	for _, scenario := range []string{"empty", "closing", "active", "turn", "queue", "goal", "goal-disabled", "goal-error", "missing-turns", "fork", "unresolved", "changed-root", "unknown-resume", "update-error", "cancel", "prepared", "prepared-closing", "prepared-cold", "prepared-wrong", "prepared-foreign", "prepared-error"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "rollout.jsonl")
			if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			events := []string{}
			resumes, updates, metadataReads := 0, 0, 0
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			policy := ThreadPolicy{Sandbox: "danger-full-access", ApprovalPolicy: "never", DeveloperInstructions: "accepted member instructions"}
			socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
				if err := handshake(conn); err != nil {
					return err
				}
				for {
					r, err := readObject(conn)
					if err != nil {
						return nil
					}
					method, _ := r["method"].(string)
					mu.Lock()
					events = append(events, method)
					var result any
					var failure string
					switch method {
					case "thread/read":
						metadataReads++
						status := "idle"
						if scenario == "prepared-cold" || scenario == "prepared-closing" && resumes > 0 {
							status = "notLoaded"
						}
						if scenario == "active" {
							status = "active"
						}
						thread := map[string]any{"id": "member", "cwd": root, "projectId": "project", "source": "vscode", "ephemeral": false, "historyMode": "paginated", "path": path, "status": map[string]any{"type": status}}
						if scenario == "fork" {
							thread["forkedFromId"] = "parent"
						}
						if scenario == "changed-root" && metadataReads > 1 {
							thread["cwd"] = root + "/other"
						}
						result = map[string]any{"thread": thread}
					case "thread/turns/list":
						rows := []any{}
						if scenario == "turn" {
							rows = append(rows, map[string]any{"id": "prior", "status": "completed"})
						}
						result = map[string]any{"data": rows, "nextCursor": nil}
						if scenario == "missing-turns" {
							result = map[string]any{}
						}
					case "thread/queue/list":
						rows := []any{}
						if scenario == "queue" {
							rows = append(rows, map[string]any{"id": "queued", "clientUserMessageId": "queued", "input": []any{map[string]any{"type": "text", "text": "retained work"}}})
						}
						result = map[string]any{"data": rows, "nextCursor": nil}
					case "thread/goal/get":
						result = map[string]any{"goal": nil}
						if scenario == "goal" {
							goal := fixtureGoal("active")
							goal["threadId"] = "member"
							result = map[string]any{"goal": goal}
						}
						if scenario == "goal-disabled" {
							failure = "goals feature is disabled"
						}
						if scenario == "goal-error" {
							failure = "goal read unavailable"
						}
					case "thread/resume":
						resumes++
						params, _ := r["params"].(map[string]any)
						if params["approvalPolicy"] != "never" || params["sandbox"] != "danger-full-access" || params["developerInstructions"] != policy.DeveloperInstructions {
							t.Errorf("resume lost accepted policy: %+v", params)
						}
						result = map[string]any{"thread": map[string]any{"id": "member", "cwd": root}}
						if (scenario == "closing" || scenario == "prepared-closing" || scenario == "changed-root") && resumes == 1 {
							failure = "thread member is closing; retry thread/resume after the thread is closed"
						}
						if scenario == "unknown-resume" {
							failure = "unknown resume outcome"
						}
						if scenario == "cancel" {
							cancel()
							mu.Unlock()
							continue
						}
					case "thread/settings/update":
						updates++
						params, _ := r["params"].(map[string]any)
						sandbox, _ := params["sandboxPolicy"].(map[string]any)
						if params["approvalPolicy"] != "never" || sandbox["type"] != "dangerFullAccess" {
							t.Errorf("settings lost policy: %+v", params)
						}
						result = map[string]any{}
						if scenario == "update-error" || scenario == "prepared-error" {
							failure = "update outcome unavailable"
						}
					default:
						mu.Unlock()
						return fmt.Errorf("unexpected RPC %s", method)
					}
					mu.Unlock()
					response := map[string]any{"id": r["id"], "result": result}
					if failure != "" {
						delete(response, "result")
						response["error"] = map[string]any{"code": -32600, "message": failure}
					}
					if err := writeObject(conn, response); err != nil {
						return nil
					}
				}
			})
			client := NewWithOptions(socket, ClientOptions{ThreadSourceKinds: []string{"vscode"}})
			defer client.Close()
			if scenario == "unresolved" {
				if err := client.PrepareSend("member", "pending", "pending", "fixture", false); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasPrefix(scenario, "prepared") {
				opts := TurnOptions{ThreadPolicy: policy, Model: "model"}
				if err := client.PrepareSendWithOptions("member", "first", "id", "assignment", false, opts); err != nil {
					t.Fatal(err)
				}
				if scenario == "prepared-wrong" {
					opts.Model = "other"
				}
				if scenario == "prepared-foreign" {
					if err := client.PrepareSend("member", "second", "other", "assignment", false); err != nil {
						t.Fatal(err)
					}
				}
				err := client.PinUnstartedThreadForQueue(ctx, "member", "first", "id", "assignment", opts)
				mu.Lock()
				defer mu.Unlock()
				wantErr := scenario == "prepared-wrong" || scenario == "prepared-foreign" || scenario == "prepared-error"
				wantResumes, wantUpdates := 0, 0
				switch scenario {
				case "prepared", "prepared-error":
					wantResumes, wantUpdates = 1, 1
				case "prepared-closing":
					wantResumes = 1
				}
				if (err != nil) != wantErr || resumes != wantResumes || updates != wantUpdates {
					t.Fatal("prepared queue admission", err, resumes, updates, events)
				}
				return
			}
			used, err := client.ReconcileUnstartedThreadInstructionsWithPolicy(ctx, "member", policy)
			mu.Lock()
			defer mu.Unlock()
			switch scenario {
			case "empty", "closing":
				expected := 1
				if scenario == "closing" {
					expected = 2
				}
				if !used || err != nil || resumes != expected || updates != 1 {
					t.Fatal(used, err, resumes, updates, events)
				}
				if events[len(events)-1] != "thread/settings/update" {
					t.Fatal("update did not follow successful resume", events)
				}
			case "active", "turn", "queue", "goal", "goal-disabled", "fork":
				if used || err != nil || resumes != 0 || updates != 0 {
					t.Fatal("nonempty recipient resumed", used, err, events)
				}
			case "unknown-resume", "update-error", "cancel":
				if !used || err == nil || resumes != 1 || updates > 1 {
					t.Fatal("uncertain mutation replayed", used, err, events)
				}
				if scenario == "cancel" && !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case "changed-root":
				if !used || err == nil || resumes != 1 || updates != 0 {
					t.Fatal("identity drift resumed", used, err, events)
				}
			default:
				if err == nil || resumes != 0 || updates != 0 {
					t.Fatal("unknown empty proof accepted", used, err, events)
				}
			}
		})
	}
}

func TestOrdinaryResumeStillUpdatesLoadedPolicyBeforeResume(t *testing.T) {
	events := []string{}
	socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
		if err := handshake(conn); err != nil {
			return err
		}
		for range 3 {
			r, err := readObject(conn)
			if err != nil {
				return err
			}
			events = append(events, r["method"].(string))
			result := map[string]any{}
			if r["method"] == "thread/read" {
				result["thread"] = map[string]any{"id": "member", "status": map[string]any{"type": "idle"}}
			}
			if err := writeObject(conn, map[string]any{"id": r["id"], "result": result}); err != nil {
				return err
			}
		}
		return nil
	})
	c := New(socket)
	defer c.Close()
	err := c.resumeThreadWithPolicy(context.Background(), "member", ThreadPolicy{Sandbox: "danger-full-access", ApprovalPolicy: "never"}, true)
	if err != nil || !reflect.DeepEqual(events, []string{"thread/read", "thread/settings/update", "thread/resume"}) {
		t.Fatal(events, err)
	}
}
