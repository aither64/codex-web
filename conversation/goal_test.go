package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation/backend"
)

func goalFixture() backend.Goal {
	return backend.Goal{ThreadID: "trusted", Objective: "Private objective", Status: backend.GoalActive, TokensUsed: 12, TimeUsedSeconds: 3, CreatedAt: 1, UpdatedAt: 2}
}

type goalFixtureProvider struct {
	reads, writes, stops int
	err                  error
	snapshot             backend.GoalSnapshot
	stop                 backend.StopResult
	mutation             backend.GoalMutation
}

func (p *goalFixtureProvider) ReadGoal(context.Context, backend.Identity) (backend.GoalSnapshot, error) {
	p.reads++
	return p.snapshot, p.err
}
func (p *goalFixtureProvider) MutateGoal(_ context.Context, _ backend.Identity, m backend.GoalMutation) (backend.GoalSnapshot, error) {
	p.writes++
	p.mutation = m
	return p.snapshot, p.err
}
func (p *goalFixtureProvider) Stop(context.Context, backend.Identity) (backend.StopResult, error) {
	p.stops++
	return p.stop, p.err
}
func goalFixtureHandler(t *testing.T, p *goalFixtureProvider, caps Capabilities, support bool) *Handler {
	t.Helper()
	handler, err := NewHandler(Options{AllowedOrigins: []string{"https://example.test"}, Logger: log.New(&bytes.Buffer{}, "", 0), Resolver: ResolverFunc(func(context.Context, ResolveRequest) (Target, error) {
		target := Target{Client: &fakeClient{}, ThreadID: "trusted", Directory: "/workspace", Capabilities: caps, MutationLock: NewMutationLock()}
		if support {
			target.GoalRead = p
			target.GoalWrite = p
			target.Stop = p
		}
		return target, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	return handler
}
func goalRequest(h *Handler, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/codex/conversations/opaque/"+path, strings.NewReader(body))
	r.Header.Set("Origin", "https://example.test")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func TestGoalHTTPOptionalGrantsAndStrictMutation(t *testing.T) {
	g := goalFixture()
	expected, _ := json.Marshal(g)
	valid := `{"action":"edit","expectedGoal":` + string(expected) + `,"objective":"Updated","tokenBudget":null}`
	for _, test := range []struct {
		name, body   string
		cap, support bool
		status       int
	}{
		{"edit", valid, true, true, 200}, {"denied", valid, false, true, 403}, {"unsupported", valid, true, false, 501},
		{"duplicate", strings.Replace(valid, `"action":"edit"`, `"action":"edit","action":"clear"`, 1), true, true, 400},
		{"case", strings.Replace(valid, `"action"`, `"Action"`, 1), true, true, 400},
		{"provenance", strings.TrimSuffix(valid, "}") + `,"origin":"user"}`, true, true, 400},
		{"routing", strings.TrimSuffix(valid, "}") + `,"threadId":"other"}`, true, true, 400},
		{"status with budget", strings.Replace(valid, `"edit"`, `"resume"`, 1), true, true, 400},
		{"bad budget", strings.Replace(valid, `"tokenBudget":null`, `"tokenBudget":0`, 1), true, true, 400},
		{"no expected", `{"action":"clear"}`, true, true, 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := &goalFixtureProvider{snapshot: backend.GoalSnapshot{ThreadID: "trusted", Goal: &g}}
			w := goalRequest(goalFixtureHandler(t, p, Capabilities{GoalWrite: test.cap}, test.support), "POST", "goal", test.body)
			if w.Code != test.status || (p.writes > 0) != (test.status == 200) {
				t.Fatal(w.Code, w.Body.String(), p.writes)
			}
		})
	}
	for _, kind := range []string{"read", "empty", "disabled", "wrong-thread"} {
		t.Run(kind, func(t *testing.T) {
			p := &goalFixtureProvider{snapshot: backend.GoalSnapshot{ThreadID: "trusted", Goal: &g}}
			status := 200
			switch kind {
			case "empty":
				p.snapshot.Goal = nil
			case "disabled":
				p.err = backend.ErrGoalDisabled
				status = 503
			case "wrong-thread":
				p.snapshot.ThreadID = "other"
				status = 503
			}
			w := goalRequest(goalFixtureHandler(t, p, Capabilities{GoalRead: true}, true), "GET", "goal", "")
			if w.Code != status || p.reads != 1 {
				t.Fatal(w.Code, w.Body.String(), p.reads)
			}
			if kind == "disabled" && !strings.Contains(w.Body.String(), "goal_disabled") {
				t.Fatal(w.Body.String())
			}
		})
	}
}
func TestStopUsesInterruptOnlyGrantAndRedactsGoal(t *testing.T) {
	for _, partial := range []bool{false, true} {
		p := &goalFixtureProvider{stop: backend.StopResult{GoalPaused: true, Interrupted: true, Goal: func() *backend.Goal { g := goalFixture(); g.Status = backend.GoalPaused; return &g }()}}
		if partial {
			p.err = errors.New("private native diagnostic")
			p.stop.Interrupted = false
			p.stop.InterruptError = "private objective or provider diagnostic"
		}
		w := goalRequest(goalFixtureHandler(t, p, Capabilities{Interrupt: true}, true), "POST", "interrupt", "{}")
		status := 202
		if partial {
			status = 503
		}
		if w.Code != status || p.stops != 1 || strings.Contains(w.Body.String(), "Private objective") || strings.Contains(w.Body.String(), "tokenBudget") || strings.Contains(w.Body.String(), "diagnostic") || strings.Contains(w.Body.String(), `"goal"`) {
			t.Fatal(w.Code, w.Body.String(), p.stops)
		}
		if partial && !strings.Contains(w.Body.String(), "stop_incomplete") {
			t.Fatal(w.Body.String())
		}
	}
}

type scopedGoalFixture struct {
	current                  codex.Goal
	set                      codex.GoalSetParams
	calls                    int
	busy                     bool
	absent                   bool
	readErr, turnErr, setErr error
	threads                  []string
}

func (p *scopedGoalFixture) GetGoal(_ context.Context, thread string) (*codex.Goal, error) {
	p.threads = append(p.threads, thread)
	if p.absent || p.readErr != nil {
		return nil, p.readErr
	}
	return &p.current, nil
}
func (p *scopedGoalFixture) SetGoal(_ context.Context, thread string, params codex.GoalSetParams) (codex.Goal, error) {
	p.threads = append(p.threads, thread)
	p.calls++
	p.set = params
	return p.current, p.setErr
}
func (p *scopedGoalFixture) ClearGoal(context.Context, string, codex.GoalMutationOrigin) (bool, error) {
	p.calls++
	return true, nil
}
func (p *scopedGoalFixture) ActiveTurnID(_ context.Context, thread string) (string, error) {
	p.threads = append(p.threads, thread)
	if p.turnErr != nil {
		return "", p.turnErr
	}
	if p.busy {
		return "active", nil
	}
	return "", nil
}
func TestScopedNativeGoalAdapterConflictAndIdleBoundary(t *testing.T) {
	g := goalFixture()
	p := &scopedGoalFixture{current: codex.Goal{ThreadID: g.ThreadID, Objective: g.Objective, Status: codex.GoalActive, TokensUsed: 100, TimeUsedSeconds: 4, CreatedAt: 1, UpdatedAt: 9}}
	ops := CodexGoalOperations(p, p, nil, p)
	id := backend.Identity{ConversationID: "trusted"}
	text := "Amended"
	m := backend.GoalMutation{Action: backend.GoalEdit, ExpectedGoal: &g, Objective: &text}
	if _, err := ops.GoalWrite.MutateGoal(context.Background(), id, m); err != nil || p.calls != 1 || p.set.Origin != codex.GoalOriginUser || p.set.Status != nil || p.set.TokenBudget.Present {
		t.Fatal(err, p.calls, p.set)
	}
	p.busy = true
	if _, err := ops.GoalWrite.MutateGoal(context.Background(), id, m); !errors.Is(err, backend.ErrGoalEditBusy) || p.calls != 1 {
		t.Fatal(err, p.calls)
	}
	p.busy = false
	g.Objective = "Stale"
	if _, err := ops.GoalWrite.MutateGoal(context.Background(), id, m); !errors.Is(err, backend.ErrGoalConflict) || p.calls != 1 {
		t.Fatal(err, p.calls)
	}
	if empty := CodexGoalOperations(nil, nil, nil, nil); empty.GoalRead != nil || empty.GoalWrite != nil || empty.Stop != nil {
		t.Fatal("unsupported groups became available")
	}
}

func TestGoalCreateHTTPStrictMutation(t *testing.T) {
	valid := `{"action":"create","expectedGoal":null,"expectedThreadId":"trusted","objective":"  New objective  "}`
	g, _ := json.Marshal(goalFixture())
	for _, test := range []struct {
		name, body string
		status     int
	}{
		{"create", valid, 200},
		{"configured budget", strings.TrimSuffix(valid, "}") + `,"tokenBudget":null}`, 200},
		{"positive budget", strings.TrimSuffix(valid, "}") + `,"tokenBudget":32}`, 200},
		{"missing null", strings.Replace(valid, `"expectedGoal":null,`, "", 1), 400},
		{"present goal", strings.Replace(valid, `"expectedGoal":null`, `"expectedGoal":`+string(g), 1), 400},
		{"missing thread", strings.Replace(valid, `"expectedThreadId":"trusted",`, "", 1), 400},
		{"wrong thread", strings.Replace(valid, `"trusted"`, `"other"`, 1), 400},
		{"empty thread", strings.Replace(valid, `"trusted"`, `" "`, 1), 400},
		{"null thread", strings.Replace(valid, `"trusted"`, `null`, 1), 400},
		{"numeric thread", strings.Replace(valid, `"trusted"`, `7`, 1), 400},
		{"missing objective", strings.Replace(valid, `,"objective":"  New objective  "`, "", 1), 400},
		{"null objective", strings.Replace(valid, `"  New objective  "`, `null`, 1), 400},
		{"blank objective", strings.Replace(valid, `"  New objective  "`, `" "`, 1), 400},
		{"long objective", strings.Replace(valid, "  New objective  ", strings.Repeat("界", 4001), 1), 400},
		{"invalid UTF-8", strings.Replace(valid, "New objective", string([]byte{0xff}), 1), 400},
		{"bad budget", strings.TrimSuffix(valid, "}") + `,"tokenBudget":0}`, 400},
		{"fraction budget", strings.TrimSuffix(valid, "}") + `,"tokenBudget":1.5}`, 400},
		{"duplicate null", strings.TrimSuffix(valid, "}") + `,"expectedGoal":null}`, 400},
		{"case folded", strings.Replace(valid, "expectedThreadId", "ExpectedThreadId", 1), 400},
		{"routing field", strings.TrimSuffix(valid, "}") + `,"threadId":"trusted"}`, 400},
		{"socket field", strings.TrimSuffix(valid, "}") + `,"socket":"/private/socket"}`, 400},
		{"origin field", strings.TrimSuffix(valid, "}") + `,"origin":"user"}`, 400},
		{"status field", strings.TrimSuffix(valid, "}") + `,"status":"active"}`, 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := &goalFixtureProvider{snapshot: backend.GoalSnapshot{ThreadID: "trusted"}}
			w := goalRequest(goalFixtureHandler(t, p, Capabilities{GoalWrite: true}, true), "POST", "goal", test.body)
			if w.Code != test.status || (p.writes == 1) != (test.status == 200) {
				t.Fatal(w.Code, w.Body.String(), p.writes)
			}
			if test.status == 200 {
				if p.mutation.ExpectedGoal != nil || p.mutation.ExpectedThreadID != "trusted" || p.mutation.Objective == nil || *p.mutation.Objective != "New objective" {
					t.Fatal(p.mutation)
				}
				wire, err := json.Marshal(p.mutation)
				roundTrip, ok := decodeGoalMutation(wire)
				if err != nil || !ok || roundTrip.Action != backend.GoalCreate || roundTrip.ExpectedThreadID != "trusted" || roundTrip.TokenBudget.Present != p.mutation.TokenBudget.Present {
					t.Fatal(string(wire), err, roundTrip, ok)
				}
			}
		})
	}
	for _, action := range []string{"edit", "pause", "resume", "clear"} {
		t.Run(action+" rejects create fields and null", func(t *testing.T) {
			body := `{"action":"` + action + `","expectedGoal":` + string(g)
			if action == "edit" {
				body += `,"objective":"Updated"`
			}
			for _, invalid := range []string{body + `,"expectedThreadId":"trusted"}`, body + `,"expectedThreadId":""}`, strings.Replace(body+`}`, string(g), "null", 1)} {
				p := &goalFixtureProvider{snapshot: backend.GoalSnapshot{ThreadID: "trusted"}}
				w := goalRequest(goalFixtureHandler(t, p, Capabilities{GoalWrite: true}, true), "POST", "goal", invalid)
				if w.Code != 400 || p.writes != 0 {
					t.Fatal(invalid, w.Code, p.writes)
				}
			}
		})
	}
}

func TestGoalCreateHTTPNativeAdmission(t *testing.T) {
	body := `{"action":"create","expectedGoal":null,"expectedThreadId":"trusted","objective":"New objective"}`
	for _, kind := range []string{"default", "null budget", "positive budget", "existing", "complete", "busy", "unknown idle", "missing idle reader", "disabled", "read failure", "malformed goal", "changed identity", "unauthorized", "foreign origin", "unknown write"} {
		t.Run(kind, func(t *testing.T) {
			budget := int64(100)
			p := &scopedGoalFixture{absent: true, current: codex.Goal{ThreadID: "trusted", Objective: "New objective", Status: codex.GoalActive, TokenBudget: &budget, CreatedAt: 7, UpdatedAt: 8}}
			var turns GoalTurnReader = p
			payload, origin, thread := body, "https://example.test", "trusted"
			grant, status, code := true, 200, ""
			switch kind {
			case "null budget":
				payload = strings.TrimSuffix(body, "}") + `,"tokenBudget":null}`
			case "positive budget":
				payload = strings.TrimSuffix(body, "}") + `,"tokenBudget":32}`
				budget = 32
			case "existing", "complete", "malformed goal":
				p.absent = false
				if kind == "complete" {
					p.current.Status = codex.GoalComplete
				} else if kind == "malformed goal" {
					p.current.ThreadID = "other"
				}
				status, code = 409, "goal_conflict"
			case "busy":
				p.busy = true
				status, code = 409, "goal_busy"
			case "unknown idle":
				p.turnErr = errors.New("idle observation failed")
				status, code = 503, "goal_unavailable"
			case "missing idle reader":
				turns = nil
				status, code = 503, "goal_unavailable"
			case "disabled":
				p.readErr = codex.ErrGoalsDisabled
				status, code = 503, "goal_disabled"
			case "read failure":
				p.readErr = errors.New("native read failed")
				status, code = 503, "goal_unavailable"
			case "changed identity":
				thread = "replacement"
				status = 400
			case "unauthorized":
				grant, status = false, 403
			case "foreign origin":
				origin, status = "https://foreign.test", 403
			case "unknown write":
				p.setErr = codex.ErrGoalOutcomeUnknown
				status, code = 503, "goal_outcome_unknown"
			}
			ops := CodexGoalOperations(p, p, nil, turns)
			h, err := NewHandler(Options{AllowedOrigins: []string{"https://example.test"}, Logger: log.New(&bytes.Buffer{}, "", 0), Resolver: ResolverFunc(func(context.Context, ResolveRequest) (Target, error) {
				return Target{Client: &fakeClient{}, ThreadID: thread, Directory: "/workspace", Capabilities: Capabilities{GoalWrite: grant}, MutationLock: NewMutationLock(), GoalRead: ops.GoalRead, GoalWrite: ops.GoalWrite}, nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", "/codex/conversations/opaque/goal", strings.NewReader(payload))
			r.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			writes := 0
			if status == 200 || kind == "unknown write" {
				writes = 1
			}
			if w.Code != status || p.calls != writes || (code != "" && !strings.Contains(w.Body.String(), `"code":"`+code+`"`)) {
				t.Fatal(w.Code, w.Body.String(), p.calls)
			}
			for _, actual := range p.threads {
				if actual != "trusted" {
					t.Fatal("browser guard selected native routing", p.threads)
				}
			}
			if writes == 1 {
				if len(p.threads) != 3 || p.set.Origin != codex.GoalOriginUser || p.set.Status == nil || *p.set.Status != codex.GoalActive || p.set.Objective == nil || *p.set.Objective != "New objective" || p.set.TokenBudget.Present != (kind == "null budget" || kind == "positive budget") {
					t.Fatal(p.threads, p.set)
				}
				if kind == "positive budget" && (p.set.TokenBudget.Value == nil || *p.set.TokenBudget.Value != 32) || kind != "positive budget" && p.set.TokenBudget.Value != nil {
					t.Fatal(p.set.TokenBudget)
				}
			}
			if status == 200 {
				var snapshot backend.GoalSnapshot
				if json.Unmarshal(w.Body.Bytes(), &snapshot) != nil || snapshot.ThreadID != "trusted" || snapshot.Goal == nil || !backend.SameGoalIntent(snapshot.Goal, projectGoal(&p.current)) || snapshot.Goal.CreatedAt != 7 || snapshot.Goal.UpdatedAt != 8 {
					t.Fatal("native result was not preserved", w.Body.String())
				}
			}
		})
	}
	t.Run("adapter independently checks thread guard", func(t *testing.T) {
		p := &scopedGoalFixture{absent: true}
		ops := CodexGoalOperations(p, p, nil, p)
		m, ok := decodeGoalMutation([]byte(body))
		if !ok {
			t.Fatal("invalid fixture")
		}
		for _, expected := range []string{"other", ""} {
			m.ExpectedThreadID = expected
			if _, err := ops.GoalWrite.MutateGoal(context.Background(), backend.Identity{ConversationID: "trusted"}, m); !errors.Is(err, backend.ErrGoalConflict) || p.calls != 0 || len(p.threads) != 0 {
				t.Fatal(err, p.calls, p.threads)
			}
		}
	})
}

func TestScopedNativeGoalStatusActionsRemainUnchanged(t *testing.T) {
	for _, action := range []backend.GoalAction{backend.GoalPause, backend.GoalResume, backend.GoalClear} {
		t.Run(string(action), func(t *testing.T) {
			g := goalFixture()
			p := &scopedGoalFixture{current: codex.Goal{ThreadID: g.ThreadID, Objective: g.Objective, Status: codex.GoalActive, CreatedAt: 1, UpdatedAt: 2}}
			ops := CodexGoalOperations(p, p, nil, p)
			if _, err := ops.GoalWrite.MutateGoal(context.Background(), backend.Identity{ConversationID: "trusted"}, backend.GoalMutation{Action: action, ExpectedGoal: &g}); err != nil || p.calls != 1 {
				t.Fatal(err, p.calls)
			}
			if action != backend.GoalClear {
				status := codex.GoalPaused
				if action == backend.GoalResume {
					status = codex.GoalActive
				}
				if p.set.Origin != codex.GoalOriginUser || p.set.Status == nil || *p.set.Status != status || p.set.Objective != nil || p.set.TokenBudget.Present {
					t.Fatal(p.set)
				}
			}
		})
	}
}
