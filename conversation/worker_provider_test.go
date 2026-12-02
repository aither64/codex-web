package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
)

const providerAttempt = "64a12fe8-b82a-4cb7-b777-dab94b7eb8c7"

// The same application-owned operation runs through the neutral and legacy
// constructors. It deliberately keeps dedup/CAS at the adapter, not the handler.
type workerProviderFixture struct {
	seen      []backend.Identity
	state     backend.WorkerProviderState
	operation *backend.WorkerProviderOperation
	modelFor  string
	err       error
	badResult bool
	effects   int
}

func (p *workerProviderFixture) Verify(context.Context, backend.Identity) error { return nil }
func (p *workerProviderFixture) ReadWorkerProvider(_ context.Context, id backend.Identity) (backend.WorkerProviderState, error) {
	p.seen = append(p.seen, id)
	return p.state, p.err
}
func (p *workerProviderFixture) WorkerProviderModels(_ context.Context, id backend.Identity, provider string) ([]backend.Model, error) {
	p.seen = append(p.seen, id)
	p.modelFor = provider
	return []backend.Model{{Model: "target", SupportedReasoningEfforts: []backend.ReasoningEffortOption{{ReasoningEffort: "xhigh"}}}}, p.err
}
func (p *workerProviderFixture) ChangeWorkerProvider(_ context.Context, id backend.Identity, change backend.WorkerProviderChange) (backend.WorkerProviderOperation, error) {
	p.seen = append(p.seen, id)
	if p.err != nil {
		return backend.WorkerProviderOperation{}, p.err
	}
	if p.operation != nil {
		if !reflect.DeepEqual(p.operation.Requested, change) {
			return backend.WorkerProviderOperation{}, &backend.WorkerProviderError{Code: "operation_conflict"}
		}
		return *p.operation, nil
	}
	if change.ExpectedRevision != p.state.Revision {
		return backend.WorkerProviderOperation{}, &backend.WorkerProviderError{Code: "stale_revision"}
	}
	p.effects++
	op := backend.WorkerProviderOperation{OperationID: change.OperationID, State: "waiting", Requested: change}
	if p.badResult {
		op.State = "completed" // Missing confirmed projection must fail closed.
	}
	p.operation = &op
	return op, nil
}
func (p *workerProviderFixture) ReadWorkerProviderOperation(_ context.Context, id backend.Identity, op string) (backend.WorkerProviderOperation, error) {
	p.seen = append(p.seen, id)
	if p.err != nil {
		return backend.WorkerProviderOperation{}, p.err
	}
	if p.operation == nil || p.operation.OperationID != op {
		return backend.WorkerProviderOperation{}, &backend.WorkerProviderError{Code: "operation_not_found"}
	}
	return *p.operation, nil
}

func workerProviderHandler(t *testing.T, legacy bool) (*Handler, *workerProviderFixture, *Capabilities, backend.Identity) {
	t.Helper()
	p := &workerProviderFixture{state: backend.WorkerProviderState{Revision: "rev:one", ProviderID: "shared", DefaultProviderID: "shared", Inherited: true, Model: "old", ReasoningEffort: "xhigh", Choices: []backend.ProviderChoice{{ID: "shared", Label: "Shared"}, {ID: "subscription", Label: "Subscription"}}}}
	capabilities := &Capabilities{WorkerProvider: true}
	lock := NewMutationLock()
	id := backend.Identity{BackendID: "fixture", ScopeKey: "original-worker", ConversationID: "native-private", Directory: "/trusted", Generation: "generation"}
	var handler *Handler
	var err error
	if legacy {
		id = backend.Identity{BackendID: "codex", ScopeKey: "native-private", ConversationID: "native-private", Directory: "/trusted"}
		handler, err = NewHandler(Options{AllowedOrigins: []string{"https://portal.test"}, Logger: log.New(io.Discard, "", 0), Resolver: ResolverFunc(func(_ context.Context, request ResolveRequest) (Target, error) {
			if request.ID != "opaque-worker" {
				return Target{}, errors.New("denied")
			}
			return Target{Client: &fakeClient{}, ThreadID: id.ConversationID, Directory: id.Directory, WorkerProvider: p, Capabilities: *capabilities, MutationLock: lock}, nil
		})})
	} else {
		handler, err = NewBackendHandler(BackendOptions{AllowedOrigins: []string{"https://portal.test"}, Logger: log.New(io.Discard, "", 0), Resolver: BackendResolverFunc(func(_ context.Context, request ResolveRequest) (BackendTarget, error) {
			if request.ID != "opaque-worker" {
				return BackendTarget{}, errors.New("denied")
			}
			return BackendTarget{Identity: id, Operations: backend.Operations{Verify: p, WorkerProvider: p}, Capabilities: *capabilities, MutationLock: lock}, nil
		})})
	}
	if err != nil {
		t.Fatal(err)
	}
	return handler, p, capabilities, id
}

func providerHTTP(h http.Handler, method, route, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/codex/conversations/opaque-worker/"+route, strings.NewReader(body))
	r.Header.Set("Origin", "https://portal.test")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestWorkerProviderSharedConsumer(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "neutral", true: "legacy"}[legacy], func(t *testing.T) {
			h, p, caps, id := workerProviderHandler(t, legacy)
			read := providerHTTP(h, "GET", "worker-provider", "")
			if read.Code != 200 || strings.Contains(read.Body.String(), "native-private") || strings.Contains(read.Body.String(), "/trusted") {
				t.Fatal(read.Code, read.Body.String())
			}
			if w := providerHTTP(h, "GET", "worker-provider/models?providerId=subscription", ""); w.Code != 200 || p.modelFor != "subscription" {
				t.Fatal(w.Code, w.Body.String())
			}
			body := `{"operationId":"` + providerAttempt + `","expectedRevision":"rev:one","providerId":"subscription","model":"target"}`
			if w := providerHTTP(h, "POST", "worker-provider", body); w.Code != 202 || p.operation.Requested.ReasoningEffort != nil {
				t.Fatal("omitted effort must be preserved", w.Code, w.Body.String())
			}
			// Simulate commit/projection and a changed native identity/revision.
			p.state.Revision, p.state.ProviderID, p.state.Model = "rev:two", "subscription", "target"
			p.operation.State, p.operation.Applied = "completed", &p.state
			for _, call := range []struct{ method, route, body string }{{"POST", "worker-provider", body}, {"GET", "worker-provider/operation?operationId=" + providerAttempt, ""}} {
				w := providerHTTP(h, call.method, call.route, call.body)
				if w.Code != 200 || !strings.Contains(w.Body.String(), `"applied"`) || p.effects != 1 {
					t.Fatal("original operation was not reconciled", w.Code, w.Body.String(), p.effects)
				}
			}
			if w := providerHTTP(h, "POST", "worker-provider", strings.Replace(body, `"target"`, `"changed"`, 1)); w.Code != 409 || !strings.Contains(w.Body.String(), "operation_conflict") {
				t.Fatal("changed intent reused receipt", w.Code, w.Body.String())
			}
			for _, seen := range p.seen {
				if seen != id {
					t.Fatal("browser selected native identity", seen)
				}
			}
			before := len(p.seen)
			caps.WorkerProvider = false
			if w := providerHTTP(h, "POST", "worker-provider", body); w.Code != 403 || len(p.seen) != before {
				t.Fatal("duplicate lookup bypassed current authorization", w.Code)
			}
		})
	}
}

func TestWorkerProviderInvalidInputAndDispositions(t *testing.T) {
	base := `{"operationId":"` + providerAttempt + `","expectedRevision":"rev:one","inherit":true}`
	for _, body := range []string{
		`{}`, strings.Replace(base, providerAttempt, "native-id", 1), strings.Replace(base, "rev:one", "", 1),
		strings.Replace(base, `"inherit":true`, `"inherit":false`, 1),
		strings.Replace(base, `"inherit":true`, `"inherit":true,"providerId":"shared"`, 1),
		strings.Replace(base, `"inherit":true`, `"inherit":true,"model":""`, 1),
		strings.Replace(base, `"inherit":true`, `"inherit":true,"model":null`, 1),
		strings.Replace(base, `"inherit":true`, `"inherit":true,"providerId":null`, 1),
		strings.Replace(base, `"inherit":true`, `"inherit":true,"reasoningEffort":" "`, 1),
		strings.Replace(base, `"inherit":true`, `"inherit":true,"threadId":"native"`, 1),
	} {
		h, p, _, _ := workerProviderHandler(t, false)
		if w := providerHTTP(h, "POST", "worker-provider", body); w.Code != 400 || len(p.seen) != 0 {
			t.Fatal("invalid intent dispatched", body, w.Code)
		}
	}
	for _, legacy := range []bool{false, true} {
		h, p, _, _ := workerProviderHandler(t, legacy)
		resolve := h.resolver
		h.resolver = BackendResolverFunc(func(ctx context.Context, req ResolveRequest) (BackendTarget, error) {
			target, err := resolve.ResolveBackend(ctx, req)
			target.Operations.WorkerProvider = nil
			return target, err
		})
		if w := providerHTTP(h, "POST", "worker-provider", base); w.Code != 501 || p.effects != 0 {
			t.Fatal("unsupported backend mutated", legacy, w.Code)
		}
	}
	for code, status := range map[string]int{"stale_revision": 409, "operation_conflict": 409, "invalid_target": 400, "operation_not_found": 404, "provider_unavailable": 503, "unknown": 503} {
		h, p, _, _ := workerProviderHandler(t, false)
		p.err = &backend.WorkerProviderError{Code: code, Err: errors.New("private endpoint credential")}
		w := providerHTTP(h, "POST", "worker-provider", base)
		if w.Code != status || strings.Contains(w.Body.String(), "private") || p.effects != 0 {
			t.Fatal(code, w.Code, w.Body.String())
		}
	}
	h, p, _, _ := workerProviderHandler(t, false)
	p.badResult = true
	if w := providerHTTP(h, "POST", "worker-provider", base); w.Code != 503 {
		t.Fatal("unconfirmed completion accepted", w.Code, w.Body.String())
	}
	for _, route := range []string{"worker-provider?socket=untrusted", "worker-provider/models?providerId=a&providerId=b", "worker-provider/operation?operationId=" + providerAttempt + "&threadId=native"} {
		if w := providerHTTP(h, "GET", route, ""); w.Code != 400 {
			t.Fatal(route, w.Code)
		}
	}
}

func TestWorkerProviderSupportOriginAndCancellation(t *testing.T) {
	h, p, _, _ := workerProviderHandler(t, false)
	resolve := h.resolver
	h.resolver = BackendResolverFunc(func(ctx context.Context, req ResolveRequest) (BackendTarget, error) {
		target, err := resolve.ResolveBackend(ctx, req)
		target.Operations.WorkerProvider = nil
		return target, err
	})
	if w := providerHTTP(h, "GET", "worker-provider", ""); w.Code != 501 || !strings.Contains(w.Body.String(), "worker_provider_unsupported") || len(p.seen) != 0 {
		t.Fatal("unsupported operation substituted", w.Code, w.Body.String())
	}
	r := httptest.NewRequest("POST", "/codex/conversations/opaque-worker/worker-provider", strings.NewReader(`{}`))
	r.Header.Set("Origin", "https://other.test")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 || len(p.seen) != 0 {
		t.Fatal("origin bypass")
	}
	// Adapter observations retain request cancellation rather than creating a
	// background operation simply because a browser disconnected.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r = httptest.NewRequest("GET", "/codex/conversations/opaque-worker/worker-provider", nil).WithContext(ctx)
	h.resolver = BackendResolverFunc(func(ctx context.Context, _ ResolveRequest) (BackendTarget, error) {
		return BackendTarget{}, ctx.Err()
	})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
	var payload map[string]any
	if json.Unmarshal(w.Body.Bytes(), &payload) != nil {
		t.Fatal("invalid error response")
	}
}
