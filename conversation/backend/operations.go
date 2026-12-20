package backend

import "context"

// Identity is trusted adapter routing, never a browser response. Generation
// identifies current execution authority and never creates a new receipt key.
type Identity struct {
	BackendID, ScopeKey, ConversationID, Directory, Generation string
}

type Verifier interface {
	Verify(context.Context, Identity) error
}
type Reader interface {
	Read(context.Context, Identity) (Transcript, error)
}
type PageReader interface {
	ReadPage(context.Context, Identity, HistoryCursor) (TranscriptPage, error)
}
type PendingReader interface {
	Pending(context.Context, Identity) ([]Prompt, error)
}
type Sender interface {
	Send(context.Context, Identity, SendRequest) (SendResult, error)
}
type SendAcknowledger interface {
	Acknowledge(context.Context, Identity, []SendAcknowledgement) ([]string, error)
}
type QueueReader interface {
	ListQueue(context.Context, Identity) ([]QueueEntry, error)
}
type QueueWriter interface {
	Queue(context.Context, Identity, QueueRequest) (QueueEntry, error)
	Delete(context.Context, Identity, string) error
	Start(context.Context, Identity, string) error
}
type QueueMutator interface {
	MutateQueue(context.Context, Identity, QueueMutationRequest) (SendResult, error)
}
type QueueDeletionCompleter interface {
	DeleteWithCompletion(context.Context, Identity, string, func() error) error
	ReconcileDeletions(context.Context, Identity, func(string) error) error
}
type Interrupter interface {
	Interrupt(context.Context, Identity) error
}
type SettingsClient interface {
	Models(context.Context, Identity) ([]Model, error)
	Modes(context.Context, Identity) ([]CollaborationMode, error)
	Update(context.Context, Identity, SettingsUpdate) (Settings, error)
}
type PromptResponder interface {
	Respond(context.Context, Identity, PromptResponse) error
}
type LegacyPromptResponder interface {
	Decision(context.Context, Identity, string, string) error
	Answers(context.Context, Identity, string, map[string]map[string][]string) error
	Snooze(context.Context, Identity, string) error
}
type Watcher interface {
	Subscribe(context.Context, Identity) (<-chan struct{}, func(), error)
}
type PendingRevisionProvider interface{ PendingRevision(Identity) uint64 }
type ActivityProvider interface {
	ReadActivity(context.Context, Identity) (ActivitySnapshot, error)
}
type ProviderInfoReader interface {
	ReadProvider(context.Context, Identity) (ProviderInfo, error)
}

// WorkerProviderClient owns selection, compare-and-set admission and durable
// operation receipts. Identity is resolved afresh; requests contain no native
// routing. A retry of an operation ID must reconcile its original immutable
// request before checking the current revision, never start another switch.
// Every call first authorizes the current worker. Models returns ordinary picker
// choices for the requested authorized provider, never changes the selection.
type WorkerProviderClient interface {
	ReadWorkerProvider(context.Context, Identity) (WorkerProviderState, error)
	WorkerProviderModels(context.Context, Identity, string) ([]Model, error)
	ChangeWorkerProvider(context.Context, Identity, WorkerProviderChange) (WorkerProviderOperation, error)
	ReadWorkerProviderOperation(context.Context, Identity, string) (WorkerProviderOperation, error)
}
type AttachmentPreparer interface {
	Prepare(context.Context, string, string, string, []string) (string, error)
	QueueDeleted(context.Context, string) error
}

// Operations describes support, independently of application authorization.
// Verify is required; nil optional groups must remain absent after adaptation.
type Operations struct {
	GoalRead        GoalReader
	GoalDirectory   GoalDirectoryReader
	GoalWrite       GoalWriter
	Stop            Stopper
	Deliveries      DurableDeliveries
	DeliveriesV2    DurableDeliveriesV2
	Verify          Verifier
	Read            Reader
	Page            PageReader
	Pending         PendingReader
	Send            Sender
	Acknowledge     SendAcknowledger
	QueueRead       QueueReader
	QueueWrite      QueueWriter
	QueueMutate     QueueMutator
	QueueCompletion QueueDeletionCompleter
	Interrupt       Interrupter
	Settings        SettingsClient
	Respond         PromptResponder
	LegacyRespond   LegacyPromptResponder
	Watch           Watcher
	PendingRevision PendingRevisionProvider
	Activity        ActivityProvider
	ProviderInfo    ProviderInfoReader
	WorkerProvider  WorkerProviderClient

	GoalDirectoryWrite GoalDirectoryWriter
}

type SendRequest struct {
	Message, ClientUserMessageID, ActionContext string
	// Delivery is empty for legacy admission, or steer/followUp for native input.
	Delivery string `json:",omitempty"`
	Retry    bool
}
type QueueRequest struct{ Message, ClientUserMessageID string }
type QueueMutationAction string

const (
	QueueEdit     QueueMutationAction = "edit"
	QueueWithdraw QueueMutationAction = "withdraw"
)

type QueueMutationRequest struct {
	Action                                           QueueMutationAction
	QueuedSubmissionID, ClientUserMessageID, Message string
	Retry                                            bool
}

type SendOutcome string

const (
	Accepted     SendOutcome = "accepted"
	Pending      SendOutcome = "pending"
	NotSubmitted SendOutcome = "not_submitted"
	Unknown      SendOutcome = "unknown"
)

// SendResult describes admission, not completion of model or tool execution.
// Retryable has meaning only with positively proved NotSubmitted.
type SendResult struct {
	Outcome   SendOutcome
	Receipt   SendReceipt
	Retryable bool
}
