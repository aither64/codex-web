package conversation

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
)

// NewHandler retains the Codex embedding API and adapts it to common dispatch.
func NewHandler(options Options) (*Handler, error) {
	if options.Resolver == nil {
		return nil, errors.New("conversation resolver is required")
	}
	handler, err := NewBackendHandler(BackendOptions{
		Resolver: BackendResolverFunc(func(ctx context.Context, request ResolveRequest) (BackendTarget, error) {
			target, err := options.Resolver.ResolveConversation(ctx, request)
			return adaptLegacyTarget(target), err
		}),
		AllowedOrigins: options.AllowedOrigins, BasePath: options.BasePath,
		MaxBodyBytes: options.MaxBodyBytes, MaxMessageBytes: options.MaxMessageBytes,
		OperationTimeout: options.OperationTimeout, Shutdown: options.Shutdown, Logger: options.Logger,
	})
	if err != nil {
		return nil, err
	}
	handler.pageCursorMinBytes = 32
	handler.pageCursorMaxBytes = 32
	handler.pageQueryMaxBytes = 256
	return handler, nil
}

// BackendResolver resolves application authorization and trusted adapter routing
// independently for every request. Browser input never selects native authority.
type BackendResolver interface {
	ResolveBackend(context.Context, ResolveRequest) (BackendTarget, error)
}

type BackendResolverFunc func(context.Context, ResolveRequest) (BackendTarget, error)

func (fn BackendResolverFunc) ResolveBackend(ctx context.Context, request ResolveRequest) (BackendTarget, error) {
	return fn(ctx, request)
}

// BackendTarget separates supported operations from authorization grants.
// Identity and every provider are trusted application values. Release runs after
// the request, including the lifetime of an event stream.
// A target for deliveries uses a local-scope verifier and a separate admission
// lock: neither may wait for native execution. Its provider owns fresh effect
// admission later. This exception grants local storage authority only.
type BackendTarget struct {
	CurrentSettings func(context.Context) (backend.Settings, error)
	// LookupSend is an explicit grant to passively reconcile retry:true text-only
	// message requests. Its presence owns plain-mode retries and never
	// authorizes a fresh send or fallback to Operations.Send.
	LookupSend func(context.Context, backend.Identity, backend.SendRequest) (backend.SendResult, error)
	// LookupDelivery reconciles only retry:true text-only followUp or steer
	// attempts. It uses the original selection and never calls Sender.
	LookupDelivery func(context.Context, backend.Identity, backend.SendRequest) (backend.SendResult, error)
	// LookupQueueMutation reconciles an original edit or withdrawal without
	// reading the current queue or authorizing a fresh mutation.
	LookupQueueMutation func(context.Context, backend.Identity, backend.QueueMutationRequest) (backend.SendResult, error)
	// LookupSendAttachments extends LookupSend to an independently authorized
	// original file attempt. It receives the ordered original IDs and caption
	// without preparing files. The adapter verifies its saved selection and
	// reads only the original receipt; it never reclaims or hashes payloads.
	LookupSendAttachments func(context.Context, backend.Identity, backend.SendRequest, []string) (backend.SendResult, error)
	// PresentGoalField is an independently authorized, request-scoped
	// projection of one literal directory field. Its presence never grants a
	// directory read, and nil is a valid projected blocker or wait value.
	PresentGoalField func(context.Context, backend.Identity, backend.GoalDirectoryScope, string, backend.GoalDirectoryField, *string) (*string, error)
	// Set only by the legacy constructor for its historical attachment-free
	// queue reconciliation no-op. It never advertises native completion support.
	legacyQueueReconcile bool
	Identity             backend.Identity
	Operations           backend.Operations
	Capabilities         Capabilities
	MutationLock         MutationLocker
	Release              func()
	ModelCatalog         func(context.Context) ([]backend.Model, error)
	Attachments          backend.AttachmentPreparer
	TransformTranscript  func(*backend.Transcript)
	PresentTranscript    func(*backend.Transcript)
	Retry                RetryProvider
	RetryActivity        RetryActivityProvider
}

// BackendOptions has the same HTTP policy as Options, with a neutral resolver.
type BackendOptions struct {
	Resolver         BackendResolver
	AllowedOrigins   []string
	BasePath         string
	MaxBodyBytes     int64
	MaxMessageBytes  int
	OperationTimeout time.Duration
	Shutdown         <-chan struct{}
	Logger           *log.Logger
}

func (target BackendTarget) models(ctx context.Context) ([]backend.Model, error) {
	if target.ModelCatalog != nil {
		return target.ModelCatalog(ctx)
	}
	return target.Operations.Settings.Models(ctx, target.Identity)
}
