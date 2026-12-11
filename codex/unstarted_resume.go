package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"
)

// ReconcileUnstartedThreadInstructionsWithPolicy pins a newly initialized member
// before updating its execution policy. The caller must hold exclusive execution
// admission for this exact recipient, including queue and goal mutations, and
// validate its current application ownership. It must not be used by background
// reconnects or automatic continuation. Ordinary resume retains its policy-first
// ordering for existing work.
//
// False means the thread is not eligible and no resume/settings mutation ran.
// True includes a failed resume attempt: the caller must return its error rather
// than fall back to another activation path.
func (c *Client) ReconcileUnstartedThreadInstructionsWithPolicy(ctx context.Context, threadID string, policy ThreadPolicy) (bool, error) {
	if err := validateThreadPolicy(policy); err != nil {
		return false, err
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var original *ThreadMetadata
	for {
		metadata, empty, err := c.unstartedThread(bounded, threadID)
		if err != nil {
			return original != nil, err
		}
		if !empty {
			if original != nil {
				return true, errors.New("unstarted thread changed during resume admission")
			}
			return false, nil
		}
		if original == nil {
			original = &metadata
		} else if !sameUnstartedIdentity(*original, metadata) {
			return true, errors.New("unstarted thread identity changed during resume admission")
		}
		params := c.threadResumeParams(threadID)
		c.applyThreadPolicy(params, policy, true)
		if policy.MCPServer != nil {
			config := map[string]any{}
			applyThreadMCP(config, policy)
			params["config"] = config
		}
		var response struct {
			Thread struct {
				ID  string `json:"id"`
				Cwd string `json:"cwd"`
			} `json:"thread"`
		}
		err = c.Request(bounded, "thread/resume", params, &response)
		if err == nil {
			if response.Thread.ID != threadID || response.Thread.Cwd != original.Cwd {
				return true, errors.New("unstarted resume returned another thread or directory")
			}
			// Resume owns a native subscriber now. No saved work existed to release;
			// apply permissions before the caller can submit its first task.
			if update := executionPolicyUpdate(threadID, policy); len(update) != 0 {
				err = c.Request(bounded, "thread/settings/update", update, nil)
			}
			return true, err
		}
		var rpc *rpcCallError
		if !errors.As(err, &rpc) || rpc.code != -32600 || rpc.message != fmt.Sprintf("thread %s is closing; retry thread/resume after the thread is closed", threadID) {
			return true, err
		}
		// Only this definite native no-effect refusal is retryable. Every retry
		// repeats empty-state proof; timeouts and settings updates never replay.
		select {
		case <-bounded.Done():
			return true, bounded.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (c *Client) unstartedThread(ctx context.Context, threadID string) (ThreadMetadata, bool, error) {
	metadata, err := c.ReadThreadMetadata(ctx, threadID, true)
	if err != nil {
		return metadata, false, err
	}
	if metadata.ProjectID == nil || *metadata.ProjectID == "" || metadata.ForkedFromID != "" || !c.threadSource(metadata.Source) || metadata.Ephemeral == nil || *metadata.Ephemeral || metadata.HistoryMode != "paginated" || metadata.Path == nil || !filepath.IsAbs(*metadata.Path) || filepath.Clean(*metadata.Path) != *metadata.Path || !filepath.IsAbs(metadata.Cwd) || filepath.Clean(metadata.Cwd) != metadata.Cwd {
		return metadata, false, nil
	}
	if status := statusValue(metadata.Status); status != "idle" && status != "notLoaded" {
		return metadata, false, nil
	}
	info, err := os.Stat(*metadata.Path)
	if err != nil || !info.Mode().IsRegular() {
		return metadata, false, errors.New("unstarted thread has no regular persisted rollout")
	}
	var page struct {
		Data       *[]map[string]any `json:"data"`
		NextCursor *string           `json:"nextCursor"`
	}
	if err := c.Request(ctx, "thread/turns/list", map[string]any{"threadId": threadID, "limit": 1, "sortDirection": "desc", "itemsView": "notLoaded"}, &page); err != nil {
		return metadata, false, err
	}
	if page.Data == nil {
		return metadata, false, errors.New("unstarted thread returned no turn data")
	}
	if len(*page.Data) != 0 || page.NextCursor != nil {
		return metadata, false, nil
	}
	if queue, err := c.ListQueue(ctx, threadID); err != nil {
		return metadata, false, err
	} else if len(queue) != 0 {
		return metadata, false, nil
	}
	if prompts, err := c.PromptsWithItems(ctx, threadID); err != nil {
		return metadata, false, err
	} else if len(prompts) != 0 {
		return metadata, false, nil
	}
	if err := c.RequireSubmissionAttemptsResolved(ctx, threadID); err != nil {
		return metadata, false, err
	}
	goal, err := c.GetGoal(ctx, threadID)
	if errors.Is(err, ErrGoalsDisabled) {
		return metadata, false, nil
	}
	if err != nil {
		return metadata, false, err
	}
	return metadata, goal == nil, nil
}

func sameUnstartedIdentity(a, b ThreadMetadata) bool {
	return a.ID == b.ID && a.Cwd == b.Cwd && reflect.DeepEqual(a.ProjectID, b.ProjectID) && reflect.DeepEqual(a.Path, b.Path) && reflect.DeepEqual(a.Source, b.Source)
}
