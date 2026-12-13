package conversation_test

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

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
)

// This backend fixture deliberately imports no native client, types or transport.
type independentBackend struct {
	identities  []backend.Identity
	sends       []backend.SendRequest
	commands    []string
	result      backend.SendResult
	err         error
	wrongPage   bool
	tooManyPage bool
	pageCursor  backend.HistoryCursor
	pageErr     error
	preview     *backend.AssistantPreview
}

func (b *independentBackend) Verify(_ context.Context, id backend.Identity) error {
	b.identities = append(b.identities, id)
	if id.ScopeKey != "member-incarnation" || id.Directory != "/trusted" {
		return errors.New("wrong authority")
	}
	return nil
}
func (b *independentBackend) Read(_ context.Context, id backend.Identity) (backend.Transcript, error) {
	return backend.Transcript{ThreadID: id.ConversationID, Status: "idle", Entries: []backend.TranscriptEntry{{Kind: "agentMessage", Text: "hello"}}}, nil
}
func (b *independentBackend) ReadPage(ctx context.Context, id backend.Identity, cursor backend.HistoryCursor) (backend.TranscriptPage, error) {
	b.pageCursor = cursor
	if b.pageErr != nil {
		return backend.TranscriptPage{}, b.pageErr
	}
	value, _ := b.Read(ctx, id)
	if b.wrongPage {
		value.ThreadID = "other"
	}
	if b.tooManyPage {
		value.Entries = make([]backend.TranscriptEntry, 101)
	}
	return backend.TranscriptPage{Transcript: value, AssistantPreview: b.preview}, nil
}
func (b *independentBackend) Pending(context.Context, backend.Identity) ([]backend.Prompt, error) {
	return nil, nil
}
func (b *independentBackend) Send(_ context.Context, _ backend.Identity, request backend.SendRequest) (backend.SendResult, error) {
	b.sends = append(b.sends, request)
	return b.result, b.err
}
func (b *independentBackend) Acknowledge(_ context.Context, _ backend.Identity, acks []backend.SendAcknowledgement) ([]string, error) {
	ids := make([]string, len(acks))
	for i, ack := range acks {
		ids[i] = ack.ClientUserMessageID
	}
	return ids, nil
}
func (b *independentBackend) ListQueue(context.Context, backend.Identity) ([]backend.QueueEntry, error) {
	return nil, nil
}
func (b *independentBackend) Queue(_ context.Context, _ backend.Identity, request backend.QueueRequest) (backend.QueueEntry, error) {
	b.commands = append(b.commands, "queue")
	return backend.QueueEntry{ID: "entry", Text: request.Message, ClientUserMessageID: request.ClientUserMessageID}, nil
}
func (b *independentBackend) Delete(context.Context, backend.Identity, string) error {
	b.commands = append(b.commands, "delete")
	return nil
}
func (b *independentBackend) Start(context.Context, backend.Identity, string) error {
	b.commands = append(b.commands, "start")
	return nil
}
func (b *independentBackend) DeleteWithCompletion(_ context.Context, _ backend.Identity, entry string, complete func() error) error {
	b.commands = append(b.commands, "delete-complete")
	return complete()
}
func (b *independentBackend) ReconcileDeletions(_ context.Context, _ backend.Identity, complete func(string) error) error {
	b.commands = append(b.commands, "reconcile")
	return complete("entry")
}
func (b *independentBackend) Interrupt(context.Context, backend.Identity) error {
	b.commands = append(b.commands, "interrupt")
	return nil
}
func (b *independentBackend) Models(context.Context, backend.Identity) ([]backend.Model, error) {
	return []backend.Model{{Model: "model", SupportedReasoningEfforts: []backend.ReasoningEffortOption{{ReasoningEffort: "high"}}}}, nil
}
func (b *independentBackend) Modes(context.Context, backend.Identity) ([]backend.CollaborationMode, error) {
	return []backend.CollaborationMode{{Name: "Default", Mode: "default"}}, nil
}
func (b *independentBackend) Update(_ context.Context, _ backend.Identity, update backend.SettingsUpdate) (backend.Settings, error) {
	b.commands = append(b.commands, "settings")
	return backend.Settings{Model: *update.Model, ReasoningEffort: *update.ReasoningEffort}, nil
}
func (b *independentBackend) Respond(context.Context, backend.Identity, backend.PromptResponse) error {
	b.commands = append(b.commands, "respond")
	return nil
}
func (b *independentBackend) Subscribe(context.Context, backend.Identity) (<-chan struct{}, func(), error) {
	events := make(chan struct{})
	close(events)
	return events, func() {}, nil
}
func (b *independentBackend) PendingRevision(backend.Identity) uint64 { return 7 }
func (b *independentBackend) ReadActivity(_ context.Context, id backend.Identity) (backend.ActivitySnapshot, error) {
	return backend.ActivitySnapshot{ThreadID: id.ConversationID}, nil
}

func neutralFixture(t *testing.T) (*conversation.Handler, *independentBackend, *conversation.BackendTarget, *int) {
	t.Helper()
	b := &independentBackend{result: backend.SendResult{Outcome: backend.Accepted, Receipt: backend.SendReceipt{TurnID: "turn", ClientUserMessageID: attempt}}}
	releases := new(int)
	target := &conversation.BackendTarget{
		Identity:     backend.Identity{BackendID: "fixture", ScopeKey: "member-incarnation", ConversationID: "opaque-native", Directory: "/trusted", Generation: "one"},
		Operations:   backend.Operations{Verify: b, Read: b, Page: b, Pending: b, Send: b, Acknowledge: b, QueueRead: b, QueueWrite: b, QueueCompletion: b, Interrupt: b, Settings: b, Respond: b, Watch: b, PendingRevision: b, Activity: b},
		Capabilities: conversation.Capabilities{Read: true, Pending: true, Send: true, QueueRead: true, Queue: true, Interrupt: true, Settings: true, Respond: true, EventStream: true},
		MutationLock: conversation.NewMutationLock(), Release: func() { *releases++ },
	}
	handler, err := conversation.NewBackendHandler(conversation.BackendOptions{AllowedOrigins: []string{"https://portal.test"}, Logger: log.New(io.Discard, "", 0), Resolver: conversation.BackendResolverFunc(func(_ context.Context, request conversation.ResolveRequest) (conversation.BackendTarget, error) {
		if request.ID != "application-id" {
			return conversation.BackendTarget{}, errors.New("denied")
		}
		return *target, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	return handler, b, target, releases
}

const attempt = "2a0e3d66-f923-4c79-bde5-c25c1edfd02b"

type scopedProviderFixture struct {
	result backend.ProviderInfo
	seen   []backend.Identity
}

func (p *scopedProviderFixture) ReadProvider(_ context.Context, id backend.Identity) (backend.ProviderInfo, error) {
	p.seen = append(p.seen, id)
	return p.result, nil
}

func TestNeutralProviderReadPreservesIdentityWithoutUsage(t *testing.T) {
	h, b, target, releases := neutralFixture(t)
	p := &scopedProviderFixture{result: backend.ProviderInfo{
		ThreadID: target.Identity.ConversationID, Generation: target.Identity.Generation,
		ProviderID: "route", ProviderLabel: "Fixture route", AccountRef: "member-account",
		Usage: backend.ProviderUsage{State: "unavailable", Reason: "metrics_unavailable"},
	}}
	target.Operations.ProviderInfo = p
	response := callNeutral(h, http.MethodGet, "provider", "")
	if response.Code != http.StatusOK || len(p.seen) != 1 || p.seen[0] != target.Identity || *releases != 1 || len(b.commands) != 0 || len(b.sends) != 0 {
		t.Fatalf("scoped read failed: status=%d", response.Code)
	}
	var info backend.ProviderInfo
	if err := json.Unmarshal(response.Body.Bytes(), &info); err != nil || info.ProviderID != "route" || info.AccountRef != "member-account" || info.Usage.State != "unavailable" || info.Usage.Metrics != nil {
		t.Fatal("quota failure discarded provider identity")
	}
	for _, field := range []string{"token", "endpoint", "directory", "scopeKey"} {
		if strings.Contains(response.Body.String(), field) {
			t.Fatalf("response contains private field %q", field)
		}
	}
}

func TestNeutralProviderCreditsPreserveReportedValues(t *testing.T) {
	finite, zero := "17.25", "0"
	for _, tc := range []struct {
		name    string
		credits *backend.ProviderCredits
	}{
		{"finite", &backend.ProviderCredits{HasCredits: true, Balance: &finite}},
		{"zero_false_flag", &backend.ProviderCredits{Balance: &zero}},
		{"unlimited", &backend.ProviderCredits{HasCredits: true, Unlimited: true}},
		{"balance_not_reported", &backend.ProviderCredits{HasCredits: true}},
		{"absent", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, b, target, _ := neutralFixture(t)
			p := &scopedProviderFixture{result: backend.ProviderInfo{ThreadID: target.Identity.ConversationID, Generation: target.Identity.Generation,
				Usage: backend.ProviderUsage{State: "available", Metrics: &backend.ProviderMetrics{Credits: tc.credits}}}}
			target.Operations.ProviderInfo = p
			response := callNeutral(h, http.MethodGet, "provider", "")
			var got backend.ProviderInfo
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &got) != nil || got.ThreadID != target.Identity.ConversationID || got.Generation != target.Identity.Generation || got.Usage.State != "available" || got.Usage.Metrics == nil || !reflect.DeepEqual(got.Usage.Metrics.Credits, tc.credits) || len(b.commands)+len(b.sends) != 0 {
				t.Fatal("provider credit contract lost identity or reported values")
			}
			if strings.Contains(response.Body.String(), `"credits"`) != (tc.credits != nil) {
				t.Fatal("absent credit snapshot became a reported value")
			}
		})
	}
}

func TestNeutralProviderReadRequiresCapabilityAndMatchingScope(t *testing.T) {
	for _, mode := range []string{"unsupported", "no-read", "post", "thread", "generation"} {
		t.Run(mode, func(t *testing.T) {
			h, b, target, _ := neutralFixture(t)
			p := &scopedProviderFixture{result: backend.ProviderInfo{ThreadID: target.Identity.ConversationID, Generation: target.Identity.Generation}}
			target.Operations.ProviderInfo = p
			method := http.MethodGet
			switch mode {
			case "unsupported":
				target.Operations.ProviderInfo = nil
			case "no-read":
				target.Capabilities.Read = false
			case "post":
				method = http.MethodPost
			case "thread":
				p.result.ThreadID = "another-thread"
			case "generation":
				p.result.Generation = "another-generation"
			}
			response := callNeutral(h, method, "provider", "")
			if response.Code == http.StatusOK || len(b.commands) != 0 || len(b.sends) != 0 {
				t.Fatalf("invalid provider read accepted: %d", response.Code)
			}
			if (mode == "unsupported" || mode == "no-read" || mode == "post") && len(p.seen) != 0 {
				t.Fatal("unsupported operation invoked the provider")
			}
		})
	}
}

func TestNeutralHistoryCursorBoundsAndDispositions(t *testing.T) {
	for _, fixture := range []struct {
		name, query, cursor string
		status              int
	}{
		{"newest", "", "", 200},
		{"short opaque", "?cursor=A_-9", "A_-9", 200},
		{"maximum", "?cursor=" + strings.Repeat("A", 5462), strings.Repeat("A", 5462), 200},
		{"maximum escaped raw", "?cursor=" + strings.Repeat("%41", 5462), strings.Repeat("A", 5462), 200},
		{"raw over limit", "?cursor=" + strings.Repeat("%41", 5462) + "&", "", 400},
		{"decoded over limit", "?cursor=" + strings.Repeat("A", 5463), "", 400},
		{"empty", "?cursor=", "", 400},
		{"duplicate", "?cursor=A&cursor=B", "", 400},
		{"unknown", "?other=A", "", 400},
		{"extra", "?cursor=A&other=B", "", 400},
		{"bad escape", "?cursor=%GG", "", 400},
		{"bad alphabet", "?cursor=A%2FB", "", 400},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			handler, b, _, _ := neutralFixture(t)
			response := callNeutral(handler, "GET", "thread/page"+fixture.query, "")
			if response.Code != fixture.status || string(b.pageCursor) != fixture.cursor {
				t.Fatalf("status=%d cursor=%q body=%s", response.Code, b.pageCursor, response.Body.String())
			}
			if response.Code == 400 && !strings.Contains(response.Body.String(), `"code":"transcript_cursor_invalid"`) {
				t.Fatal(response.Body.String())
			}
		})
	}
	for code, status := range map[string]int{"transcript_cursor_invalid": 400, "transcript_cursor_expired": 409, "transcript_reset_required": 409} {
		handler, b, _, _ := neutralFixture(t)
		b.pageErr = &backend.CursorError{Code: code}
		response := callNeutral(handler, "GET", "thread/page?cursor=valid_opaque", "")
		if response.Code != status || !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
			t.Fatal(response.Code, response.Body.String())
		}
	}
}

func TestNeutralAssistantPreviewNewestOnly(t *testing.T) {
	handler, b, target, releases := neutralFixture(t)
	var presentedPreviews int
	target.PresentTranscript = func(transcript *backend.Transcript) {
		if len(transcript.Entries) != 1 {
			t.Fatal("preview and durable transcript were presented together")
		}
		entry := &transcript.Entries[0]
		if entry.Text == "hello" {
			entry.HTML = "<p>hello</p>"
			return
		}
		if entry.Kind != "agentMessage" || entry.ItemID != "response/0" || entry.TurnID != "" ||
			entry.Text != "<marked>plain</marked>…" {
			t.Fatalf("unexpected preview presentation input: %#v", entry)
		}
		presentedPreviews++
		entry.HTML = "<p>plain…</p>"
	}
	read := func(route string, want *backend.AssistantPreview) {
		t.Helper()
		response := callNeutral(handler, http.MethodGet, route, "")
		var page backend.TranscriptPage
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &page) != nil ||
			!reflect.DeepEqual(page.AssistantPreview, want) ||
			(len(page.Entries) != 1 || page.Entries[0].HTML != "<p>hello</p>") {
			t.Fatalf("unexpected page: %d %s", response.Code, response.Body.String())
		}
		if response.Header().Get("Cache-Control") != "no-store" ||
			strings.Contains(response.Body.String(), `"assistantPreview":`) != (want != nil) ||
			strings.Contains(response.Body.String(), `"html":"\u003cp\u003eplain…\u003c/p\u003e"`) != (want != nil && len(want.Items) > 0) {
			t.Fatalf("unexpected preview presence/cache policy: %s", response.Body.String())
		}
	}
	read("thread/page", nil)
	b.preview = &backend.AssistantPreview{
		Generation: "opaque-authority_1", Revision: 1,
		Items: []backend.AssistantPreviewItem{{ItemID: "response/0", Text: "<marked>plain</marked>", Clipped: true}},
	}
	read("thread/page", b.preview)
	read("thread/page?cursor=older", nil)
	read("thread", nil)
	b.preview = &backend.AssistantPreview{Generation: b.preview.Generation, Revision: 2, Items: []backend.AssistantPreviewItem{}}
	read("thread/page", b.preview)
	target.Capabilities.Read = false
	response := callNeutral(handler, http.MethodGet, "thread/page", "")
	if response.Code == http.StatusOK || strings.Contains(response.Body.String(), "assistantPreview") || *releases != 6 ||
		presentedPreviews != 1 {
		t.Fatalf("preview escaped read admission: %d %s", response.Code, response.Body.String())
	}
}

func TestNeutralAssistantPreviewBounds(t *testing.T) {
	many := make([]backend.AssistantPreviewItem, 101)
	large := make([]backend.AssistantPreviewItem, 6)
	for index := range large {
		// JSON escaping makes the encoded overlay exceed the reply limit.
		large[index] = backend.AssistantPreviewItem{ItemID: strings.Repeat("x", index+1), Text: strings.Repeat("<", 16<<10)}
	}
	item := backend.AssistantPreviewItem{ItemID: "response/0", Text: "unpublished preview"}
	for _, tc := range []struct {
		name       string
		generation string
		revision   uint64
		items      []backend.AssistantPreviewItem
	}{
		{"generation", "../path", 1, []backend.AssistantPreviewItem{item}},
		{"zero revision", "generation", 0, []backend.AssistantPreviewItem{item}},
		{"unsafe revision", "generation", 1 << 53, []backend.AssistantPreviewItem{item}},
		{"null set", "generation", 1, nil},
		{"duplicate ID", "generation", 1, []backend.AssistantPreviewItem{item, item}},
		{"invalid ID", "generation", 1, []backend.AssistantPreviewItem{{ItemID: "response\x00/0"}}},
		{"invalid UTF-8", "generation", 1, []backend.AssistantPreviewItem{{ItemID: item.ItemID, Text: "\xff"}}},
		{"text limit", "generation", 1, []backend.AssistantPreviewItem{{ItemID: item.ItemID, Text: strings.Repeat("x", (16<<10)+1)}}},
		{"item limit", "generation", 1, many},
		{"serialized limit", "generation", 1, large},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, b, _, _ := neutralFixture(t)
			b.preview = &backend.AssistantPreview{Generation: tc.generation, Revision: tc.revision, Items: tc.items}
			response := callNeutral(handler, http.MethodGet, "thread/page", "")
			if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "assistantPreview") {
				t.Fatalf("invalid preview escaped: %d %s", response.Code, response.Body.String())
			}
		})
	}
}

func callNeutral(handler http.Handler, method, route, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/codex/conversations/application-id/"+route, strings.NewReader(body))
	r.Header.Set("Origin", "https://portal.test")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestNeutralHandlerExistingBrowserSurface(t *testing.T) {
	handler, b, _, releases := neutralFixture(t)
	for _, c := range []struct {
		method, route, body string
		status              int
	}{
		{"GET", "thread", "", 200}, {"GET", "thread/page", "", 200}, {"GET", "pending", "", 200}, {"GET", "activity", "", 200}, {"GET", "models", "", 200}, {"GET", "collaboration-modes", "", 200},
		{"GET", "queue", "", 200}, {"POST", "message", `{"message":"hello","clientUserMessageId":"` + attempt + `"}`, 202},
		{"POST", "message-ack", `{"acknowledgements":[]}`, 200},
		{"POST", "queue", `{"message":"queued","clientUserMessageId":"` + attempt + `"}`, 202},
		{"POST", "queue/start", `{"queuedSubmissionId":"entry"}`, 202}, {"DELETE", "queue/entry", "", 200}, {"POST", "queue/reconcile", "", 200},
		{"POST", "interrupt", `{}`, 202}, {"PATCH", "settings", `{"model":"model","reasoningEffort":"high"}`, 200},
		{"POST", "respond", `{"id":"offer","token":"bound","decision":"accept"}`, 200}, {"GET", "events", "", 200},
	} {
		response := callNeutral(handler, c.method, c.route, c.body)
		if response.Code != c.status {
			t.Fatalf("%s %s: %d %s", c.method, c.route, response.Code, response.Body.String())
		}
	}
	if *releases != 17 || len(b.identities) != 17 || len(b.sends) != 1 {
		t.Fatalf("scope/release/calls: %d %d %d", *releases, len(b.identities), len(b.sends))
	}
	if !reflect.DeepEqual(b.commands, []string{"queue", "start", "delete", "reconcile", "interrupt", "settings", "respond"}) {
		t.Fatalf("commands: %v", b.commands)
	}
}

func TestNeutralSupportAndAuthorizationAreIndependent(t *testing.T) {
	for _, route := range []string{"thread", "pending", "queue", "models", "collaboration-modes"} {
		t.Run(route, func(t *testing.T) {
			h, b, target, _ := neutralFixture(t)
			target.Operations = backend.Operations{Verify: b}
			if w := callNeutral(h, "GET", route, ""); w.Code != 501 {
				t.Fatalf("unsupported %s: %d", route, w.Code)
			}
			target.Capabilities = conversation.Capabilities{}
			if w := callNeutral(h, "GET", route, ""); w.Code != 403 {
				t.Fatalf("unauthorized %s: %d", route, w.Code)
			}
		})
	}
	h, b, target, _ := neutralFixture(t)
	target.Operations = backend.Operations{Verify: b}
	for _, test := range []struct {
		method, route, body string
		status              int
	}{
		{"GET", "thread/page", "", 501}, {"GET", "activity", "", 404}, {"GET", "retry", "", 403},
		{"POST", "queue/reconcile", "", 501}, {"POST", "message", `{}`, 501}, {"POST", "interrupt", `{}`, 501},
		{"POST", "respond", `{"id":"offer","token":"bound","decision":"accept"}`, 409},
		{"POST", "respond", `{"id":"offer","decision":"accept"}`, 501},
	} {
		if w := callNeutral(h, test.method, test.route, test.body); w.Code != test.status {
			t.Fatalf("%s: %d %s", test.route, w.Code, w.Body.String())
		}
	}
	if len(b.sends) != 0 || len(b.commands) != 0 {
		t.Fatal("unsupported request caused an effect")
	}
}

func TestNeutralOutcomeNeverInventsAcceptanceOrResendPermission(t *testing.T) {
	for _, test := range []struct {
		outcome   backend.SendOutcome
		retryable bool
		err       error
		status    int
		code      string
	}{
		{backend.Accepted, false, nil, 202, ""}, {backend.NotSubmitted, true, nil, 503, "message_not_sent"},
		{backend.Unknown, true, nil, 409, "message_delivery_unknown"}, {"", true, nil, 503, ""}, {"future", true, nil, 503, ""},
		{backend.Accepted, true, errors.New("private failure"), 503, ""},
	} {
		t.Run(string(test.outcome)+test.code, func(t *testing.T) {
			h, b, target, _ := neutralFixture(t)
			b.result.Outcome = test.outcome
			b.result.Retryable = test.retryable
			b.err = test.err
			w := callNeutral(h, "POST", "message", `{"message":"same input","clientUserMessageId":"`+attempt+`","retry":true}`)
			if w.Code != test.status {
				t.Fatalf("outcome %q: %d %s", test.outcome, w.Code, w.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if test.code != "" && body["code"] != test.code {
				t.Fatalf("disposition: %v", body)
			}
			if test.outcome != backend.NotSubmitted && (body["retryable"] == true || body["notSent"] == true) {
				t.Fatal("invented retry permission")
			}
			target.Identity.Generation = "two"
			callNeutral(h, "POST", "message", `{"message":"same input","clientUserMessageId":"`+attempt+`","retry":true}`)
			if len(b.sends) != 2 || b.sends[0] != b.sends[1] || b.sends[0].ClientUserMessageID != attempt || !b.sends[0].Retry {
				t.Fatal("generation changed immutable submission identity")
			}
		})
	}
}

type lookupMutationLock struct{ held bool }

type lookupRecorder struct {
	identities []backend.Identity
	requests   []backend.SendRequest
	result     backend.SendResult
	err        error
}

func (l *lookupMutationLock) Lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.held {
		return errors.New("test lock already held")
	}
	l.held = true
	return nil
}

func (l *lookupMutationLock) Unlock() {
	if !l.held {
		panic("test unlock without lock")
	}
	l.held = false
}

type lookupAttachments struct{ prepares int }

func (a *lookupAttachments) Prepare(context.Context, string, string, string, []string) (string, error) {
	a.prepares++
	return "prepared attachment message", nil
}

func (*lookupAttachments) QueueDeleted(context.Context, string) error { return nil }

func grantLookup(t *testing.T, target *conversation.BackendTarget, recorder *lookupRecorder, lock *lookupMutationLock) {
	t.Helper()
	target.LookupSend = func(ctx context.Context, id backend.Identity, request backend.SendRequest) (backend.SendResult, error) {
		if !lock.held {
			t.Error("passive lookup ran outside the mutation lock")
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Error("passive lookup has no operation deadline")
		}
		recorder.identities = append(recorder.identities, id)
		recorder.requests = append(recorder.requests, request)
		return recorder.result, recorder.err
	}
}

func TestNeutralPassiveSendLookupDispositions(t *testing.T) {
	for _, test := range []struct {
		name   string
		result backend.SendResult
		err    error
		status int
		code   string
	}{
		{"accepted without invented turn", backend.SendResult{Outcome: backend.Accepted,
			Receipt: backend.SendReceipt{ClientUserMessageID: attempt}}, nil, 202, ""},
		{"pending", backend.SendResult{Outcome: backend.Pending}, nil, 409, "message_pending"},
		{"unknown", backend.SendResult{Outcome: backend.Unknown}, nil, 409, "message_delivery_unknown"},
		{"refused", backend.SendResult{Outcome: backend.NotSubmitted}, nil, 503, "message_not_sent"},
		{"lost lookup", backend.SendResult{Outcome: backend.Unknown}, io.EOF, 409, "message_delivery_unknown"},
		{"mismatched acceptance", backend.SendResult{Outcome: backend.Accepted,
			Receipt: backend.SendReceipt{ClientUserMessageID: "foreign"}}, nil, 503, ""},
		{"failed acceptance", backend.SendResult{Outcome: backend.Accepted,
			Receipt: backend.SendReceipt{ClientUserMessageID: attempt}}, io.EOF, 503, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, b, target, _ := neutralFixture(t)
			lookup := &lookupRecorder{result: test.result, err: test.err}
			lock := &lookupMutationLock{}
			target.MutationLock = lock
			target.Capabilities.Send = false
			target.Operations.Send = nil
			grantLookup(t, target, lookup, lock)
			w := callNeutral(h, http.MethodPost, "message",
				`{"message":"same input","clientUserMessageId":"`+attempt+`","retry":true}`)
			if w.Code != test.status || len(b.sends) != 0 || len(lookup.requests) != 1 || len(lookup.identities) != 1 ||
				lookup.identities[0] != target.Identity || lookup.requests[0] != (backend.SendRequest{
				Message: "same input", ClientUserMessageID: attempt, Retry: true,
			}) || lock.held {
				t.Fatalf("status=%d sends=%v lookups=%v identities=%v lock=%t body=%s",
					w.Code, b.sends, lookup.requests, lookup.identities, lock.held, w.Body.String())
			}
			var body map[string]any
			if json.Unmarshal(w.Body.Bytes(), &body) != nil || test.code != "" && body["code"] != test.code {
				t.Fatalf("response = %v", body)
			}
			if test.result.Outcome == backend.Accepted && test.err == nil &&
				test.result.Receipt.ClientUserMessageID == attempt &&
				(body["clientUserMessageId"] != attempt || body["turnId"] != "") {
				t.Fatalf("accepted lookup invented identity or turn: %v", body)
			}
			if test.result.Outcome == backend.Pending &&
				(body["error"] != "Message delivery is pending." || body["pending"] != true ||
					body["clientUserMessageId"] != attempt || body["delivery"] != "" || body["turnId"] != nil) {
				t.Fatalf("pending lookup lost exact disposition: %v", body)
			}
		})
	}
}

func TestNeutralPassiveSendLookupFreshDirectDispositions(t *testing.T) {
	for _, test := range []struct {
		name   string
		result backend.SendResult
		status int
		code   string
	}{
		{"accepted exact attempt", backend.SendResult{Outcome: backend.Accepted,
			Receipt: backend.SendReceipt{ClientUserMessageID: attempt}}, http.StatusAccepted, ""},
		{"pending", backend.SendResult{Outcome: backend.Pending}, http.StatusConflict, "message_pending"},
		{"unknown", backend.SendResult{Outcome: backend.Unknown}, http.StatusConflict, "message_delivery_unknown"},
		{"refused", backend.SendResult{Outcome: backend.NotSubmitted}, http.StatusServiceUnavailable, "message_not_sent"},
		{"accepted foreign attempt", backend.SendResult{Outcome: backend.Accepted,
			Receipt: backend.SendReceipt{ClientUserMessageID: "foreign"}}, http.StatusServiceUnavailable, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, b, target, _ := neutralFixture(t)
			lookup := &lookupRecorder{}
			lock := &lookupMutationLock{}
			target.MutationLock = lock
			b.result = test.result
			grantLookup(t, target, lookup, lock)
			w := callNeutral(h, http.MethodPost, "message",
				`{"message":"fresh input","clientUserMessageId":"`+attempt+`"}`)
			if w.Code != test.status || len(b.sends) != 1 || len(lookup.requests) != 0 ||
				b.sends[0] != (backend.SendRequest{Message: "fresh input", ClientUserMessageID: attempt}) || lock.held {
				t.Fatalf("status=%d sends=%v lookups=%v lock=%t body=%s",
					w.Code, b.sends, lookup.requests, lock.held, w.Body.String())
			}
			var body map[string]any
			if json.Unmarshal(w.Body.Bytes(), &body) != nil || test.code != "" && body["code"] != test.code {
				t.Fatalf("response = %v", body)
			}
			if test.result.Outcome == backend.Pending &&
				(body["error"] != "Message delivery is pending." || body["pending"] != true ||
					body["clientUserMessageId"] != attempt || body["delivery"] != "" ||
					body["turnId"] != nil || body["notSent"] != nil) {
				t.Fatalf("pending direct result lost exact disposition: %v", body)
			}
			if test.result.Outcome == backend.Accepted && test.result.Receipt.ClientUserMessageID == attempt &&
				(body["clientUserMessageId"] != attempt || body["turnId"] != "") {
				t.Fatalf("accepted direct result changed identity: %v", body)
			}
		})
	}

	t.Run("target without lookup keeps legacy outcomes", func(t *testing.T) {
		h, b, _, _ := neutralFixture(t)
		b.result = backend.SendResult{Outcome: backend.Accepted,
			Receipt: backend.SendReceipt{ClientUserMessageID: "legacy"}}
		if w := callNeutral(h, http.MethodPost, "message",
			`{"message":"fresh input","clientUserMessageId":"`+attempt+`"}`); w.Code != http.StatusAccepted {
			t.Fatalf("ordinary accepted result changed: %d body=%s", w.Code, w.Body.String())
		}
		b.result = backend.SendResult{Outcome: backend.Pending}
		if w := callNeutral(h, http.MethodPost, "message",
			`{"message":"fresh input","clientUserMessageId":"`+attempt+`"}`); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("ordinary direct pending result changed: %d body=%s", w.Code, w.Body.String())
		}
	})
}

func TestNeutralPassiveSendLookupIsExclusiveAndRecovers(t *testing.T) {
	h, b, target, _ := neutralFixture(t)
	lookup := &lookupRecorder{result: backend.SendResult{Outcome: backend.Unknown}, err: io.EOF}
	lock := &lookupMutationLock{}
	target.MutationLock = lock
	grantLookup(t, target, lookup, lock)
	body := `{"message":"same input","clientUserMessageId":"` + attempt + `","retry":true}`
	if w := callNeutral(h, http.MethodPost, "message", body); w.Code != http.StatusConflict || len(b.sends) != 0 || len(lookup.requests) != 1 {
		t.Fatalf("lost lookup fell through: %d sends=%v lookups=%v", w.Code, b.sends, lookup.requests)
	}
	lookup.result = backend.SendResult{Outcome: backend.Accepted,
		Receipt: backend.SendReceipt{ClientUserMessageID: attempt}}
	lookup.err = nil
	if w := callNeutral(h, http.MethodPost, "message", body); w.Code != http.StatusAccepted || len(b.sends) != 0 ||
		len(lookup.requests) != 2 || lookup.requests[0] != lookup.requests[1] {
		t.Fatalf("recovery changed request or dispatched: %d sends=%v lookups=%v", w.Code, b.sends, lookup.requests)
	}
	if w := callNeutral(h, http.MethodPost, "message",
		`{"message":"fresh","clientUserMessageId":"`+attempt+`"}`); w.Code != http.StatusAccepted || len(b.sends) != 1 || len(lookup.requests) != 2 {
		t.Fatalf("fresh send did not retain Sender: %d sends=%v lookups=%v", w.Code, b.sends, lookup.requests)
	}
	target.LookupSend = nil
	if w := callNeutral(h, http.MethodPost, "message", body); w.Code != http.StatusAccepted || len(b.sends) != 2 || len(lookup.requests) != 2 {
		t.Fatalf("ordinary retry changed without hook: %d sends=%v lookups=%v", w.Code, b.sends, lookup.requests)
	}
	target.Capabilities.Send = false
	if w := callNeutral(h, http.MethodPost, "message", body); w.Code != http.StatusForbidden || len(b.sends) != 2 || len(lookup.requests) != 2 {
		t.Fatalf("unauthorized retry dispatched: %d sends=%v lookups=%v", w.Code, b.sends, lookup.requests)
	}
}

func TestNeutralPassiveSendLookupRejectsNonTextRetryBeforeEffects(t *testing.T) {
	h, b, target, _ := neutralFixture(t)
	lookup := &lookupRecorder{result: backend.SendResult{Outcome: backend.Accepted,
		Receipt: backend.SendReceipt{ClientUserMessageID: attempt}}}
	lock := &lookupMutationLock{}
	target.MutationLock = lock
	target.Capabilities.InputDelivery = true
	attachments := &lookupAttachments{}
	target.Attachments = attachments
	grantLookup(t, target, lookup, lock)
	for _, body := range []string{
		`{"message":"same input","clientUserMessageId":"` + attempt + `","retry":true,"attachmentIds":["bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"]}`,
		`{"message":"same input","clientUserMessageId":"` + attempt + `","retry":true,"delivery":"steer"}`,
		`{"message":"same input","clientUserMessageId":"` + attempt + `","retry":true,"delivery":"invented"}`,
	} {
		if w := callNeutral(h, http.MethodPost, "message", body); w.Code != http.StatusForbidden ||
			len(lookup.requests) != 0 || len(b.sends) != 0 || attachments.prepares != 0 {
			t.Fatalf("unexpected retry shape reached an effect: %d sends=%v lookups=%v prepares=%d body=%s",
				w.Code, b.sends, lookup.requests, attachments.prepares, w.Body.String())
		}
	}
	if w := callNeutral(h, http.MethodPost, "message",
		`{"message":"fresh","clientUserMessageId":"`+attempt+`","delivery":"steer"}`); w.Code != http.StatusAccepted ||
		len(b.sends) != 1 || b.sends[0].Delivery != "steer" || len(lookup.requests) != 0 || attachments.prepares != 1 {
		t.Fatalf("fresh delivery gates changed: %d sends=%v lookups=%v prepares=%d",
			w.Code, b.sends, lookup.requests, attachments.prepares)
	}
}

func TestNeutralPassiveSendAttachmentLookupOwnsOnlyExactRetry(t *testing.T) {
	h, b, target, _ := neutralFixture(t)
	plain := &lookupRecorder{}
	lock := &lookupMutationLock{}
	target.MutationLock = lock
	target.Capabilities.Send = false
	target.Capabilities.InputDelivery = true
	attachments := &lookupAttachments{}
	target.Attachments = attachments
	grantLookup(t, target, plain, lock)
	first, second := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	calls := 0
	target.LookupSendAttachments = func(ctx context.Context, id backend.Identity, request backend.SendRequest, ids []string) (backend.SendResult, error) {
		calls++
		if _, ok := ctx.Deadline(); !ok || !lock.held || id != target.Identity ||
			request != (backend.SendRequest{ClientUserMessageID: attempt, Retry: true}) || len(ids) != 2 || ids[0] != first || ids[1] != second {
			t.Fatalf("recovery lost original inputs or custody: %+v %+v %v", id, request, ids)
		}
		if calls == 1 {
			return backend.SendResult{Outcome: backend.Unknown}, io.EOF
		}
		return backend.SendResult{Outcome: backend.Accepted,
			Receipt: backend.SendReceipt{ClientUserMessageID: attempt}}, nil
	}
	body := `{"message":" ","clientUserMessageId":"` + attempt + `","retry":true,"attachmentIds":["` + first + `","` + second + `"]}`
	for _, test := range []struct {
		body string
		want int
	}{
		{strings.Replace(body, second, first, 1), 400},
		{strings.Replace(body, second, "invalid", 1), 400},
		{strings.Replace(body, `"retry":true`, `"retry":false`, 1), 403},
		{strings.TrimSuffix(body, "}") + `,"delivery":"steer"}`, 403},
		{body, 409},
		{body, 202},
	} {
		if w := callNeutral(h, http.MethodPost, "message", test.body); w.Code != test.want ||
			len(plain.requests) != 0 || len(b.sends) != 0 || attachments.prepares != 0 || lock.held {
			t.Fatalf("unexpected recovery response: %d want %d, prepares %d, body %s", w.Code, test.want, attachments.prepares, w.Body)
		}
	}
	if calls != 2 {
		t.Fatalf("file recovery made %d calls", calls)
	}
}

func TestNeutralPageAndOriginCannotBroadenAuthority(t *testing.T) {
	h, b, _, releases := neutralFixture(t)
	b.wrongPage = true
	if w := callNeutral(h, "GET", "thread/page", ""); w.Code != 503 {
		t.Fatalf("wrong page identity: %d", w.Code)
	}
	r := httptest.NewRequest("GET", "/codex/conversations/application-id/thread", nil)
	r.Header.Set("Origin", "https://attacker.test")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 || len(b.identities) != 1 || *releases != 1 {
		t.Fatal("origin check reached backend")
	}
	h, b, _, _ = neutralFixture(t)
	b.tooManyPage = true
	if response := callNeutral(h, "GET", "thread/page", ""); response.Code != 503 {
		t.Fatal("oversized page accepted", response.Code)
	}
}

func TestNeutralNativeDeliveryPendingAndCapabilityBoundary(t *testing.T) {
	for _, mode := range []string{"steer", "followUp"} {
		h, b, target, _ := neutralFixture(t)
		b.result = backend.SendResult{Outcome: backend.Pending}
		body := `{"message":"same literal","clientUserMessageId":"` + attempt + `","delivery":"` + mode + `","retry":true}`
		if w := callNeutral(h, "POST", "message", body); w.Code != 403 || len(b.sends) != 0 {
			t.Fatalf("unsupported mode reached sender: %d", w.Code)
		}
		target.Capabilities.InputDelivery = true
		w := callNeutral(h, "POST", "message", body)
		var reply map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		if w.Code != 409 || reply["code"] != "message_pending" || reply["pending"] != true || reply["clientUserMessageId"] != attempt || reply["delivery"] != mode || reply["notSent"] != nil || reply["turnId"] != nil {
			t.Fatalf("false acceptance/refusal: %d %v", w.Code, reply)
		}
		if len(b.sends) != 1 || b.sends[0].Delivery != mode || !b.sends[0].Retry {
			t.Fatal("lost enquiry identity", b.sends)
		}
		w = callNeutral(h, "POST", "message", strings.Replace(body, mode, "invented", 1))
		if w.Code != 400 || len(b.sends) != 1 {
			t.Fatal("invalid delivery dispatched")
		}
	}
}

// Frozen c05 provider shape is also embedded in retained supervisor requests.
// A new optional field must not alter any legacy request, including zero Send.
func TestNeutralDeliveryPreservesLegacySendWire(t *testing.T) {
	type legacySend struct {
		Message, ClientUserMessageID, ActionContext string
		Retry                                       bool
	}
	for _, old := range []legacySend{{}, {Message: "literal", ClientUserMessageID: attempt, ActionContext: "ordinary", Retry: true}} {
		current := backend.SendRequest{Message: old.Message, ClientUserMessageID: old.ClientUserMessageID, ActionContext: old.ActionContext, Retry: old.Retry}
		expected, _ := json.Marshal(old)
		actual, _ := json.Marshal(current)
		if string(actual) != string(expected) {
			t.Fatalf("legacy wire changed: %s != %s", actual, expected)
		}
		var decoded backend.SendRequest
		if err := json.Unmarshal(expected, &decoded); err != nil || decoded != current {
			t.Fatal("new reader lost old caller", decoded, err)
		}
	}
	explicit, _ := json.Marshal(backend.SendRequest{Delivery: "steer"})
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(explicit, &fields); err != nil || string(fields["Delivery"]) != `"steer"` {
		t.Fatal("explicit mode missing", string(explicit), err)
	}
}
