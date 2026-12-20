package codex

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestManualDaybreakSend(t *testing.T) {
	testDaybreakSend(t, false)
}

func TestLoadedDaybreakSend(t *testing.T) {
	testDaybreakSend(t, true)
}

func testDaybreakSend(t *testing.T, loaded bool) {
	t.Helper()
	socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
		if err := handshake(conn); err != nil {
			return err
		}
		methods := []string{"thread/resume", "thread/turns/list", "model/list", "turn/start"}
		if loaded {
			methods[0], methods[1] = "thread/turns/list", "thread/read"
		}
		for _, method := range methods {
			req, err := readObject(conn)
			if err != nil {
				return err
			}
			if req["method"] != method {
				return fmt.Errorf("got %v, want %s", req["method"], method)
			}
			params := req["params"].(map[string]any)
			var result any
			switch method {
			case "thread/resume", "thread/read":
				result = map[string]any{"thread": map[string]any{
					"id": "worker", "model": "selected", "reasoningEffort": "xhigh", "modelProvider": "subscription",
					"daybreakEnabled": true, "status": map[string]any{"type": "idle"},
				}}
			case "thread/turns/list":
				result = map[string]any{"data": []any{}}
			case "model/list":
				if params["modelProvider"] != "subscription" {
					return fmt.Errorf("unexpected discovery provider: %v", params)
				}
				result = map[string]any{"data": []any{map[string]any{"model": "selected", "availableAccessPrograms": map[string]any{"cyber": []string{"standard", "daybreakRed"}, "daybreakAvailability": "available"}}}}
			case "turn/start":
				if params["cyberAccessProgram"] != "daybreakRed" || params["model"] != "selected" || params["effort"] != "xhigh" {
					return fmt.Errorf("wrong worker selection: %v", params)
				}
				result = map[string]any{"turn": map[string]any{"id": "turn-1"}}
			}
			if err := writeObject(conn, map[string]any{"id": req["id"], "result": result}); err != nil {
				return err
			}
		}
		return nil
	})
	client := newTestClient(socket)
	client.options.ManageDaybreak = true
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if loaded {
		if err := client.Ensure(ctx); err != nil {
			t.Fatal(err)
		}
		ctx = client.LoadedSendContext("worker")(ctx)
	}
	receipt, err := client.Send(ctx, "worker", "Summarize this README.", "manual-id", "")
	if err != nil || receipt.TurnID != "turn-1" {
		t.Fatalf("send: %+v, %v", receipt, err)
	}
}

func TestDaybreakDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name               string
		enabled            bool
		programs           []string
		availability, want string
		reject             bool
	}{
		{"prefer blue", true, []string{"daybreakRed", "daybreakBlue"}, "available", "daybreakBlue", false},
		{"explicit standard", false, []string{"standard", "daybreakBlue"}, "available", "standard", false},
		{"daybreak only", false, []string{"daybreakRed"}, "available", "", true},
		{"unenrolled", true, []string{"daybreakBlue"}, "enrollmentRequired", "", true},
		{"no metadata", true, nil, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := Model{Model: "selected"}
			if tc.programs != nil {
				model.AvailableAccessPrograms = &ModelAccessPrograms{Cyber: tc.programs, DaybreakAvailability: tc.availability}
			}
			got, err := selectTurnProgram([]Model{model}, "selected", tc.enabled)
			if got != tc.want || (err != nil) != tc.reject || errors.Is(err, ErrAccessProgramUnavailable) != tc.reject {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestManualDaybreakSaveAndQueue(t *testing.T) {
	for _, tc := range []struct {
		name, current, saved string
	}{
		{"current", "selected", ""},
		{"pending", "unsupported", "selected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testManualDaybreakSaveAndQueue(t, tc.current, tc.saved)
		})
	}
}

func testManualDaybreakSaveAndQueue(t *testing.T, currentModel, savedModel string) {
	enabled := false
	socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
		if err := handshake(conn); err != nil {
			return err
		}
		for {
			req, err := readObject(conn)
			if err != nil {
				return nil
			}
			params := req["params"].(map[string]any)
			thread := map[string]any{"id": "worker", "cwd": "/work", "model": currentModel, "reasoningEffort": "high", "modelProvider": "openai", "daybreakEnabled": enabled}
			var result any
			switch method := req["method"]; method {
			case "thread/read":
				result = map[string]any{"thread": thread}
			case "thread/turns/list":
				result = map[string]any{"data": []any{}}
			case "thread/queue/list":
				result = map[string]any{"data": []any{}}
			case "model/list":
				result = map[string]any{"data": []any{map[string]any{"model": "selected", "availableAccessPrograms": map[string]any{"cyber": []string{"standard", "daybreakBlue"}}}}}
			case "thread/metadata/update":
				if len(params) != 2 || params["threadId"] != "worker" || params["daybreakEnabled"] != true {
					return fmt.Errorf("wrong preference update: %v", params)
				}
				enabled = true
				thread["daybreakEnabled"] = true
				result = map[string]any{"thread": thread}
			default:
				return fmt.Errorf("unexpected request %s", method)
			}
			if err := writeObject(conn, map[string]any{"id": req["id"], "result": result}); err != nil {
				return err
			}
		}
	})
	client := newTestClient(socket)
	client.options.ManageDaybreak = true
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	admissions := 0
	beforeWrite := func() error { admissions++; return nil }
	// An eligible current model must not authorize an ineligible saved one.
	if _, err := client.SetThreadDaybreakForModel(ctx, "worker", "unsupported", true, beforeWrite); !errors.Is(err, ErrAccessProgramUnavailable) || admissions != 0 {
		t.Fatalf("unsupported selection: %v, admissions %d", err, admissions)
	}
	saved, err := client.SetThreadDaybreakForModel(ctx, "worker", savedModel, true, beforeWrite)
	if err != nil || admissions != 1 || saved.Daybreak != "on" || saved.Model != currentModel || saved.ReasoningEffort != "high" {
		t.Fatalf("save: %+v, %v", saved, err)
	}
	if _, err := client.Queue(ctx, "worker", "Review documentation", "queue-id"); err == nil || !strings.Contains(err.Error(), "queued messages cannot select Daybreak") {
		t.Fatalf("queue: %v", err)
	}
}
