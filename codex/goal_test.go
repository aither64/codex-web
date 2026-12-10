package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func fixtureGoal(status string) map[string]any {
	return map[string]any{"threadId": "root", "objective": "Original objective", "status": status, "tokenBudget": 1000, "tokensUsed": 12, "timeUsedSeconds": 3, "createdAt": 1, "updatedAt": 2}
}
func TestTypedGoalReadsArePassiveAndValidateResponse(t *testing.T) {
	for _, kind := range []string{"none", "active", "foreign", "unknown", "missing-counter", "missing-goal", "disabled"} {
		t.Run(kind, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
				if err := handshake(conn); err != nil {
					return err
				}
				call, err := readObject(conn)
				if err != nil {
					return err
				}
				if call["method"] != "thread/goal/get" {
					return fmt.Errorf("read loaded thread: %v", call)
				}
				goal := fixtureGoal("active")
				result := map[string]any{"goal": goal}
				switch kind {
				case "none":
					result["goal"] = nil
				case "foreign":
					goal["threadId"] = "other"
				case "unknown":
					goal["status"] = "future"
				case "missing-counter":
					delete(goal, "tokensUsed")
				case "missing-goal":
					delete(result, "goal")
				case "disabled":
					return writeObject(conn, map[string]any{"id": call["id"], "error": map[string]any{"code": -32600, "message": "goals feature is disabled"}})
				}
				return writeObject(conn, map[string]any{"id": call["id"], "result": result})
			})
			client := newTestClient(socket)
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			goal, err := client.GetGoal(ctx, "root")
			if (kind == "none" && (goal != nil || err != nil)) || (kind == "active" && (goal == nil || err != nil)) || (kind != "none" && kind != "active" && err == nil) {
				t.Fatalf("goal=%+v err=%v", goal, err)
			}
			if kind == "disabled" && !errors.Is(err, ErrGoalsDisabled) {
				t.Fatal(err)
			}
		})
	}
}
func TestGoalSetNullableBudgetAndNoInventedStatus(t *testing.T) {
	for _, budget := range []string{"keep", "clear", "set"} {
		t.Run(budget, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
				if err := handshake(conn); err != nil {
					return err
				}
				call, err := readObject(conn)
				if err != nil {
					return err
				}
				p := call["params"].(map[string]any)
				v, present := p["tokenBudget"]
				if call["method"] != "thread/goal/set" || p["origin"] != "automatic" || p["objective"] != "Amended" || p["status"] != nil || (budget == "keep" && present) || (budget == "clear" && (!present || v != nil)) || (budget == "set" && v != float64(500)) {
					return fmt.Errorf("bad goal wire: %v", call)
				}
				g := fixtureGoal("active")
				g["objective"] = "Amended"
				return writeObject(conn, map[string]any{"id": call["id"], "result": map[string]any{"goal": g}})
			})
			client := newTestClient(socket)
			defer client.Close()
			value := int64(500)
			update := GoalBudgetUpdate{Present: budget != "keep"}
			if budget == "set" {
				update.Value = &value
			}
			objective := "  Amended  "
			if _, err := client.SetGoal(context.Background(), "root", GoalSetParams{Objective: &objective, Origin: GoalOriginAutomatic, TokenBudget: update}); err != nil {
				t.Fatal(err)
			}
		})
	}
	client := newTestClient("/unconnected")
	defer client.Close()
	objective := strings.Repeat("😀", 4000)
	if ValidateGoalObjective(objective) != nil || ValidateGoalObjective(objective+"x") == nil {
		t.Fatal("Unicode scalar bound differs")
	}
	if _, err := client.SetGoal(context.Background(), "root", GoalSetParams{Objective: &objective}); err == nil || errors.Is(err, ErrGoalOutcomeUnknown) {
		t.Fatal("missing provenance reached transport")
	}
}
func TestGoalUnknownMutationAndNotification(t *testing.T) {
	socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
		if err := handshake(conn); err != nil {
			return err
		}
		call, err := readObject(conn)
		if err != nil {
			return err
		}
		return writeObject(conn, map[string]any{"id": call["id"], "result": map[string]any{}})
	})
	client := newTestClient(socket)
	defer client.Close()
	objective := "Amended"
	if _, err := client.SetGoal(context.Background(), "root", GoalSetParams{Objective: &objective, Origin: GoalOriginUser}); !errors.Is(err, ErrGoalOutcomeUnknown) {
		t.Fatal("unvalidated mutation was not uncertain", err)
	}
	params, _ := json.Marshal(map[string]any{"threadId": "root", "turnId": nil, "goal": fixtureGoal("paused")})
	if event, err := DecodeGoalNotification("thread/goal/updated", params); err != nil || event.Goal.Status != GoalPaused {
		t.Fatal(event, err)
	}
	if _, err := DecodeGoalNotification("thread/goal/updated", []byte(`{"threadId":"other","goal":{"threadId":"root"}}`)); err == nil {
		t.Fatal("foreign goal event accepted")
	}
}

func TestGoalClearDistinguishesAbsenceFromUnknownOutcome(t *testing.T) {
	for _, value := range []any{true, false, nil} {
		socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
			if err := handshake(conn); err != nil {
				return err
			}
			call, err := readObject(conn)
			if err != nil {
				return err
			}
			params := call["params"].(map[string]any)
			if call["method"] != "thread/goal/clear" || params["threadId"] != "root" || params["origin"] != "user" {
				return fmt.Errorf("invalid clear request: %v", call)
			}
			return writeObject(conn, map[string]any{"id": call["id"], "result": map[string]any{"cleared": value}})
		})
		client := newTestClient(socket)
		cleared, err := client.ClearGoal(context.Background(), "root", GoalOriginUser)
		client.Close()
		if value == nil {
			if !errors.Is(err, ErrGoalOutcomeUnknown) {
				t.Fatal("missing clear receipt was replayable", err)
			}
		} else if err != nil || cleared != value.(bool) {
			t.Fatal(cleared, err)
		}
	}
}
func TestGoalStopPausesBeforeOrdinaryInterruptAndReconciles(t *testing.T) {
	for _, pauseStatus := range []string{"paused", "budgetLimited"} {
		t.Run(pauseStatus, func(t *testing.T) {
			var step atomic.Int32
			socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
				if err := handshake(conn); err != nil {
					return err
				}
				for _, method := range []string{"thread/goal/get", "thread/goal/set", "thread/goal/get"} {
					call, err := readObject(conn)
					if err != nil {
						return err
					}
					if call["method"] != method {
						return fmt.Errorf("unexpected stop step %v", call)
					}
					step.Add(1)
					status := "active"
					if step.Load() > 1 {
						status = pauseStatus
					}
					if step.Load() == 2 && call["params"].(map[string]any)["status"] != "paused" {
						return fmt.Errorf("did not request pause")
					}
					if err = writeObject(conn, map[string]any{"id": call["id"], "result": map[string]any{"goal": fixtureGoal(status)}}); err != nil {
						return err
					}
				}
				return nil
			})
			client := newTestClient(socket)
			defer client.Close()
			called := false
			result, err := client.StopGoalWithInterrupt(context.Background(), "root", func(context.Context, string) error {
				if step.Load() != 2 {
					return errors.New("ordinary interruption ran before pause")
				}
				called = true
				return ErrNoActiveTurn
			})
			if err != nil || !called || !result.Complete() || !result.Idle || result.Goal.Status != GoalStatus(pauseStatus) {
				t.Fatalf("stop=%+v err=%v", result, err)
			}
		})
	}
}
