package backend

import (
	"context"
	"encoding/json"
	"errors"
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

func (g Goal) Valid(thread string) bool {
	switch g.Status {
	case GoalActive, GoalPaused, GoalBlocked, GoalUsageLimited, GoalBudgetLimited, GoalComplete:
	default:
		return false
	}
	return g.ThreadID == thread && thread != "" && utf8.ValidString(g.Objective) && strings.TrimSpace(g.Objective) != "" && utf8.RuneCountInString(g.Objective) <= 4000 && g.TokensUsed >= 0 && g.TimeUsedSeconds >= 0 && g.CreatedAt >= 0 && g.UpdatedAt >= g.CreatedAt && (g.TokenBudget == nil || *g.TokenBudget > 0)
}

// SameGoalIntent is a draft conflict check, not CAS. Accounting progress and
// second-resolution updatedAt are deliberately not treated as revisions.
func SameGoalIntent(a, b *Goal) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ThreadID == b.ThreadID && a.CreatedAt == b.CreatedAt && a.Objective == b.Objective && a.Status == b.Status && ((a.TokenBudget == nil && b.TokenBudget == nil) || (a.TokenBudget != nil && b.TokenBudget != nil && *a.TokenBudget == *b.TokenBudget))
}

type GoalSnapshot struct {
	ThreadID string `json:"threadId"`
	Goal     *Goal  `json:"goal"`
}
type GoalBudgetUpdate struct {
	Present bool
	Value   *int64
}

func (u *GoalBudgetUpdate) UnmarshalJSON(data []byte) error {
	u.Present = true
	return json.Unmarshal(data, &u.Value)
}
func (u GoalBudgetUpdate) MarshalJSON() ([]byte, error) { return json.Marshal(u.Value) }

type GoalAction string

const (
	GoalCreate GoalAction = "create"
	GoalEdit   GoalAction = "edit"
	GoalPause  GoalAction = "pause"
	GoalResume GoalAction = "resume"
	GoalClear  GoalAction = "clear"
)

type GoalMutation struct {
	Action           GoalAction       `json:"action"`
	ExpectedGoal     *Goal            `json:"expectedGoal"`
	ExpectedThreadID string           `json:"expectedThreadId,omitempty"` // Create comparison guard, never a routing selector.
	Objective        *string          `json:"objective,omitempty"`
	TokenBudget      GoalBudgetUpdate `json:"-"`
}

func (m GoalMutation) MarshalJSON() ([]byte, error) {
	wire := map[string]any{"action": m.Action, "expectedGoal": m.ExpectedGoal}
	if m.ExpectedThreadID != "" {
		wire["expectedThreadId"] = m.ExpectedThreadID
	}
	if m.Objective != nil {
		wire["objective"] = m.Objective
	}
	if m.TokenBudget.Present {
		wire["tokenBudget"] = m.TokenBudget.Value
	}
	return json.Marshal(wire)
}

type GoalReader interface {
	ReadGoal(context.Context, Identity) (GoalSnapshot, error)
}
type GoalWriter interface {
	MutateGoal(context.Context, Identity, GoalMutation) (GoalSnapshot, error)
}
type Stopper interface {
	Stop(context.Context, Identity) (StopResult, error)
}
type StopResult struct {
	GoalPaused     bool   `json:"goalPaused"`
	Interrupted    bool   `json:"interrupted"`
	Idle           bool   `json:"idle"`
	Goal           *Goal  `json:"goal,omitempty"`
	PauseError     string `json:"pauseError,omitempty"`
	InterruptError string `json:"interruptError,omitempty"`
	ReconcileError string `json:"reconcileError,omitempty"`
}

func (r StopResult) Complete() bool {
	return r.GoalPaused && (r.Interrupted || r.Idle) && r.PauseError == "" && r.InterruptError == "" && r.ReconcileError == ""
}

var (
	ErrGoalConflict       = errors.New("goal changed; reload the draft")
	ErrGoalUnsupported    = errors.New("goal operation is unsupported")
	ErrGoalDisabled       = errors.New("goals are disabled")
	ErrGoalUnavailable    = errors.New("goal service is unavailable")
	ErrGoalOutcomeUnknown = errors.New("goal mutation outcome is unknown")
	ErrGoalEditBusy       = errors.New("goal editing requires an idle thread")
)
