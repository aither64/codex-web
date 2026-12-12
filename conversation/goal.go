package conversation

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/aither64/codex-web/conversation/backend"
)

// Bound escaped Unicode objectives independently of the conversation prompt.
const maxGoalBodyBytes = 128 * 1024

func (handler *Handler) goal(response http.ResponseWriter, request *http.Request, target BackendTarget) {
	write := request.Method == http.MethodPost
	if (request.Method != http.MethodGet && !write) || (write && !target.Capabilities.GoalWrite) || (!write && !target.Capabilities.GoalRead) {
		handler.rejectOperation(response, request)
		return
	}
	if !write && request.URL.RawQuery != "" {
		handler.goalDirectory(response, request, target)
		return
	}
	if (write && target.Operations.GoalWrite == nil) || (!write && target.Operations.GoalRead == nil) {
		handler.goalError(response, request, backend.ErrGoalUnsupported)
		return
	}
	if request.URL.RawQuery != "" || (!write && request.ContentLength != 0) {
		writeError(response, 400, "goal request does not accept query parameters or a read body")
		return
	}
	var snapshot backend.GoalSnapshot
	var err error
	if write {
		body, e := io.ReadAll(http.MaxBytesReader(response, request.Body, min(handler.maxBodyBytes, maxGoalBodyBytes)))
		var tooLarge *http.MaxBytesError
		if errors.As(e, &tooLarge) {
			writeError(response, 413, "goal request body is too large")
			return
		}
		mutation, valid := decodeGoalMutation(body)
		expectedThread := mutation.ExpectedThreadID
		if mutation.ExpectedGoal != nil {
			expectedThread = mutation.ExpectedGoal.ThreadID
		}
		if e != nil || !valid || expectedThread != target.Identity.ConversationID {
			writeError(response, 400, "invalid goal change")
			return
		}
		if request.Context().Err() != nil {
			handler.goalError(response, request, backend.ErrGoalUnavailable)
			return
		}
		snapshot, err = target.Operations.GoalWrite.MutateGoal(request.Context(), target.Identity, mutation)
	} else {
		snapshot, err = target.Operations.GoalRead.ReadGoal(request.Context(), target.Identity)
	}
	if err != nil {
		handler.goalError(response, request, err)
		return
	}
	if !validGoalSnapshot(snapshot, target) {
		handler.goalError(response, request, backend.ErrGoalUnavailable)
		return
	}
	writeJSON(response, 200, snapshot)
}

const maxGoalDirectoryQueryBytes = 1024

type goalDirectoryRequest struct {
	continuation backend.GoalDirectoryContinuation
	scope        backend.GoalDirectoryScope
	id           string
	field        backend.GoalDirectoryField
	fieldRead    bool
}

type goalDirectoryRow struct {
	ID         string                      `json:"id"`
	Status     backend.GoalDirectoryStatus `json:"status"`
	Revision   string                      `json:"revision"`
	Locked     bool                        `json:"locked"`
	Turns      string                      `json:"turns"`
	Parent     *string                     `json:"parent"`
	ReplacedBy *string                     `json:"replacedBy"`
}

type goalDirectoryPage struct {
	Scope string             `json:"scope"`
	Goals []goalDirectoryRow `json:"goals"`
	Next  *string            `json:"next"`
}

type goalDirectoryField struct {
	Scope string                     `json:"scope"`
	ID    string                     `json:"id"`
	Field backend.GoalDirectoryField `json:"field"`
	Value *string                    `json:"value"`
}

func (handler *Handler) goalDirectory(response http.ResponseWriter, request *http.Request, target BackendTarget) {
	selection, valid := parseGoalDirectoryRequest(request)
	if !valid {
		writeError(response, http.StatusBadRequest, "invalid goal directory request")
		return
	}
	if target.Operations.GoalDirectory == nil {
		handler.goalDirectoryError(response, request, backend.ErrGoalUnsupported, false)
		return
	}
	if selection.fieldRead {
		handler.goalDirectoryField(response, request, target, selection)
		return
	}

	page, err := target.Operations.GoalDirectory.ReadGoalPage(request.Context(), target.Identity, selection.continuation)
	if request.Context().Err() != nil {
		handler.goalDirectoryError(response, request, backend.ErrGoalUnavailable, false)
		return
	}
	if err != nil {
		handler.goalDirectoryError(response, request, err, false)
		return
	}
	if !page.Valid() || !validGoalDirectoryToken(string(page.Scope)) ||
		(page.Next != nil && (!validGoalDirectoryToken(string(*page.Next)) || *page.Next == selection.continuation)) ||
		(selection.continuation != "" && len(page.Goals) == 0) {
		handler.goalDirectoryError(response, request, backend.ErrGoalUnavailable, false)
		return
	}
	result := goalDirectoryPage{Scope: string(page.Scope), Goals: make([]goalDirectoryRow, len(page.Goals))}
	if page.Next != nil {
		next := string(*page.Next)
		result.Next = &next
	}
	for i, row := range page.Goals {
		result.Goals[i] = goalDirectoryRow{
			ID: row.ID, Status: row.Status, Revision: strconv.FormatInt(row.Revision, 10),
			Locked: row.Locked, Turns: strconv.FormatInt(row.Turns, 10),
			Parent: row.Parent, ReplacedBy: row.ReplacedBy,
		}
	}
	if request.Context().Err() != nil {
		handler.goalDirectoryError(response, request, backend.ErrGoalUnavailable, false)
		return
	}
	writeJSON(response, http.StatusOK, result)
}

func (handler *Handler) goalDirectoryField(response http.ResponseWriter, request *http.Request, target BackendTarget, selection goalDirectoryRequest) {
	if target.PresentGoalField == nil {
		writeError(response, http.StatusForbidden, "access to this goal field is denied")
		return
	}
	value, err := target.Operations.GoalDirectory.ReadGoalField(
		request.Context(), target.Identity, selection.scope, selection.id, selection.field,
	)
	if request.Context().Err() != nil {
		handler.goalDirectoryError(response, request, backend.ErrGoalUnavailable, false)
		return
	}
	if err != nil {
		handler.goalDirectoryError(response, request, err, true)
		return
	}
	if !selection.field.Valid(value) {
		handler.goalDirectoryError(response, request, backend.ErrGoalUnavailable, false)
		return
	}
	presented, err := target.PresentGoalField(
		request.Context(), target.Identity, selection.scope, selection.id, selection.field, value,
	)
	if err != nil {
		if request.Context().Err() != nil {
			handler.goalDirectoryError(response, request, backend.ErrGoalUnavailable, false)
			return
		}
		writeError(response, http.StatusForbidden, "access to this goal field is denied")
		return
	}
	// Presentation may redact text but cannot manufacture or erase the
	// distinction between an absent optional field and one containing text.
	if !selection.field.Valid(presented) || (value == nil) != (presented == nil) {
		handler.goalDirectoryError(response, request, backend.ErrGoalUnavailable, false)
		return
	}
	if request.Context().Err() != nil {
		handler.goalDirectoryError(response, request, backend.ErrGoalUnavailable, false)
		return
	}
	writeJSON(response, http.StatusOK, goalDirectoryField{
		Scope: string(selection.scope), ID: selection.id, Field: selection.field, Value: presented,
	})
}

func parseGoalDirectoryRequest(request *http.Request) (goalDirectoryRequest, bool) {
	var result goalDirectoryRequest
	raw := request.URL.RawQuery
	if len(raw) > maxGoalDirectoryQueryBytes || request.ContentLength != 0 || len(request.TransferEncoding) != 0 ||
		strings.HasPrefix(raw, "&") || strings.HasSuffix(raw, "&") || strings.Contains(raw, "&&") {
		return result, false
	}
	for _, part := range strings.Split(raw, "&") {
		key, value, found := strings.Cut(part, "=")
		if !found || key == "" || value == "" {
			return result, false
		}
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return result, false
	}
	for key, value := range values {
		if len(value) != 1 || value[0] == "" {
			return result, false
		}
		switch key {
		case "view", "cursor", "scope", "id", "field":
		default:
			return result, false
		}
	}
	if len(values["view"]) != 1 || values.Get("view") != "directory" {
		return result, false
	}
	cursor, scope, id, field := values.Get("cursor"), values.Get("scope"), values.Get("id"), values.Get("field")
	if cursor != "" {
		if len(values) != 2 || !validGoalDirectoryToken(cursor) {
			return result, false
		}
		result.continuation = backend.GoalDirectoryContinuation(cursor)
		return result, true
	}
	if scope == "" && id == "" && field == "" {
		return result, len(values) == 1
	}
	if len(values) != 4 || !validGoalDirectoryToken(scope) || !validGoalDirectoryID(id) {
		return result, false
	}
	result.scope, result.id, result.fieldRead = backend.GoalDirectoryScope(scope), id, true
	switch field {
	case string(backend.GoalDirectoryObjective), string(backend.GoalDirectoryBlocker), string(backend.GoalDirectoryWaitFor):
		result.field = backend.GoalDirectoryField(field)
	default:
		return goalDirectoryRequest{}, false
	}
	return result, true
}

func validGoalDirectoryToken(value string) bool {
	if len(value) < 1 || len(value) > 256 {
		return false
	}
	for i := range value {
		if (value[i] < 'a' || value[i] > 'z') && (value[i] < 'A' || value[i] > 'Z') &&
			(value[i] < '0' || value[i] > '9') && value[i] != '_' && value[i] != '-' {
			return false
		}
	}
	return true
}

func validGoalDirectoryID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for i := range value {
		if (value[i] < '0' || value[i] > '9') && (value[i] < 'a' || value[i] > 'f') {
			return false
		}
	}
	return true
}

func (handler *Handler) goalDirectoryError(response http.ResponseWriter, request *http.Request, err error, allowMissing bool) {
	status, code, message := http.StatusServiceUnavailable, "goal_unavailable", "goal operation is unavailable"
	switch {
	case errors.Is(err, backend.ErrGoalUnsupported):
		status, code, message = http.StatusNotImplemented, "goal_unsupported", "this goal operation is not supported"
	case errors.Is(err, backend.ErrGoalDisabled):
		code, message = "goal_disabled", "goals are disabled"
	case errors.Is(err, backend.ErrGoalStale):
		status, code, message = http.StatusConflict, "goal_stale", "reload the goal list from the first page"
	case allowMissing && errors.Is(err, backend.ErrGoalMissing):
		status, code, message = http.StatusNotFound, "goal_missing", "the selected goal was not found"
	case errors.Is(err, backend.ErrGoalUnavailable):
	default:
		handler.logError(request, errors.New("goal directory operation failed"))
	}
	writeJSON(response, status, map[string]any{"code": code, "error": message})
}

func validGoalSnapshot(snapshot backend.GoalSnapshot, target BackendTarget) bool {
	return snapshot.ThreadID == target.Identity.ConversationID && (snapshot.Goal == nil || snapshot.Goal.Valid(snapshot.ThreadID))
}

// Exact unique property names at every nesting level. Keep mutation parsing
// separate from native routing/provenance, which are always adapter-owned.
func uniqueGoalJSON(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		seen := map[string]bool{}
		for decoder.More() {
			key, e := decoder.Token()
			if e != nil {
				return nil, e
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return nil, errors.New("duplicate goal field")
			}
			seen[name] = true
			if _, e = uniqueGoalJSON(decoder); e != nil {
				return nil, e
			}
		}
		last, e := decoder.Token()
		if e != nil || last != json.Delim('}') {
			return nil, errors.New("invalid goal object")
		}
		return token, nil
	case json.Delim('['):
		for decoder.More() {
			if _, e := uniqueGoalJSON(decoder); e != nil {
				return nil, e
			}
		}
		last, e := decoder.Token()
		if e != nil || last != json.Delim(']') {
			return nil, errors.New("invalid goal array")
		}
		return token, nil
	default:
		return token, nil
	}
}
func decodeGoalMutation(body []byte) (backend.GoalMutation, bool) {
	var mutation backend.GoalMutation
	if !utf8.Valid(body) {
		return mutation, false
	}
	unique := json.NewDecoder(bytes.NewReader(body))
	first, err := uniqueGoalJSON(unique)
	if err != nil || first != json.Delim('{') {
		return mutation, false
	}
	if _, err = unique.Token(); err != io.EOF {
		return mutation, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return mutation, false
	}
	for key, value := range fields {
		switch key {
		case "action":
			if string(value) == "null" || json.Unmarshal(value, &mutation.Action) != nil {
				return mutation, false
			}
		case "expectedGoal":
			if string(value) == "null" {
				continue
			}
			// Case-folded or unknown snapshot names are rejected too.
			var expected map[string]json.RawMessage
			if json.Unmarshal(value, &expected) != nil || expected == nil {
				return mutation, false
			}
			for k := range expected {
				switch k {
				case "threadId", "objective", "status", "tokenBudget", "tokensUsed", "timeUsedSeconds", "createdAt", "updatedAt":
				default:
					return mutation, false
				}
			}
			for _, k := range []string{"threadId", "objective", "status", "tokensUsed", "timeUsedSeconds", "createdAt", "updatedAt"} {
				if len(expected[k]) == 0 || string(expected[k]) == "null" {
					return mutation, false
				}
			}
			if json.Unmarshal(value, &mutation.ExpectedGoal) != nil {
				return mutation, false
			}
		case "expectedThreadId":
			if string(value) == "null" || json.Unmarshal(value, &mutation.ExpectedThreadID) != nil {
				return mutation, false
			}
		case "objective":
			if string(value) == "null" || json.Unmarshal(value, &mutation.Objective) != nil {
				return mutation, false
			}
		case "tokenBudget":
			if json.Unmarshal(value, &mutation.TokenBudget) != nil {
				return mutation, false
			}
		default:
			return mutation, false
		}
	}
	if mutation.Action == backend.GoalCreate {
		if len(fields["expectedGoal"]) == 0 || mutation.ExpectedGoal != nil || strings.TrimSpace(mutation.ExpectedThreadID) == "" {
			return mutation, false
		}
	} else {
		if len(fields["expectedThreadId"]) != 0 || mutation.ExpectedGoal == nil || !mutation.ExpectedGoal.Valid(mutation.ExpectedGoal.ThreadID) {
			return mutation, false
		}
	}
	if mutation.TokenBudget.Present && mutation.TokenBudget.Value != nil && *mutation.TokenBudget.Value <= 0 {
		return mutation, false
	}
	switch mutation.Action {
	case backend.GoalCreate, backend.GoalEdit:
		if mutation.Objective != nil {
			objective := strings.TrimSpace(*mutation.Objective)
			if objective == "" || utf8.RuneCountInString(objective) > 4000 {
				return mutation, false
			}
			mutation.Objective = &objective
		}
		return mutation, mutation.Objective != nil || (mutation.Action == backend.GoalEdit && mutation.TokenBudget.Present)
	case backend.GoalPause, backend.GoalResume, backend.GoalClear:
		return mutation, mutation.Objective == nil && !mutation.TokenBudget.Present
	default:
		return mutation, false
	}
}
func (handler *Handler) goalError(response http.ResponseWriter, request *http.Request, err error) {
	status, code, message := http.StatusServiceUnavailable, "goal_unavailable", "goal operation is unavailable"
	switch {
	case errors.Is(err, backend.ErrGoalUnsupported):
		status, code, message = 501, "goal_unsupported", "this goal operation is not supported"
	case errors.Is(err, backend.ErrGoalDisabled):
		code, message = "goal_disabled", "goals are disabled"
	case errors.Is(err, backend.ErrGoalEditBusy):
		status, code, message = 409, "goal_busy", "wait for the current turn to finish before editing the goal"
	case errors.Is(err, backend.ErrGoalConflict):
		status, code, message = 409, "goal_conflict", "the goal changed; review the latest goal before saving"
	case errors.Is(err, backend.ErrGoalOutcomeUnknown):
		code, message = "goal_outcome_unknown", "the goal change could not be confirmed; refresh the goal before making another change"
	default:
		handler.logError(request, err)
	}
	payload := map[string]any{"code": code, "error": message}
	// Writes do not grant independent read access to a conflict snapshot.
	// The consumer refreshes through its separately authorized GoalRead path.
	writeJSON(response, status, payload)
}
func (handler *Handler) stop(response http.ResponseWriter, request *http.Request, target BackendTarget) {
	result, err := target.Operations.Stop.Stop(request.Context(), target.Identity)
	if result.Goal != nil && (!result.Goal.Valid(target.Identity.ConversationID) || result.GoalPaused && result.Goal.Status == backend.GoalActive) {
		result.Goal = nil
		result.ReconcileError = "invalid goal reconciliation"
	}
	if !target.Capabilities.GoalRead {
		result.Goal = nil
	}
	if err != nil || !result.Complete() {
		if err != nil {
			handler.logError(request, err)
		}
		// Native diagnostics can contain provider details. Expose bounded stage
		// outcomes, keeping complete diagnostics in the server's ordinary log.
		if result.PauseError != "" {
			result.PauseError = "could not confirm that goal continuation is paused"
		}
		if result.InterruptError != "" {
			result.InterruptError = "could not confirm that the current turn was interrupted"
		}
		if result.ReconcileError != "" {
			result.ReconcileError = "could not confirm the current goal"
		}
		writeJSON(response, 503, map[string]any{"code": "stop_incomplete", "error": "could not confirm that work has stopped; the current turn or goal continuation may still be running", "stop": result})
		return
	}
	writeJSON(response, 202, result)
}
