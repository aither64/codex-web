package backend

// WorkerProviderState is the confirmed selection of the resolved worker. Revision
// is an opaque adapter-owned CAS token covering original worker incarnation,
// selection/binding, authoritative model/effort and inheritance source defaults.
// An empty DefaultProviderID denotes an explicit-only selection; it requires
// Inherited=false and a complete ProviderID, Model and ReasoningEffort. Otherwise
// empty model/effort mean unknown, never permission to apply a provider default.
type WorkerProviderState struct {
	Daybreak          string                      `json:"daybreak,omitempty"`
	Revision          string                      `json:"revision"`
	ProviderID        string                      `json:"providerId"`
	Inherited         bool                        `json:"inherited"`
	DefaultProviderID string                      `json:"defaultProviderId"`
	Model             string                      `json:"model"`
	ReasoningEffort   string                      `json:"reasoningEffort"`
	Choices           []ProviderChoice            `json:"choices"`
	Observations      *WorkerProviderObservations `json:"observations,omitempty"`
}

// WorkerProviderObservations are passive, separately optional evidence from a
// worker read. They do not participate in selection revisions or receipts.
type WorkerProviderObservations struct {
	Profiles       []WorkerProviderProfileObservation `json:"profiles,omitempty"`
	Fallback       *WorkerProviderFallbackObservation `json:"fallback"`
	LastCompleted  *WorkerProviderCompletedRoute      `json:"lastCompleted,omitempty"`
	FallbackStatus *WorkerProviderFallbackStatus      `json:"fallbackStatus,omitempty"`
}

type WorkerProviderProfileObservation struct {
	ProviderID string `json:"providerId"`
	State      string `json:"state"`
}

type WorkerProviderFallbackObservation struct {
	ProviderID      string `json:"providerId"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort"`
	Daybreak        bool   `json:"daybreak"`
}

type WorkerProviderCompletedRoute struct {
	ProviderID      string `json:"providerId"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort"`
	Fallback        bool   `json:"fallback"`
}

type WorkerProviderFallbackStatus struct {
	Status  string  `json:"status"`
	Program *string `json:"program"`
}

type ProviderChoice struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// WorkerProviderChange selects either an explicit ProviderID or Inherit. Omitted
// model/effort preserve the authoritative current values. The adapter validates
// the complete target before effects and commits any settings delta atomically.
type WorkerProviderChange struct {
	OperationID      string  `json:"operationId"`
	ExpectedRevision string  `json:"expectedRevision"`
	ProviderID       *string `json:"providerId,omitempty"`
	Inherit          bool    `json:"inherit,omitempty"`
	Model            *string `json:"model,omitempty"`
	ReasoningEffort  *string `json:"reasoningEffort,omitempty"`
}

// WorkerProviderOperation separates requested intent from confirmed selection.
// State is pending, waiting, running, completed, failed, recovery_required or
// cancelled. Reason is a public stable code, not a native error or private URL.
// Completed requires Applied; acceptance alone does not establish completion.
// For a completed operation with an explicit-only provider, Applied matches
// the requested provider and every requested model or effort. The adapter
// verifies omitted settings.
type WorkerProviderOperation struct {
	OperationID string               `json:"operationId"`
	State       string               `json:"state"`
	Reason      string               `json:"reason,omitempty"`
	Requested   WorkerProviderChange `json:"requested"`
	Applied     *WorkerProviderState `json:"applied,omitempty"`
}

// WorkerProviderError describes a safe pre-admission disposition. Once intent
// exists, return its operation result or an unavailable read, preserving the ID.
// Codes: stale_revision, invalid_target, operation_conflict, operation_not_found,
// provider_unavailable. Err remains private to the application.
type WorkerProviderError struct {
	Code string
	Err  error
}

func (e *WorkerProviderError) Error() string { return "worker provider: " + e.Code }
func (e *WorkerProviderError) Unwrap() error { return e.Err }
