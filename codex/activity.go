package codex

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// ActivitySnapshot describes root-thread elapsed time, not CPU or model time.
// WaitingMS contains closed observed waits. The open wait is separate; working
// time includes observation through ObservedAtMS. A UI may project an open state
// from ObservedAtMS, but must not persist that browser projection as coverage.
type ActivitySnapshot struct {
	Stale             bool                      `json:"stale,omitempty"`
	Refreshing        bool                      `json:"refreshing,omitempty"`
	ThreadID          string                    `json:"threadId"`
	CurrentTurnID     string                    `json:"currentTurnId,omitempty"`
	Messages          int                       `json:"messages"`
	ToolCalls         int                       `json:"toolCalls"`
	SentMessages      int                       `json:"sentMessages"`
	ReceivedMessages  int                       `json:"receivedMessages"`
	TotalToolCalls    int                       `json:"totalToolCalls"`
	CountsComplete    bool                      `json:"countsComplete"`
	IdleMS            int64                     `json:"idleMs"`
	CreatedAtMS       int64                     `json:"createdAtMs,omitempty"`
	BlockingRequests  []ActivityBlockingRequest `json:"blockingRequests,omitempty"`
	WaitReason        string                    `json:"waitReason,omitempty"`
	WaitUntilMS       int64                     `json:"waitUntilMs,omitempty"`
	TurnPhase         string                    `json:"turnPhase,omitempty"`
	LatestTurnStatus  string                    `json:"latestTurnStatus,omitempty"`
	StartedAtMS       int64                     `json:"startedAtMs,omitempty"`
	CompletedAtMS     int64                     `json:"completedAtMs,omitempty"`
	WorkingMS         int64                     `json:"workingMs"`
	WaitingMS         int64                     `json:"waitingMs"`
	OpenWaitingMS     int64                     `json:"openWaitingMs"`
	BetweenTurnsMS    int64                     `json:"betweenTurnsMs"`
	UnclassifiedMS    int64                     `json:"unclassifiedMs"`
	ObservedAtMS      int64                     `json:"observedAtMs"`
	CoverageStartMS   int64                     `json:"coverageStartMs,omitempty"`
	CoverageComplete  bool                      `json:"coverageComplete"`
	CoverageReason    string                    `json:"coverageReason,omitempty"`
	CurrentState      string                    `json:"currentState"`
	StateSinceMS      int64                     `json:"stateSinceMs,omitempty"`
	Scope             string                    `json:"scope"`
	TimingApproximate bool                      `json:"timingApproximate"`
}

// ActivityBlockingRequest identifies an observed blocking request without its
// content or response authority. The enclosing snapshot supplies the thread ID.
type ActivityBlockingRequest struct {
	TurnID string `json:"turnId"`
	ItemID string `json:"itemId"`
	Method string `json:"method"`
	Kind   string `json:"kind"`
}

// A turn keeps aggregate elapsed time and the current second separately. Server
// turn boundaries have second precision, so completion can discard that partial
// second without retaining every request or work/wait transition.
type activityTurnRecord struct {
	ID            string `json:"id"`
	Sequence      uint64 `json:"sequence"`
	StartedAtMS   int64  `json:"startedAtMs,omitempty"`
	CompletedAtMS int64  `json:"completedAtMs,omitempty"`
	WorkingMS     int64  `json:"workingMs"`
	WaitingMS     int64  `json:"waitingMs"`
	FirstMS       int64  `json:"firstMs,omitempty"`
	ThroughMS     int64  `json:"throughMs,omitempty"`
	TailSecondMS  int64  `json:"tailSecondMs,omitempty"`
	TailWorkMS    int64  `json:"tailWorkMs,omitempty"`
	TailWaitMS    int64  `json:"tailWaitMs,omitempty"`
	Final         bool   `json:"final,omitempty"`
	BoundsUnknown bool   `json:"boundsUnknown,omitempty"`
}

type activityRequest struct {
	ItemID     string `json:"itemId,omitempty"`
	Method     string `json:"method,omitempty"`
	TurnID     string `json:"turnId,omitempty"`
	Blocking   bool   `json:"blocking"`
	Category   string `json:"category"`
	OpenedAtMS int64  `json:"openedAtMs"`
}

// An automatic wait is a tool lifecycle interval, not a request to the user.
type activityToolWait struct {
	TurnID  string `json:"turnId"`
	Reason  string `json:"reason"`
	UntilMS int64  `json:"untilMs,omitempty"`
}

type activityObservation struct {
	CompactionID      string                      `json:"-"`
	Connection        string                      `json:"connection"`
	Connected         bool                        `json:"-"`
	Ready             bool                        `json:"-"`
	TurnStartObserved bool                        `json:"-"`
	WorkObserved      bool                        `json:"-"`
	TurnID            string                      `json:"turnId,omitempty"`
	Active            bool                        `json:"active"`
	Flags             []string                    `json:"-"`
	Requests          map[string]activityRequest  `json:"requests,omitempty"`
	ToolWaits         map[string]activityToolWait `json:"toolWaits,omitempty"`
	State             string                      `json:"state"`
	SinceMS           int64                       `json:"sinceMs"`
	ThroughMS         int64                       `json:"throughMs"`
	OpenWaitingMS     int64                       `json:"openWaitingMs"`
	Revision          uint64                      `json:"-"`
	Overflow          bool                        `json:"overflow,omitempty"`
}

func activityState(observation *activityObservation) string {
	if observation.Overflow {
		return "unclassified"
	}
	for _, request := range observation.Requests {
		if request.Category == "unknown" {
			return "unclassified"
		}
	}
	for _, request := range observation.Requests {
		if request.Blocking {
			return "waiting"
		}
	}
	if observation.Active && len(observation.ToolWaits) > 0 {
		return "waiting"
	}
	if !observation.Ready {
		return "unclassified"
	}
	for _, flag := range observation.Flags {
		category := ""
		if flag == "waitingOnApproval" {
			category = "approval"
		}
		if flag == "waitingOnUserInput" {
			category = "userInput"
		}
		if category == "" {
			continue
		}
		found := false
		for _, request := range observation.Requests {
			if request.Category == category {
				found = true
			}
		}
		if !found {
			return "unclassified"
		}
	}
	if observation.Active {
		return "working"
	}
	return "idle"
}

func randomActivityNamespace() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(value[:])
}

func (c *Client) activityConnection(generation uint64) string {
	return fmt.Sprintf("%s:%d", c.activityNamespace, generation)
}

// ReadActivity is optional and safe on a read-only client without a recorder.
// All history is paginated; absent observation stays unclassified. Calling it
// does not subscribe, resume, answer requests or alter thread settings.
func (c *Client) ReadActivity(ctx context.Context, threadID string) (ActivitySnapshot, error) {
	history := c.retainTurnHistory(threadID, false)
	defer c.releaseTurnHistory(threadID, false)
	if c.options.HistoryReader != nil {
		select {
		case history.snapshotGate <- struct{}{}:
		case <-ctx.Done():
			return ActivitySnapshot{}, ctx.Err()
		}
		defer func() { <-history.snapshotGate }()
	}
	if err := c.options.ActivityRecorder.retain(ctx, threadID, false); err != nil {
		return ActivitySnapshot{}, err
	}
	defer c.options.ActivityRecorder.release(threadID, false)
	revision := c.options.ActivityRecorder.revision(threadID)
	var metadata struct {
		Thread map[string]any `json:"thread"`
	}
	if err := c.historyRequest(ctx, "thread/read", map[string]any{"threadId": threadID, "excludeTurns": true}, &metadata); err != nil {
		return ActivitySnapshot{}, err
	}
	if metadata.Thread == nil || stringValue(metadata.Thread["id"]) != threadID {
		return ActivitySnapshot{}, errors.New("thread/read returned invalid activity identity")
	}
	var rawTurns []map[string]any
	complete := true
	var err error
	if c.options.HistoryReader != nil {
		rawTurns, complete, err = c.readActivityHistory(ctx, metadata.Thread, history)
	} else {
		rawTurns, err = c.readTurnHistory(ctx, threadID, "full", stringValue(metadata.Thread["path"]), history)
	}
	if err != nil && !c.freshThreadMissingSourceRollout(metadata.Thread, threadID, err) {
		return ActivitySnapshot{}, err
	}
	turns := make([]TurnMetadata, 0, len(rawTurns))
	for _, turn := range rawTurns {
		turns = append(turns, turnMetadata(turn, threadID))
	}
	scope := "unknown"
	if c.options.HistoryReader != nil && history.activity != nil {
		turns, scope = c.ownPagedActivityTurns(ctx, metadata.Thread, turns, history.activity)
	} else {
		turns, scope = c.ownActivityTurns(ctx, metadata.Thread, turns)
	}
	c.connectionMu.Lock()
	generation := c.generation
	c.connectionMu.Unlock()
	now := time.Now().UnixMilli()
	status, _ := metadata.Thread["status"].(map[string]any)
	c.options.ActivityRecorder.seedCurrent(ctx, threadID, turns)
	c.options.ActivityRecorder.reconcile(threadID, c.activityConnection(generation), turns, status, now, revision)
	checkpointErr := c.options.ActivityRecorder.flush(ctx, threadID)
	var prefix *activityPrefix
	if c.options.HistoryReader != nil && history.activity != nil {
		prefix = &history.activity.prefix
	}
	result := c.options.ActivityRecorder.snapshotContextCached(ctx, threadID, turns, scope, now, checkpointErr, prefix)
	if !complete || scope == "unknown" && history.activity != nil && history.activity.lineagePending() {
		result.CountsComplete = false
		result.CoverageComplete = false
		result.Refreshing = true
		result.CoverageReason = "History statistics are loading."
	}
	result.CreatedAtMS = integerValue(metadata.Thread["createdAt"]) * 1000
	if complete && scope != "unknown" && result.CreatedAtMS > 0 {
		end := now
		if len(turns) > 0 {
			end = turns[0].StartedAtMS
		}
		if end >= result.CreatedAtMS {
			result.IdleMS += end - result.CreatedAtMS
			if len(turns) == 0 && result.CurrentState == "idle" {
				result.StateSinceMS = result.CreatedAtMS
				result.ObservedAtMS = now
			}
		}
	}
	return result, nil
}
