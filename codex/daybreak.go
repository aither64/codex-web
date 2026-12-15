package codex

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

type ModelAccessPrograms struct {
	Cyber                []string `json:"cyber"`
	DaybreakAvailability string   `json:"daybreakAvailability"`
}

func daybreakChoice(value any) string {
	switch value {
	case true:
		return "on"
	case false:
		return "off"
	default:
		return ""
	}
}

// The effective selection is bound at the first wire admission. Reconciliation
// still uses the caller's original message identity, including after a restart.
type turnProgramSelection struct {
	Program  string `json:"program,omitempty"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

func (s *turnProgramSelection) apply(params map[string]any) {
	if s == nil || s.Program == "" {
		return
	}
	params["cyberAccessProgram"] = s.Program
	params["model"] = s.Model
	if s.Effort != "" {
		params["effort"] = s.Effort
	}
}

var ErrAccessProgramUnavailable = errors.New("the provider does not advertise the selected access program")

func selectTurnProgram(models []Model, model string, enabled bool) (string, error) {
	var programs *ModelAccessPrograms
	found := false
	for _, entry := range models {
		if entry.Model != model {
			continue
		}
		if found {
			return "", fmt.Errorf("model %q appears twice in the provider catalog", model)
		}
		programs, found = entry.AvailableAccessPrograms, true
	}
	if programs != nil {
		if !enabled && slices.Contains(programs.Cyber, "standard") {
			return "standard", nil
		}
		if enabled && programs.DaybreakAvailability != "enrollmentRequired" && programs.DaybreakAvailability != "unavailableForModel" {
			for _, name := range []string{"daybreakBlue", "daybreakRed"} {
				if slices.Contains(programs.Cyber, name) {
					return name, nil
				}
			}
		}
	}
	if !enabled && found && (programs == nil || len(programs.Cyber) == 0) {
		return "", nil
	}
	return "", fmt.Errorf("%w for %q", ErrAccessProgramUnavailable, model)
}

func (c *Client) turnProgram(ctx context.Context, threadID string, thread ThreadMetadata, model, effort string) (*turnProgramSelection, error) {
	if thread.ID != threadID {
		return nil, errors.New("the provider returned a different worker thread")
	}
	if thread.DaybreakEnabled == nil {
		return nil, nil
	}
	if model == "" {
		model = thread.Model
	}
	if effort == "" {
		effort = thread.ReasoningEffort
	}
	if thread.ModelProvider == "" || model == "" {
		return nil, errors.New("the worker's provider or model is unavailable")
	}
	models, err := c.ListModelsWithOptions(ctx, ModelListOptions{ModelProvider: thread.ModelProvider, IncludeHidden: true})
	if err != nil {
		return nil, err
	}
	program, err := selectTurnProgram(models, model, *thread.DaybreakEnabled)
	if err != nil {
		return nil, err
	}
	return &turnProgramSelection{Program: program, Model: model, Effort: effort, Provider: thread.ModelProvider}, nil
}

// SetThreadDaybreak calls beforeWrite after checking idle state and model access,
// immediately before requesting the metadata change. An error from beforeWrite
// prevents the request. The callback runs under the worker's settings and queue
// locks and must not re-enter the client.
func (c *Client) SetThreadDaybreak(ctx context.Context, threadID string, enabled bool, beforeWrite func() error) (ThreadSettings, error) {
	return c.SetThreadDaybreakForModel(ctx, threadID, "", enabled, beforeWrite)
}

// SetThreadDaybreakForModel is SetThreadDaybreak for applications that apply a
// saved model on activation. Only the preference is written. The returned model
// and effort still describe the native thread.
func (c *Client) SetThreadDaybreakForModel(ctx context.Context, threadID, model string, enabled bool, beforeWrite func() error) (ThreadSettings, error) {
	return c.updateThreadSettings(ctx, threadID, ThreadSettingsUpdate{DaybreakEnabled: &enabled, DaybreakModel: model}, beforeWrite)
}

func (c *Client) updateDaybreak(ctx context.Context, threadID string, update ThreadSettingsUpdate, beforeWrite func() error) (ThreadSettings, error) {
	if !c.options.ManageDaybreak {
		return ThreadSettings{}, errors.New("this client does not support Daybreak settings")
	}
	if update.Model != nil || update.ReasoningEffort != nil || update.CollaborationMode != nil {
		return ThreadSettings{}, errors.New("save the worker's model and reasoning before changing Daybreak")
	}
	lock := c.queueUpdateLock(threadID)
	if err := lock.LockContext(ctx); err != nil {
		return ThreadSettings{}, err
	}
	defer lock.Unlock()
	thread, err := c.ReadThreadMetadata(ctx, threadID, true)
	if err != nil {
		return ThreadSettings{}, err
	}
	if err := c.RequireThreadIdle(ctx, threadID, thread.Cwd); err != nil {
		return ThreadSettings{}, err
	}
	if *update.DaybreakEnabled {
		thread.DaybreakEnabled = update.DaybreakEnabled
		if _, err := c.turnProgram(ctx, threadID, thread, update.DaybreakModel, ""); err != nil {
			return ThreadSettings{}, err
		}
	}
	if beforeWrite != nil {
		if err := beforeWrite(); err != nil {
			return ThreadSettings{}, err
		}
	}
	var saved struct {
		Thread ThreadMetadata `json:"thread"`
	}
	if err := c.Request(ctx, "thread/metadata/update", map[string]any{"threadId": threadID, "daybreakEnabled": *update.DaybreakEnabled}, &saved); err != nil {
		return ThreadSettings{}, err
	}
	if saved.Thread.ID != threadID || saved.Thread.DaybreakEnabled == nil || *saved.Thread.DaybreakEnabled != *update.DaybreakEnabled {
		return ThreadSettings{}, errors.New("Codex did not confirm the Daybreak setting")
	}
	return ThreadSettings{Model: saved.Thread.Model, ReasoningEffort: saved.Thread.ReasoningEffort, Daybreak: daybreakChoice(*saved.Thread.DaybreakEnabled)}, nil
}

var ErrDaybreakQueue = errors.New("queued messages cannot select Daybreak. Send this message when the worker is idle")

// CheckQueueAccess checks whether the native queue can run this worker selection.
func (c *Client) CheckQueueAccess(ctx context.Context, threadID string) error {
	if !c.options.ManageDaybreak {
		return nil
	}
	thread, err := c.ReadThreadMetadata(ctx, threadID, true)
	if err != nil {
		return err
	}
	if thread.DaybreakEnabled != nil && *thread.DaybreakEnabled {
		return ErrDaybreakQueue
	}
	return nil
}
