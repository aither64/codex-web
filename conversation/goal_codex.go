package conversation

import (
	"context"
	"errors"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation/backend"
)

// Optional interfaces preserve Client source compatibility and only observe
// support exposed by the resolved scoped client, never its underlying globals.
type GoalReader interface {
	GetGoal(context.Context, string) (*codex.Goal, error)
}
type GoalWriter interface {
	SetGoal(context.Context, string, codex.GoalSetParams) (codex.Goal, error)
	ClearGoal(context.Context, string, codex.GoalMutationOrigin) (bool, error)
}
type GoalStopper interface {
	StopGoal(context.Context, string) (codex.GoalStopResult, error)
}
type GoalTurnReader interface {
	ActiveTurnID(context.Context, string) (string, error)
}

// CodexGoalOperations adapts only the supplied scoped native providers. The
// application retains Verify, current identity/admission and its mutation lock.
// A nil optional provider remains unsupported; no global client is consulted.
func CodexGoalOperations(reader GoalReader, writer GoalWriter, stopper GoalStopper, turns GoalTurnReader) backend.Operations {
	adapter := &codexGoalAdapter{reader: reader, writer: writer, stopper: stopper, turns: turns}
	var result backend.Operations
	if reader != nil {
		result.GoalRead = adapter
	}
	if reader != nil && writer != nil {
		result.GoalWrite = adapter
	}
	if stopper != nil {
		result.Stop = adapter
	}
	return result
}

type codexGoalAdapter struct {
	reader  GoalReader
	writer  GoalWriter
	stopper GoalStopper
	turns   GoalTurnReader
}

func projectGoal(g *codex.Goal) *backend.Goal {
	if g == nil {
		return nil
	}
	return &backend.Goal{ThreadID: g.ThreadID, Objective: g.Objective, Status: backend.GoalStatus(g.Status), TokenBudget: g.TokenBudget, TokensUsed: g.TokensUsed, TimeUsedSeconds: g.TimeUsedSeconds, CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt}
}
func projectGoalError(err error) error {
	switch {
	case errors.Is(err, codex.ErrGoalsDisabled):
		return errors.Join(backend.ErrGoalDisabled, err)
	case errors.Is(err, codex.ErrGoalOutcomeUnknown):
		return errors.Join(backend.ErrGoalOutcomeUnknown, err)
	}
	return err
}
func (adapter *codexGoalAdapter) ReadGoal(ctx context.Context, id backend.Identity) (backend.GoalSnapshot, error) {
	goal, err := adapter.reader.GetGoal(ctx, id.ConversationID)
	return backend.GoalSnapshot{ThreadID: id.ConversationID, Goal: projectGoal(goal)}, projectGoalError(err)
}
func (adapter *codexGoalAdapter) MutateGoal(ctx context.Context, id backend.Identity, m backend.GoalMutation) (backend.GoalSnapshot, error) {
	if m.Action == backend.GoalCreate && (m.ExpectedThreadID == "" || m.ExpectedThreadID != id.ConversationID || m.ExpectedGoal != nil) {
		return backend.GoalSnapshot{}, backend.ErrGoalConflict
	}
	current, err := adapter.ReadGoal(ctx, id)
	if err != nil {
		return current, err
	}
	if m.Action == backend.GoalCreate {
		if current.Goal != nil {
			return current, backend.ErrGoalConflict
		}
	} else if current.Goal == nil || !backend.SameGoalIntent(current.Goal, m.ExpectedGoal) {
		return current, backend.ErrGoalConflict
	}
	writer := adapter.writer
	params := codex.GoalSetParams{Origin: codex.GoalOriginUser}
	switch m.Action {
	case backend.GoalCreate, backend.GoalEdit:
		reader := adapter.turns
		if reader == nil {
			return current, backend.ErrGoalUnavailable
		}
		turn, e := reader.ActiveTurnID(ctx, id.ConversationID)
		if e != nil {
			return current, e
		}
		if turn != "" {
			return current, backend.ErrGoalEditBusy
		}
		params.Objective = m.Objective
		params.TokenBudget = codex.GoalBudgetUpdate{Present: m.TokenBudget.Present, Value: m.TokenBudget.Value}
		if m.Action == backend.GoalCreate {
			status := codex.GoalActive
			params.Status = &status
		}
	case backend.GoalPause:
		status := codex.GoalPaused
		params.Status = &status
	case backend.GoalResume:
		status := codex.GoalActive
		params.Status = &status
	case backend.GoalClear:
		if _, e := writer.ClearGoal(ctx, id.ConversationID, codex.GoalOriginUser); e != nil {
			return current, projectGoalError(e)
		}
		return adapter.ReadGoal(ctx, id)
	default:
		return current, backend.ErrGoalUnsupported
	}
	goal, err := writer.SetGoal(ctx, id.ConversationID, params)
	if err != nil {
		return current, projectGoalError(err)
	}
	return backend.GoalSnapshot{ThreadID: id.ConversationID, Goal: projectGoal(&goal)}, nil
}
func (adapter *codexGoalAdapter) Stop(ctx context.Context, id backend.Identity) (backend.StopResult, error) {
	r, err := adapter.stopper.StopGoal(ctx, id.ConversationID)
	return backend.StopResult{GoalPaused: r.GoalPaused, Interrupted: r.Interrupted, Idle: r.Idle, Goal: projectGoal(r.Goal), PauseError: r.PauseError, InterruptError: r.InterruptError, ReconcileError: r.ReconcileError}, err
}
