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

func workerProviderChangeFixture(t *testing.T, body string) backend.WorkerProviderChange {
	t.Helper()
	var change backend.WorkerProviderChange
	if err := json.Unmarshal([]byte(body), &change); err != nil {
		t.Fatal(err)
	}
	return change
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

func TestWorkerProviderExplicitOnlyState(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "neutral", true: "legacy"}[legacy], func(t *testing.T) {
			h, p, _, _ := workerProviderHandler(t, legacy)
			p.state = backend.WorkerProviderState{Revision: "rev:explicit", ProviderID: "subscription",
				DefaultProviderID: "", Inherited: false, Model: "target", ReasoningEffort: "xhigh"}
			w := providerHTTP(h, http.MethodGet, "worker-provider", "")
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"defaultProviderId":""`) ||
				!strings.Contains(w.Body.String(), `"choices":[]`) {
				t.Fatalf("explicit-only read = %d %s", w.Code, w.Body.String())
			}
			if w := providerHTTP(h, http.MethodGet, "worker-provider/models?providerId=subscription", ""); w.Code != http.StatusOK || p.modelFor != "subscription" {
				t.Fatalf("explicit-only catalog = %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestWorkerProviderReadOnlyObservations(t *testing.T) {
	h, fixture, _, _ := workerProviderHandler(t, false)
	fixture.state.Observations = &backend.WorkerProviderObservations{
		Profiles: []backend.WorkerProviderProfileObservation{{ProviderID: "shared", State: "key_readable"}},
		LastCompleted: &backend.WorkerProviderCompletedRoute{
			ProviderID: "subscription", Model: "old", ReasoningEffort: "high", Fallback: true,
		},
	}
	w := providerHTTP(h, http.MethodGet, "worker-provider", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"fallback":null`) ||
		!strings.Contains(w.Body.String(), `"lastCompleted":{"providerId":"subscription"`) {
		t.Fatalf("read observations = %d %s", w.Code, w.Body.String())
	}
	id := "subscription"
	receipt := backend.WorkerProviderOperation{
		OperationID: providerAttempt, State: "completed", Applied: &fixture.state,
		Requested: backend.WorkerProviderChange{OperationID: providerAttempt, ExpectedRevision: "rev:one", ProviderID: &id},
	}
	if validWorkerProviderOperation(receipt, providerAttempt) {
		t.Fatal("operation receipt included passive observations")
	}
	fixture.state.Observations.Profiles[0].State = "raw-provider-error"
	if got := providerHTTP(h, http.MethodGet, "worker-provider", ""); got.Code == http.StatusOK {
		t.Fatal("read accepted an unrecognized profile status")
	}
}

func TestWorkerProviderExplicitOnlyStateRejectsContradictions(t *testing.T) {
	base := backend.WorkerProviderState{Revision: "rev:explicit", ProviderID: "subscription",
		DefaultProviderID: "", Model: "target", ReasoningEffort: "xhigh"}
	tests := map[string]func(*backend.WorkerProviderState){
		"inherited":        func(state *backend.WorkerProviderState) { state.Inherited = true },
		"missing provider": func(state *backend.WorkerProviderState) { state.ProviderID = "" },
		"missing model":    func(state *backend.WorkerProviderState) { state.Model = "" },
		"missing effort":   func(state *backend.WorkerProviderState) { state.ReasoningEffort = "" },
		"duplicate choice": func(state *backend.WorkerProviderState) {
			state.Choices = []backend.ProviderChoice{{ID: "subscription", Label: "One"}, {ID: "subscription", Label: "Two"}}
		},
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			for _, legacy := range []bool{false, true} {
				h, p, _, _ := workerProviderHandler(t, legacy)
				p.state = base
				change(&p.state)
				if w := providerHTTP(h, http.MethodGet, "worker-provider", ""); w.Code != http.StatusServiceUnavailable {
					t.Fatalf("legacy=%t contradictory state = %d %s", legacy, w.Code, w.Body.String())
				}
			}
		})
	}
	// Nonempty defaults retain the established unknown-settings contract.
	for _, legacy := range []bool{false, true} {
		h, p, _, _ := workerProviderHandler(t, legacy)
		p.state.Model, p.state.ReasoningEffort = "", ""
		if w := providerHTTP(h, http.MethodGet, "worker-provider", ""); w.Code != http.StatusOK {
			t.Fatalf("legacy=%t nonempty default rejected unknown settings: %d %s", legacy, w.Code, w.Body.String())
		}
	}
}

func TestWorkerProviderExplicitOnlyCompletedReceipt(t *testing.T) {
	matching := `{"operationId":"` + providerAttempt + `","expectedRevision":"rev:one","providerId":"subscription","model":"target","reasoningEffort":"xhigh"}`
	omitted := `{"operationId":"` + providerAttempt + `","expectedRevision":"rev:one","providerId":"subscription"}`
	noOp := `{"operationId":"` + providerAttempt + `","expectedRevision":"rev:one","providerId":"shared"}`
	for name, fixture := range map[string]struct {
		body    string
		applied backend.WorkerProviderState
	}{
		"matching":            {matching, backend.WorkerProviderState{Revision: "rev:two", ProviderID: "subscription", Model: "target", ReasoningEffort: "xhigh"}},
		"omitted settings":    {omitted, backend.WorkerProviderState{Revision: "rev:two", ProviderID: "subscription", Model: "target", ReasoningEffort: "xhigh"}},
		"same revision no-op": {noOp, backend.WorkerProviderState{Revision: "rev:one", ProviderID: "shared", Model: "old", ReasoningEffort: "xhigh"}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, legacy := range []bool{false, true} {
				h, p, _, _ := workerProviderHandler(t, legacy)
				applied := fixture.applied
				applied.DefaultProviderID, applied.Inherited = "", false
				change := workerProviderChangeFixture(t, fixture.body)
				p.operation = &backend.WorkerProviderOperation{OperationID: providerAttempt, State: "completed", Requested: change, Applied: &applied}
				for _, call := range []struct{ method, route, body string }{
					{http.MethodPost, "worker-provider", fixture.body},
					{http.MethodGet, "worker-provider/operation?operationId=" + providerAttempt, ""},
				} {
					w := providerHTTP(h, call.method, call.route, call.body)
					if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"defaultProviderId":""`) || p.effects != 0 {
						t.Fatalf("legacy=%t %s explicit receipt = %d %s", legacy, call.method, w.Code, w.Body.String())
					}
				}
			}
		})
	}
}

func TestWorkerProviderExplicitOnlyCompletedReceiptRejectsContradictions(t *testing.T) {
	for name, body := range map[string]string{
		"inherit":           `{"operationId":"` + providerAttempt + `","expectedRevision":"rev:one","inherit":true}`,
		"provider mismatch": `{"operationId":"` + providerAttempt + `","expectedRevision":"rev:one","providerId":"shared"}`,
		"model mismatch":    `{"operationId":"` + providerAttempt + `","expectedRevision":"rev:one","providerId":"subscription","model":"other"}`,
		"effort mismatch":   `{"operationId":"` + providerAttempt + `","expectedRevision":"rev:one","providerId":"subscription","reasoningEffort":"low"}`,
	} {
		t.Run(name, func(t *testing.T) {
			for _, legacy := range []bool{false, true} {
				h, p, _, _ := workerProviderHandler(t, legacy)
				change := workerProviderChangeFixture(t, body)
				applied := backend.WorkerProviderState{Revision: "rev:two", ProviderID: "subscription",
					DefaultProviderID: "", Model: "target", ReasoningEffort: "xhigh"}
				p.operation = &backend.WorkerProviderOperation{OperationID: providerAttempt, State: "completed", Requested: change, Applied: &applied}
				for _, call := range []struct{ method, route, body string }{
					{http.MethodPost, "worker-provider", body},
					{http.MethodGet, "worker-provider/operation?operationId=" + providerAttempt, ""},
				} {
					if w := providerHTTP(h, call.method, call.route, call.body); w.Code != http.StatusServiceUnavailable || p.effects != 0 {
						t.Fatalf("legacy=%t %s contradiction = %d %s", legacy, call.method, w.Code, w.Body.String())
					}
				}
			}
		})
	}
	// Preserve the existing shared allowance for a failed operation that still
	// reports a committed destination. The private adapter is stricter and does
	// not emit Applied for this state.
	h, p, _, _ := workerProviderHandler(t, false)
	body := `{"operationId":"` + providerAttempt + `","expectedRevision":"rev:one","providerId":"shared"}`
	change := workerProviderChangeFixture(t, body)
	applied := backend.WorkerProviderState{Revision: "rev:two", ProviderID: "subscription",
		DefaultProviderID: "", Model: "target", ReasoningEffort: "xhigh"}
	p.operation = &backend.WorkerProviderOperation{OperationID: providerAttempt, State: "failed", Requested: change, Applied: &applied}
	if w := providerHTTP(h, http.MethodGet, "worker-provider/operation?operationId="+providerAttempt, ""); w.Code != http.StatusOK {
		t.Fatalf("failed committed destination lost existing allowance: %d %s", w.Code, w.Body.String())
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
