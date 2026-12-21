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

// GoalDirectoryScope is an adapter-owned observation of one goal directory.
// Consumers carry it unchanged between page and field reads. It is not a
// browser identity, native revision or authorization grant.
type GoalDirectoryScope string

// GoalDirectoryContinuation is an adapter-owned continuation bound to the
// trusted Identity and GoalDirectoryScope that produced it. The empty value
// requests a new first page.
type GoalDirectoryContinuation string

type GoalDirectoryStatus string

const (
	GoalDirectoryActive        GoalDirectoryStatus = "active"
	GoalDirectoryPaused        GoalDirectoryStatus = "paused"
	GoalDirectoryBlocked       GoalDirectoryStatus = "blocked"
	GoalDirectoryUsageLimited  GoalDirectoryStatus = "usage_limited"
	GoalDirectoryBudgetLimited GoalDirectoryStatus = "budget_limited"
	GoalDirectoryCompleted     GoalDirectoryStatus = "completed"
	GoalDirectoryCancelled     GoalDirectoryStatus = "cancelled"
	GoalDirectoryReplaced      GoalDirectoryStatus = "replaced"
)

// GoalDirectoryEntry is the bounded lifecycle projection for one goal.
// Literal wording requires a separate field read.
type GoalDirectoryEntry struct {
	ID         string
	Status     GoalDirectoryStatus
	Revision   int64
	Locked     bool
	Turns      int64
	Parent     *string
	ReplacedBy *string
	Accounting *GoalDirectoryAccounting
}

// GoalDirectoryAccounting is an optional accounting projection. A nil
// projection means the budget is unknown. A nil TokenBudget in a supplied
// projection means unlimited. Nil usage or active time means unknown.
type GoalDirectoryAccounting struct {
	TokenBudget *int64
	TokensUsed  *int64
	ActiveMS    *int64
}

func (a *GoalDirectoryAccounting) valid() bool {
	return a == nil || (a.TokenBudget == nil || *a.TokenBudget > 0) &&
		(a.TokensUsed == nil || *a.TokensUsed >= 0) && (a.ActiveMS == nil || *a.ActiveMS >= 0)
}

// Valid checks the closed shared projection. Revision is a wording counter;
// directory lifecycle freshness belongs to GoalDirectoryScope.
func (entry GoalDirectoryEntry) Valid() bool {
	if !validGoalDirectoryID(entry.ID) || entry.Revision <= 0 || entry.Turns < 0 {
		return false
	}
	switch entry.Status {
	case GoalDirectoryActive, GoalDirectoryPaused, GoalDirectoryBlocked,
		GoalDirectoryCompleted, GoalDirectoryCancelled, GoalDirectoryReplaced,
		GoalDirectoryUsageLimited, GoalDirectoryBudgetLimited:
	default:
		return false
	}
	return (entry.Parent == nil || validGoalDirectoryID(*entry.Parent)) &&
		(entry.ReplacedBy == nil || validGoalDirectoryID(*entry.ReplacedBy)) && entry.Accounting.valid()
}

func validGoalDirectoryID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := range id {
		if (id[i] < '0' || id[i] > '9') && (id[i] < 'a' || id[i] > 'f') {
			return false
		}
	}
	return true
}

// GoalDirectoryPage contains at most 64 entries in adapter-defined stable
// order. Goals is non-nil on success, including a proved empty first page. A
// non-nil Next is valid only on a full page and must be followed unchanged.
type GoalDirectoryPage struct {
	Scope GoalDirectoryScope
	Goals []GoalDirectoryEntry
	Next  *GoalDirectoryContinuation
}

func (page GoalDirectoryPage) Valid() bool {
	if page.Scope == "" || page.Goals == nil || len(page.Goals) > 64 ||
		(page.Next != nil && (*page.Next == "" || len(page.Goals) != 64)) {
		return false
	}
	seen := make(map[string]struct{}, len(page.Goals))
	for _, entry := range page.Goals {
		if !entry.Valid() {
			return false
		}
		if _, ok := seen[entry.ID]; ok {
			return false
		}
		seen[entry.ID] = struct{}{}
	}
	return true
}

// AutomaticObjectiveID picks one row only from a complete, validated page.
func (page GoalDirectoryPage) AutomaticObjectiveID() string {
	if page.Next != nil {
		return ""
	}
	var active, unfinished string
	var activeCount, unfinishedCount int
	for _, row := range page.Goals {
		switch row.Status {
		case GoalDirectoryCompleted, GoalDirectoryCancelled, GoalDirectoryReplaced:
			continue
		case GoalDirectoryActive:
			active, activeCount = row.ID, activeCount+1
		}
		unfinished, unfinishedCount = row.ID, unfinishedCount+1
	}
	switch {
	case activeCount == 1:
		return active
	case unfinishedCount == 1:
		return unfinished
	case len(page.Goals) == 1:
		return page.Goals[0].ID
	default:
		return ""
	}
}

type GoalDirectoryField string

const (
	GoalDirectoryObjective GoalDirectoryField = "objective"
	GoalDirectoryBlocker   GoalDirectoryField = "blocker"
	GoalDirectoryWaitFor   GoalDirectoryField = "wait_for"
)

// GoalDirectoryFieldSelection identifies one literal on the admitted page.
type GoalDirectoryFieldSelection struct {
	ID    string
	Field GoalDirectoryField
}

// AutomaticDetailsSelection returns the literal fields of a complete,
// validated first page in field order and then page order.
func (page GoalDirectoryPage) AutomaticDetailsSelection() []GoalDirectoryFieldSelection {
	if page.Next != nil {
		return nil
	}
	var blocked [2]string
	count := 0
	for _, row := range page.Goals {
		switch row.Status {
		case GoalDirectoryCompleted, GoalDirectoryCancelled, GoalDirectoryReplaced:
			continue
		case GoalDirectoryBlocked:
			if count < len(blocked) {
				blocked[count] = row.ID
			}
		}
		count++
	}
	if count == len(blocked) && blocked[0] != "" && blocked[1] != "" {
		fields := make([]GoalDirectoryFieldSelection, 0, 6)
		for _, field := range []GoalDirectoryField{GoalDirectoryObjective, GoalDirectoryBlocker, GoalDirectoryWaitFor} {
			for _, id := range blocked {
				fields = append(fields, GoalDirectoryFieldSelection{ID: id, Field: field})
			}
		}
		return fields
	}
	if id := page.AutomaticObjectiveID(); id != "" {
		return []GoalDirectoryFieldSelection{{ID: id, Field: GoalDirectoryObjective}}
	}
	return nil
}

// Valid accepts literal UTF-8 field bytes without trimming. Objective is
// required and limited to 1 MiB. Blocker and wait are nullable and limited to
// 64 KiB when present.
func (field GoalDirectoryField) Valid(value *string) bool {
	limit := 64 << 10
	switch field {
	case GoalDirectoryObjective:
		limit = 1 << 20
		if value == nil {
			return false
		}
	case GoalDirectoryBlocker, GoalDirectoryWaitFor:
		if value == nil {
			return true
		}
	default:
		return false
	}
	return len(*value) > 0 && len(*value) <= limit && utf8.ValidString(*value) &&
		!strings.ContainsRune(*value, 0)
}

// GoalDirectoryReader is an independently optional multi-goal observation.
// Every call receives the freshly trusted Identity. An empty continuation
// starts a new observation; later continuations and field reads must stay bound
// to the original identity, generation and scope. Implementations translate
// backend failures to the goal sentinels below and never fan fields out while
// reading a page.
type GoalDirectoryReader interface {
	ReadGoalPage(context.Context, Identity, GoalDirectoryContinuation) (GoalDirectoryPage, error)
	ReadGoalField(context.Context, Identity, GoalDirectoryScope, string, GoalDirectoryField) (*string, error)
}

// GoalDirectorySelectedObjective comes from independently admitted field
// evidence on the same observation as the first accounting page.
type GoalDirectorySelectedObjective struct {
	Scope GoalDirectoryScope
	ID    string
	Value *string
}

// GoalDirectoryObjectiveReader is the opt-in first-page operation. It returns
// no objective for an incomplete or ambiguous page and no unproved field.
type GoalDirectoryObjectiveReader interface {
	ReadGoalPageWithObjective(context.Context, Identity) (GoalDirectoryPage, *GoalDirectorySelectedObjective, error)
}

// GoalDirectoryFieldValue is one admitted field on the returned page.
type GoalDirectoryFieldValue struct {
	Scope GoalDirectoryScope
	GoalDirectoryFieldSelection
	Value *string
}

// GoalDirectoryDetailsReader returns the complete selected field set on
// the same admitted accounting page. A partial set is never a success.
type GoalDirectoryDetailsReader interface {
	ReadGoalPageWithDetails(context.Context, Identity) (GoalDirectoryPage, []GoalDirectoryFieldValue, error)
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

// GoalDirectoryMutation addresses a row in the original opaque observation.
// ID is empty only for Create. TokenBudget retains the singleton's omitted,
// null and explicit positive value semantics.
type GoalDirectoryMutation struct {
	Scope       GoalDirectoryScope
	ID          string
	Action      GoalAction
	Objective   *string
	TokenBudget GoalBudgetUpdate
}

// GoalDirectoryMutationResult identifies the applied goal and its resulting
// observation. An exact no-op may retain the same scope.
type GoalDirectoryMutationResult struct {
	ID    string
	Scope GoalDirectoryScope
}

// GoalDirectoryWriter is independent of the directory reader and singleton
// writer. The adapter must bind Scope to the exact trusted Identity and the
// current goal set atomically with the effect. It owns live action admission,
// complete wording checks for edits and receipt handling for uncertain effects.
// The caller makes no automatic retry.
type GoalDirectoryWriter interface {
	MutateGoalDirectory(context.Context, Identity, GoalDirectoryMutation) (GoalDirectoryMutationResult, error)
}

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
	ErrGoalStale          = errors.New("goal directory changed; restart the read")
	ErrGoalFieldDenied    = errors.New("access to this goal field is denied")
	ErrGoalMissing        = errors.New("goal is missing from the current directory")
	ErrGoalUnsupported    = errors.New("goal operation is unsupported")
	ErrGoalDisabled       = errors.New("goals are disabled")
	ErrGoalUnavailable    = errors.New("goal service is unavailable")
	ErrGoalOutcomeUnknown = errors.New("goal mutation outcome is unknown")
	ErrGoalEditBusy       = errors.New("goal editing requires an idle thread")
)
