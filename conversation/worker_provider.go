package conversation

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/codex-web/conversation/backend"
)

func validProviderValue(value string) bool {
	return value != "" && len(value) <= 256 && utf8.ValidString(value) &&
		strings.TrimSpace(value) == value && !strings.ContainsFunc(value, unicode.IsControl)
}

func validWorkerProviderChange(change backend.WorkerProviderChange) bool {
	if !browserAttemptPattern.MatchString(change.OperationID) || !validProviderValue(change.ExpectedRevision) ||
		change.Inherit == (change.ProviderID != nil) {
		return false
	}
	for _, value := range []*string{change.ProviderID, change.Model, change.ReasoningEffort} {
		if value != nil && !validProviderValue(*value) {
			return false
		}
	}
	return true
}

func validWorkerProviderObservations(value *backend.WorkerProviderObservations) bool {
	if value == nil {
		return true
	}
	if len(value.Profiles) > 16 {
		return false
	}
	seen := make(map[string]bool, len(value.Profiles))
	for _, profile := range value.Profiles {
		if !validProviderValue(profile.ProviderID) || seen[profile.ProviderID] {
			return false
		}
		switch profile.State {
		case "key_readable", "key_unavailable", "valid", "absent", "expired", "refresh_due", "unknown":
		default:
			return false
		}
		seen[profile.ProviderID] = true
	}
	validRoute := func(provider, model, effort string) bool {
		return validProviderValue(provider) && validProviderValue(model) && validProviderValue(effort)
	}
	if f := value.Fallback; f != nil && !validRoute(f.ProviderID, f.Model, f.ReasoningEffort) {
		return false
	}
	if r := value.LastCompleted; r != nil && !validRoute(r.ProviderID, r.Model, r.ReasoningEffort) {
		return false
	}
	if fallback := value.FallbackStatus; fallback != nil {
		if fallback.Program != nil && *fallback.Program != "daybreak_blue" && *fallback.Program != "daybreak_red" {
			return false
		}
		switch fallback.Status {
		case "checking", "unavailable", "interrupted", "requested", "failed", "accepted":
		default:
			return false
		}
	}
	return true
}

func validWorkerProviderState(state backend.WorkerProviderState) bool {
	if !validProviderValue(state.Revision) || !validProviderValue(state.ProviderID) {
		return false
	}
	if state.DefaultProviderID == "" {
		if state.Inherited || !validProviderValue(state.Model) || !validProviderValue(state.ReasoningEffort) {
			return false
		}
	} else if !validProviderValue(state.DefaultProviderID) {
		return false
	}
	seen := map[string]bool{}
	for _, choice := range state.Choices {
		if !validProviderValue(choice.ID) || !validProviderValue(choice.Label) || seen[choice.ID] {
			return false
		}
		seen[choice.ID] = true
	}
	return validWorkerProviderObservations(state.Observations)
}

func validExplicitWorkerProviderResult(requested backend.WorkerProviderChange, applied backend.WorkerProviderState) bool {
	if applied.DefaultProviderID != "" {
		return true
	}
	if requested.Inherit || requested.ProviderID == nil || *requested.ProviderID != applied.ProviderID {
		return false
	}
	return (requested.Model == nil || *requested.Model == applied.Model) &&
		(requested.ReasoningEffort == nil || *requested.ReasoningEffort == applied.ReasoningEffort)
}

func validWorkerProviderOperation(value backend.WorkerProviderOperation, id string) bool {
	if value.OperationID != id || !validWorkerProviderChange(value.Requested) || value.Requested.OperationID != id ||
		(value.Reason != "" && !validProviderValue(value.Reason)) ||
		(value.Applied != nil && (value.Applied.Observations != nil || !validWorkerProviderState(*value.Applied))) {
		return false
	}
	switch value.State {
	case "completed":
		return value.Applied != nil && validExplicitWorkerProviderResult(value.Requested, *value.Applied)
	case "pending", "waiting", "running", "failed", "recovery_required", "cancelled":
		return true
	}
	return false
}

func workerProviderQuery(request *http.Request, field string) (string, bool) {
	if len(request.URL.RawQuery) > 1024 {
		return "", false
	}
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil || len(query) != 1 || len(query[field]) != 1 || !validProviderValue(query.Get(field)) {
		return "", false
	}
	return query.Get(field), true
}

func (handler *Handler) workerProvider(response http.ResponseWriter, request *http.Request, target BackendTarget, operation string) {
	if !target.Capabilities.WorkerProvider || (request.Method != http.MethodGet && (operation != "worker-provider" || request.Method != http.MethodPost)) {
		handler.rejectOperation(response, request)
		return
	}
	client := target.Operations.WorkerProvider
	if client == nil {
		writeJSON(response, http.StatusNotImplemented, map[string]string{"code": "worker_provider_unsupported", "error": "worker provider selection is unsupported"})
		return
	}
	ctx := request.Context()
	if operation == "worker-provider/models" {
		provider, ok := workerProviderQuery(request, "providerId")
		if !ok {
			writeError(response, http.StatusBadRequest, "select a provider for the model catalog")
			return
		}
		models, err := client.WorkerProviderModels(ctx, target.Identity, provider)
		if err != nil {
			handler.workerProviderError(response, request, err)
			return
		}
		if models == nil {
			models = []backend.Model{}
		}
		writeJSON(response, http.StatusOK, models)
		return
	}
	if operation == "worker-provider" && request.Method == http.MethodGet {
		if request.URL.RawQuery != "" {
			writeError(response, http.StatusBadRequest, "worker provider read does not accept query parameters")
			return
		}
		state, err := client.ReadWorkerProvider(ctx, target.Identity)
		if err != nil {
			handler.workerProviderError(response, request, err)
			return
		}
		if !validWorkerProviderState(state) {
			handler.serverError(response, request, errors.New("worker provider returned an invalid selection"))
			return
		}
		if state.Choices == nil {
			state.Choices = []backend.ProviderChoice{}
		}
		writeJSON(response, http.StatusOK, state)
		return
	}
	var result backend.WorkerProviderOperation
	var err error
	var change backend.WorkerProviderChange
	var id string
	if request.Method == http.MethodPost {
		if request.URL.RawQuery != "" {
			writeError(response, http.StatusBadRequest, "worker provider change does not accept query parameters")
			return
		}
		var fields map[string]json.RawMessage
		if !handler.decode(response, request, &fields) {
			return
		}
		for key, value := range fields {
			switch key {
			case "operationId", "expectedRevision", "inherit":
				continue
			case "providerId", "model", "reasoningEffort":
				if string(value) != "null" {
					continue
				}
			}
			writeError(response, http.StatusBadRequest, "worker provider change contains an unknown or null setting")
			return
		}
		encoded, _ := json.Marshal(fields)
		if json.Unmarshal(encoded, &change) != nil {
			writeError(response, http.StatusBadRequest, "worker provider change is invalid")
			return
		}
		if !validWorkerProviderChange(change) {
			writeError(response, http.StatusBadRequest, "worker provider change requires an operation ID, revision and explicit selection")
			return
		}
		id = change.OperationID
		// The adapter reconciles the original ID before fresh CAS admission. A
		// handler-side current-revision check would break accepted-operation retries.
		result, err = client.ChangeWorkerProvider(ctx, target.Identity, change)
	} else {
		var ok bool
		id, ok = workerProviderQuery(request, "operationId")
		if !ok || !browserAttemptPattern.MatchString(id) {
			writeError(response, http.StatusBadRequest, "worker provider operation ID is invalid")
			return
		}
		result, err = client.ReadWorkerProviderOperation(ctx, target.Identity, id)
	}
	if err != nil {
		handler.workerProviderError(response, request, err)
		return
	}
	if !validWorkerProviderOperation(result, id) || (request.Method == http.MethodPost && !reflect.DeepEqual(result.Requested, change)) {
		handler.serverError(response, request, errors.New("worker provider returned an invalid operation receipt"))
		return
	}
	status := http.StatusOK
	if request.Method == http.MethodPost && (result.State == "pending" || result.State == "waiting" || result.State == "running") {
		status = http.StatusAccepted
	}
	writeJSON(response, status, result)
}

func (handler *Handler) workerProviderError(response http.ResponseWriter, request *http.Request, err error) {
	var disposition *backend.WorkerProviderError
	if errors.As(err, &disposition) {
		status, message := 0, ""
		switch disposition.Code {
		case "stale_revision":
			status, message = http.StatusConflict, "worker selection changed; reload settings"
		case "operation_conflict":
			status, message = http.StatusConflict, "operation ID belongs to a different worker provider change"
		case "invalid_target":
			status, message = http.StatusBadRequest, "worker provider or model settings are unavailable"
		case "operation_not_found":
			status, message = http.StatusNotFound, "worker provider operation is unavailable"
		case "provider_unavailable":
			status, message = http.StatusServiceUnavailable, "worker provider is unavailable"
		}
		if status != 0 {
			writeJSON(response, status, map[string]string{"code": disposition.Code, "error": message})
			return
		}
	}
	handler.serverError(response, request, err)
}
