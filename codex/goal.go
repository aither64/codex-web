package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

type GoalStatus string

const (
	GoalActive        GoalStatus = "active"
	GoalPaused        GoalStatus = "paused"
	GoalBlocked       GoalStatus = "blocked"
	GoalUsageLimited  GoalStatus = "usageLimited"
	GoalBudgetLimited GoalStatus = "budgetLimited"
	GoalComplete      GoalStatus = "complete"
)

func (s GoalStatus) Valid() bool {
	switch s {
	case GoalActive, GoalPaused, GoalBlocked, GoalUsageLimited, GoalBudgetLimited, GoalComplete:
		return true
	}
	return false
}

type Goal struct {
	ThreadID        string     `json:"threadId"`
	Objective       string     `json:"objective"`
	Status          GoalStatus `json:"status"`
	TokenBudget     *int64     `json:"tokenBudget"`
	TokensUsed      int64      `json:"tokensUsed"`
	TimeUsedSeconds int64      `json:"timeUsedSeconds"`
	CreatedAt       int64      `json:"createdAt"`
	UpdatedAt       int64      `json:"updatedAt"`
}

// GoalBudgetUpdate preserves omitted (Keep), explicit null (native configured
// default or unlimited) and positive integer. No client-side budget is invented.
type GoalBudgetUpdate struct {
	Present bool
	Value   *int64
}

func (u *GoalBudgetUpdate) UnmarshalJSON(data []byte) error {
	u.Present = true
	return json.Unmarshal(data, &u.Value)
}
func (u GoalBudgetUpdate) MarshalJSON() ([]byte, error) { return json.Marshal(u.Value) }

type GoalMutationOrigin string

const (
	GoalOriginUser      GoalMutationOrigin = "user"
	GoalOriginAutomatic GoalMutationOrigin = "automatic"
)

type GoalSetParams struct {
	Objective   *string
	Status      *GoalStatus
	TokenBudget GoalBudgetUpdate
	Origin      GoalMutationOrigin
}

var ErrNoActiveTurn = errors.New("thread has no active turn")

var ErrGoalsDisabled = errors.New("native goals are disabled")
var ErrGoalOutcomeUnknown = errors.New("goal mutation outcome is unknown; read current state before reconciling")

func ValidateGoalObjective(value string) error {
	if !utf8.ValidString(value) || strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > 4000 {
		return errors.New("goal objective must contain 1..4000 Unicode scalar values")
	}
	return nil
}
func (g Goal) Validate(threadID string) error {
	if g.ThreadID != threadID || threadID == "" || !g.Status.Valid() || g.TokensUsed < 0 || g.TimeUsedSeconds < 0 || g.CreatedAt < 0 || g.UpdatedAt < g.CreatedAt || (g.TokenBudget != nil && *g.TokenBudget <= 0) {
		return errors.New("native goal has invalid identity, status or accounting")
	}
	return ValidateGoalObjective(g.Objective)
}
func decodeGoal(raw json.RawMessage, threadID string) (*Goal, error) {
	if len(raw) == 0 {
		return nil, errors.New("native goal response omitted goal")
	}
	if string(raw) == "null" {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	for _, key := range []string{"threadId", "objective", "status", "tokensUsed", "timeUsedSeconds", "createdAt", "updatedAt"} {
		if len(fields[key]) == 0 || string(fields[key]) == "null" {
			return nil, fmt.Errorf("native goal omitted %s", key)
		}
	}
	var goal Goal
	if err := json.Unmarshal(raw, &goal); err != nil {
		return nil, err
	}
	return &goal, goal.Validate(threadID)
}
func goalReadError(err error) error {
	var rpc *rpcCallError
	if errors.As(err, &rpc) && rpc.code == -32600 && rpc.message == "goals feature is disabled" {
		return errors.Join(ErrGoalsDisabled, err)
	}
	return err
}
func goalWriteError(err error) error {
	if err == nil {
		return nil
	}
	var rpc *rpcCallError
	if errors.As(err, &rpc) {
		return goalReadError(err)
	}
	return errors.Join(ErrGoalOutcomeUnknown, err)
}

// GetGoal is passive: it never loads, resumes or activates the thread.
func (c *Client) GetGoal(ctx context.Context, threadID string) (*Goal, error) {
	if threadID == "" {
		return nil, errors.New("goal thread is required")
	}
	var response struct {
		Goal json.RawMessage `json:"goal"`
	}
	if err := c.Request(ctx, "thread/goal/get", map[string]any{"threadId": threadID}, &response); err != nil {
		return nil, goalReadError(err)
	}
	return decodeGoal(response.Goal, threadID)
}

// SetGoal may release native continuation when active. The caller owns current
// execution authorization and provenance. This operation has no replay receipt.
func (c *Client) SetGoal(ctx context.Context, threadID string, params GoalSetParams) (Goal, error) {
	if threadID == "" || (params.Origin != GoalOriginUser && params.Origin != GoalOriginAutomatic) {
		return Goal{}, errors.New("goal thread and mutation origin are required")
	}
	wire := map[string]any{"threadId": threadID, "origin": params.Origin}
	if params.Objective != nil {
		objective := strings.TrimSpace(*params.Objective)
		if err := ValidateGoalObjective(objective); err != nil {
			return Goal{}, err
		}
		wire["objective"] = objective
	}
	if params.Status != nil {
		if !params.Status.Valid() {
			return Goal{}, errors.New("invalid goal status")
		}
		wire["status"] = *params.Status
	}
	if params.TokenBudget.Present {
		if params.TokenBudget.Value != nil && *params.TokenBudget.Value <= 0 {
			return Goal{}, errors.New("goal budget must be positive")
		}
		wire["tokenBudget"] = params.TokenBudget.Value
	}
	var response struct {
		Goal json.RawMessage `json:"goal"`
	}
	if err := c.Request(ctx, "thread/goal/set", wire, &response); err != nil {
		return Goal{}, goalWriteError(err)
	}
	goal, err := decodeGoal(response.Goal, threadID)
	if err != nil || goal == nil {
		return Goal{}, errors.Join(ErrGoalOutcomeUnknown, errors.New("invalid goal mutation response"), err)
	}
	return *goal, nil
}
func (c *Client) ClearGoal(ctx context.Context, threadID string, origin GoalMutationOrigin) (bool, error) {
	if threadID == "" || (origin != GoalOriginUser && origin != GoalOriginAutomatic) {
		return false, errors.New("goal thread and mutation origin are required")
	}
	var response struct {
		Cleared *bool `json:"cleared"`
	}
	if err := c.Request(ctx, "thread/goal/clear", map[string]any{"threadId": threadID, "origin": origin}, &response); err != nil {
		return false, goalWriteError(err)
	}
	if response.Cleared == nil {
		return false, ErrGoalOutcomeUnknown
	}
	return *response.Cleared, nil
}

// GoalNotification validates the two native event shapes without retaining a
// second state cache. Existing subscriptions already forward their invalidation.
type GoalNotification struct {
	ThreadID string
	TurnID   string
	Goal     *Goal
	Cleared  bool
}

func DecodeGoalNotification(method string, params json.RawMessage) (GoalNotification, error) {
	var wire struct {
		ThreadID string          `json:"threadId"`
		TurnID   string          `json:"turnId"`
		Goal     json.RawMessage `json:"goal"`
	}
	if err := json.Unmarshal(params, &wire); err != nil || wire.ThreadID == "" {
		return GoalNotification{}, errors.New("invalid goal notification identity")
	}
	result := GoalNotification{ThreadID: wire.ThreadID, TurnID: wire.TurnID}
	switch method {
	case "thread/goal/cleared":
		result.Cleared = true
	case "thread/goal/updated":
		goal, err := decodeGoal(wire.Goal, wire.ThreadID)
		if err != nil || goal == nil {
			return GoalNotification{}, errors.New("invalid goal update notification")
		}
		result.Goal = goal
	default:
		return GoalNotification{}, errors.New("not a goal notification")
	}
	return result, nil
}

// GoalStopResult describes each step; a transport error is never a successful
// stop. GoalPaused also covers an absent goal or a native non-active limit state.
type GoalStopResult struct {
	GoalPaused     bool   `json:"goalPaused"`
	Interrupted    bool   `json:"interrupted"`
	Idle           bool   `json:"idle"`
	Goal           *Goal  `json:"goal"`
	PauseError     string `json:"pauseError,omitempty"`
	InterruptError string `json:"interruptError,omitempty"`
	ReconcileError string `json:"reconcileError,omitempty"`
}

func (r GoalStopResult) Complete() bool {
	return r.GoalPaused && (r.Interrupted || r.Idle) && r.PauseError == "" && r.InterruptError == "" && r.ReconcileError == ""
}

// StopGoal composes pause-before-interrupt. It does not change raw Interrupt's
// literal native behavior. The caller must serialize its own turn admission.
func (c *Client) StopGoal(ctx context.Context, threadID string) (GoalStopResult, error) {
	return c.StopGoalWithInterrupt(ctx, threadID, c.Interrupt)
}

// StopGoalWithInterrupt retains application-owned cancellation/suppression before
// ordinary interruption. The callback also runs when idle, so pending retries
// can be cancelled. Return ErrNoActiveTurn to positively identify that case.
func (c *Client) StopGoalWithInterrupt(ctx context.Context, threadID string, interrupt func(context.Context, string) error) (GoalStopResult, error) {
	if interrupt == nil {
		return GoalStopResult{}, errors.New("ordinary interrupt callback is required")
	}
	var result GoalStopResult
	goal, err := c.GetGoal(ctx, threadID)
	disabled := errors.Is(err, ErrGoalsDisabled)
	if err != nil && !disabled {
		result.PauseError = err.Error()
	} else if goal == nil || goal.Status != GoalActive {
		result.GoalPaused = true
	} else {
		paused := GoalPaused
		updated, e := c.SetGoal(ctx, threadID, GoalSetParams{Status: &paused, Origin: GoalOriginUser})
		if e != nil {
			result.PauseError = e.Error()
		} else {
			result.Goal = &updated
			result.GoalPaused = updated.Status != GoalActive
		}
	}
	// Even when pause is uncertain, make the ordinary interrupt best effort and
	// retain the unresolved continuation risk in the result.
	e := interrupt(ctx, threadID)
	if errors.Is(e, ErrNoActiveTurn) {
		result.Idle = true
	} else if e != nil {
		result.InterruptError = e.Error()
	} else {
		result.Interrupted = true
	}
	if !disabled {
		fresh, e := c.GetGoal(ctx, threadID)
		if e != nil {
			result.ReconcileError = e.Error()
		} else {
			result.Goal = fresh
			result.GoalPaused = fresh == nil || fresh.Status != GoalActive
		}
	}
	if !result.Complete() {
		return result, errors.New("stop is incomplete; inspect goal and current turn")
	}
	return result, nil
}
