package conversation

import (
	"errors"
	"net/http"
	"strings"

	"github.com/aither64/codex-web/conversation/backend"
)

// ReadStepHeader is used only by qualified, resumable read operations.
const ReadStepHeader = "X-Workspace-Read-Step"

// ParseReadStep returns the validated request marker. Empty denotes the
// ordinary one-shot path. A present but empty or repeated header is invalid.
func ParseReadStep(headers http.Header) (string, bool) {
	values := headers.Values(ReadStepHeader)
	if len(values) == 0 {
		return "", true
	}
	if len(values) != 1 || values[0] != "1" && !messageDigestPattern.MatchString(values[0]) {
		return "", false
	}
	return values[0], true
}

func acceptsReadStep(request *http.Request, operation string) bool {
	if request.Method != http.MethodGet {
		return false
	}
	switch operation {
	case "thread/page":
		return true
	case "goal":
		selection, ok := parseGoalDirectoryRequest(request)
		return ok && (selection.fieldRead || selection.details)
	}
	return false
}

// The adapter obtains and retains publication proof before returning
// ReadProgress. The existing transport handles the final write and flush.
func writeReadProgress(response http.ResponseWriter, request *http.Request, target BackendTarget, err error) bool {
	var progress *backend.ReadProgress
	if !errors.As(err, &progress) {
		return false
	}
	step, valid := ParseReadStep(request.Header)
	if !valid || step == "" || !target.Capabilities.ReadSteps || request.Context().Err() != nil ||
		progress == nil || step == progress.Continuation || !messageDigestPattern.MatchString(progress.Continuation) {
		return false
	}
	for name := range response.Header() {
		if strings.HasPrefix(strings.ToLower(name), "x-workspace-") {
			response.Header().Del(name)
		}
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusAccepted, struct {
		Continuation string `json:"continuation"`
	}{progress.Continuation})
	return true
}
