package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation/backend"
)

func goalFixture() backend.Goal {
	return backend.Goal{ThreadID: "trusted", Objective: "Private objective", Status: backend.GoalActive, TokensUsed: 12, TimeUsedSeconds: 3, CreatedAt: 1, UpdatedAt: 2}
}

type goalFixtureProvider struct {
	reads, writes, stops int
	err                  error
	snapshot             backend.GoalSnapshot
	stop                 backend.StopResult
	mutation             backend.GoalMutation
}

func (p *goalFixtureProvider) ReadGoal(context.Context, backend.Identity) (backend.GoalSnapshot, error) {
	p.reads++
	return p.snapshot, p.err
}
func (p *goalFixtureProvider) MutateGoal(_ context.Context, _ backend.Identity, m backend.GoalMutation) (backend.GoalSnapshot, error) {
	p.writes++
	p.mutation = m
	return p.snapshot, p.err
}
func (p *goalFixtureProvider) Stop(context.Context, backend.Identity) (backend.StopResult, error) {
	p.stops++
	return p.stop, p.err
}
func goalFixtureHandler(t *testing.T, p *goalFixtureProvider, caps Capabilities, support bool) *Handler {
	t.Helper()
	handler, err := NewHandler(Options{AllowedOrigins: []string{"https://example.test"}, Logger: log.New(&bytes.Buffer{}, "", 0), Resolver: ResolverFunc(func(context.Context, ResolveRequest) (Target, error) {
		target := Target{Client: &fakeClient{}, ThreadID: "trusted", Directory: "/workspace", Capabilities: caps, MutationLock: NewMutationLock()}
		if support {
			target.GoalRead = p
			target.GoalWrite = p
			target.Stop = p
		}
		return target, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	return handler
}
func goalRequest(h *Handler, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/codex/conversations/opaque/"+path, strings.NewReader(body))
	r.Header.Set("Origin", "https://example.test")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

type goalDirectoryFixture struct {
	want                  backend.Identity
	pages                 map[backend.GoalDirectoryContinuation]backend.GoalDirectoryPage
	pageErr, fieldErr     error
	fieldValue            *string
	pageCalls, fieldCalls int
	objectiveCalls        int
	objective             *backend.GoalDirectorySelectedObjective
	continuations         []backend.GoalDirectoryContinuation
	cancel                func()
}

func (fixture *goalDirectoryFixture) Verify(_ context.Context, identity backend.Identity) error {
	if identity != fixture.want {
		return errors.New("wrong trusted identity")
	}
	return nil
}

func (fixture *goalDirectoryFixture) ReadGoalPage(_ context.Context, identity backend.Identity, continuation backend.GoalDirectoryContinuation) (backend.GoalDirectoryPage, error) {
	fixture.pageCalls++
	fixture.continuations = append(fixture.continuations, continuation)
	if identity != fixture.want {
		return backend.GoalDirectoryPage{}, backend.ErrGoalUnavailable
	}
	if fixture.cancel != nil {
		fixture.cancel()
	}
	if fixture.pageErr != nil {
		return backend.GoalDirectoryPage{}, fixture.pageErr
	}
	page, ok := fixture.pages[continuation]
	if !ok {
		return backend.GoalDirectoryPage{}, backend.ErrGoalStale
	}
	return page, nil
}

func (fixture *goalDirectoryFixture) ReadGoalPageWithObjective(_ context.Context, identity backend.Identity,
) (backend.GoalDirectoryPage, *backend.GoalDirectorySelectedObjective, error) {
	fixture.objectiveCalls++
	if identity != fixture.want {
		return backend.GoalDirectoryPage{}, nil, backend.ErrGoalUnavailable
	}
	return fixture.pages[""], fixture.objective, fixture.pageErr
}

func (fixture *goalDirectoryFixture) ReadGoalField(_ context.Context, identity backend.Identity, scope backend.GoalDirectoryScope, id string, field backend.GoalDirectoryField) (*string, error) {
	fixture.fieldCalls++
	if identity != fixture.want || scope != "scope_one" || id != goalDirectoryTestID(1) {
		return nil, backend.ErrGoalStale
	}
	if fixture.cancel != nil {
		fixture.cancel()
	}
	if fixture.fieldErr != nil {
		return nil, fixture.fieldErr
	}
	return fixture.fieldValue, nil
}

func goalDirectoryTestID(value int) string { return fmt.Sprintf("%032x", value) }

func goalDirectoryTestPage(count, offset int) []backend.GoalDirectoryEntry {
	rows := make([]backend.GoalDirectoryEntry, count)
	for i := range rows {
		rows[i] = backend.GoalDirectoryEntry{
			ID: goalDirectoryTestID(offset + i + 1), Status: backend.GoalDirectoryActive,
			Revision: int64(i) + 1, Turns: int64(i), Locked: i%2 == 0,
		}
	}
	return rows
}

func goalDirectoryHandler(t *testing.T, fixture *goalDirectoryFixture, presenter func(context.Context, backend.Identity, backend.GoalDirectoryScope, string, backend.GoalDirectoryField, *string) (*string, error)) (*Handler, *bytes.Buffer) {
	t.Helper()
	output := new(bytes.Buffer)
	handler, err := NewBackendHandler(BackendOptions{
		AllowedOrigins: []string{"https://example.test"}, Logger: log.New(output, "", 0),
		Resolver: BackendResolverFunc(func(context.Context, ResolveRequest) (BackendTarget, error) {
			return BackendTarget{
				Identity: fixture.want, Operations: backend.Operations{Verify: fixture, GoalDirectory: fixture},
				Capabilities: Capabilities{GoalRead: true}, PresentGoalField: presenter,
			}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	return handler, output
}

func TestGoalDirectoryHTTPPagesAndFields(t *testing.T) {
	identity := backend.Identity{BackendID: "fixture", ScopeKey: "member", ConversationID: "trusted", Directory: "/workspace", Generation: "one"}
	first := goalDirectoryTestPage(64, 0)
	parent, replacement := goalDirectoryTestID(63), goalDirectoryTestID(66)
	first[0].Revision, first[0].Turns, first[0].Parent, first[0].ReplacedBy = int64(^uint64(0)>>1), 0, &parent, &replacement
	next := backend.GoalDirectoryContinuation("next_cut")
	fixture := &goalDirectoryFixture{want: identity, pages: map[backend.GoalDirectoryContinuation]backend.GoalDirectoryPage{
		"":         {Scope: "scope_one", Goals: first, Next: &next},
		"next_cut": {Scope: "scope_one", Goals: goalDirectoryTestPage(4, 64)},
	}}
	handler, _ := goalDirectoryHandler(t, fixture, nil)
	firstResponse := goalRequest(handler, http.MethodGet, "goal?view=directory", "")
	secondResponse := goalRequest(handler, http.MethodGet, "goal?view=directory&cursor=next_cut", "")
	if firstResponse.Code != http.StatusOK || secondResponse.Code != http.StatusOK ||
		fixture.pageCalls != 2 || fixture.fieldCalls != 0 ||
		len(fixture.continuations) != 2 || fixture.continuations[0] != "" || fixture.continuations[1] != "next_cut" {
		t.Fatalf("pages: first=%d second=%d calls=%d continuations=%v", firstResponse.Code, secondResponse.Code, fixture.pageCalls, fixture.continuations)
	}
	var firstWire struct {
		Scope string `json:"scope"`
		Goals []struct {
			ID, Status, Revision, Turns string
			Locked                      bool
			Parent, ReplacedBy          *string
		} `json:"goals"`
		Next *string `json:"next"`
	}
	var secondWire struct {
		Scope string             `json:"scope"`
		Goals []goalDirectoryRow `json:"goals"`
		Next  *string            `json:"next"`
	}
	if json.Unmarshal(firstResponse.Body.Bytes(), &firstWire) != nil || json.Unmarshal(secondResponse.Body.Bytes(), &secondWire) != nil ||
		firstWire.Scope != "scope_one" || len(firstWire.Goals) != 64 || firstWire.Next == nil || *firstWire.Next != "next_cut" ||
		firstWire.Goals[0].Revision != "9223372036854775807" || firstWire.Goals[0].Turns != "0" ||
		firstWire.Goals[0].Parent == nil || *firstWire.Goals[0].Parent != parent ||
		firstWire.Goals[0].ReplacedBy == nil || *firstWire.Goals[0].ReplacedBy != replacement ||
		secondWire.Scope != "scope_one" || len(secondWire.Goals) != 4 || secondWire.Next != nil {
		t.Fatalf("invalid directory wire: first=%s second=%s", firstResponse.Body, secondResponse.Body)
	}

	objective := " literal objective \n"
	fixture.fieldValue = &objective
	presentedCalls := 0
	handler, _ = goalDirectoryHandler(t, fixture, func(_ context.Context, got backend.Identity, scope backend.GoalDirectoryScope, id string, field backend.GoalDirectoryField, value *string) (*string, error) {
		presentedCalls++
		if got != identity || scope != "scope_one" || id != goalDirectoryTestID(1) || field != backend.GoalDirectoryObjective || value == nil || *value != objective {
			t.Fatal("presenter received the wrong selection")
		}
		projection := "approved objective"
		return &projection, nil
	})
	fieldResponse := goalRequest(handler, http.MethodGet, "goal?view=directory&scope=scope_one&id="+goalDirectoryTestID(1)+"&field=objective", "")
	if fieldResponse.Code != http.StatusOK || presentedCalls != 1 || fixture.fieldCalls != 1 ||
		fieldResponse.Body.String() != `{"scope":"scope_one","id":"`+goalDirectoryTestID(1)+`","field":"objective","value":"approved objective"}`+"\n" {
		t.Fatalf("field response=%d %s calls=%d/%d", fieldResponse.Code, fieldResponse.Body, fixture.fieldCalls, presentedCalls)
	}

	fixture.fieldValue = nil
	handler, _ = goalDirectoryHandler(t, fixture, func(_ context.Context, _ backend.Identity, _ backend.GoalDirectoryScope, _ string, field backend.GoalDirectoryField, value *string) (*string, error) {
		if field != backend.GoalDirectoryWaitFor || value != nil {
			t.Fatal("nullable wait was not preserved")
		}
		return nil, nil
	})
	nullResponse := goalRequest(handler, http.MethodGet, "goal?view=directory&scope=scope_one&id="+goalDirectoryTestID(1)+"&field=wait_for", "")
	if nullResponse.Code != http.StatusOK || !strings.Contains(nullResponse.Body.String(), `"value":null`) {
		t.Fatal(nullResponse.Code, nullResponse.Body.String())
	}

	detail := "private blocker"
	fixture.fieldValue = &detail
	handler, _ = goalDirectoryHandler(t, fixture, func(_ context.Context, _ backend.Identity, _ backend.GoalDirectoryScope, _ string, field backend.GoalDirectoryField, value *string) (*string, error) {
		if field != backend.GoalDirectoryBlocker || value == nil || *value != detail {
			t.Fatal("non-null blocker was not preserved through presentation")
		}
		redacted := "approved blocker"
		return &redacted, nil
	})
	detailResponse := goalRequest(handler, http.MethodGet, "goal?view=directory&scope=scope_one&id="+goalDirectoryTestID(1)+"&field=blocker", "")
	if detailResponse.Code != http.StatusOK || !strings.Contains(detailResponse.Body.String(), `"value":"approved blocker"`) || strings.Contains(detailResponse.Body.String(), detail) {
		t.Fatal(detailResponse.Code, detailResponse.Body.String())
	}
}

func TestGoalDirectoryHTTPPresenterPreservesOptionalNullness(t *testing.T) {
	identity := backend.Identity{BackendID: "fixture", ScopeKey: "member", ConversationID: "trusted", Directory: "/workspace", Generation: "one"}
	for _, field := range []backend.GoalDirectoryField{backend.GoalDirectoryBlocker, backend.GoalDirectoryWaitFor} {
		for _, rawNil := range []bool{false, true} {
			name := string(field) + "/text_to_null"
			original := "private detail"
			var value *string = &original
			if rawNil {
				name = string(field) + "/null_to_text"
				value = nil
			}
			t.Run(name, func(t *testing.T) {
				fixture := &goalDirectoryFixture{want: identity, fieldValue: value}
				presented := "approved detail"
				handler, _ := goalDirectoryHandler(t, fixture, func(_ context.Context, _ backend.Identity, _ backend.GoalDirectoryScope, _ string, gotField backend.GoalDirectoryField, gotValue *string) (*string, error) {
					if gotField != field || (gotValue == nil) != rawNil {
						t.Fatal("presenter received the wrong optional field")
					}
					if rawNil {
						return &presented, nil
					}
					return nil, nil
				})
				response := goalRequest(handler, http.MethodGet, "goal?view=directory&scope=scope_one&id="+goalDirectoryTestID(1)+"&field="+string(field), "")
				if response.Code != http.StatusServiceUnavailable || fixture.fieldCalls != 1 ||
					!strings.Contains(response.Body.String(), `"code":"goal_unavailable"`) ||
					strings.Contains(response.Body.String(), original) || strings.Contains(response.Body.String(), presented) {
					t.Fatal(response.Code, response.Body.String(), fixture.fieldCalls)
				}
			})
		}
	}
}

func TestGoalDirectoryHTTPAutomaticObjective(t *testing.T) {
	identity := backend.Identity{BackendID: "test", ScopeKey: "scope", ConversationID: "thread", Directory: "/fixture", Generation: "generation"}
	goal := goalDirectoryTestID(1)
	value, presented := "private wording", "safe wording"
	for _, name := range []string{"exact", "denied", "no presenter", "crossed scope", "wrong row", "missing proof", "ambiguous", "paged", "transient"} {
		t.Run(name, func(t *testing.T) {
			page := backend.GoalDirectoryPage{Scope: "scope_one", Goals: goalDirectoryTestPage(1, 0)}
			fixture := &goalDirectoryFixture{want: identity, objective: &backend.GoalDirectorySelectedObjective{
				Scope: page.Scope, ID: goal, Value: &value,
			}}
			want := http.StatusOK
			switch name {
			case "denied", "no presenter":
				want = http.StatusForbidden
			case "crossed scope":
				fixture.objective.Scope = "crossed"
				want = http.StatusBadGateway
			case "wrong row":
				fixture.objective.ID = goalDirectoryTestID(2)
				want = http.StatusBadGateway
			case "missing proof":
				fixture.objective = nil
				want = http.StatusBadGateway
			case "ambiguous":
				page.Goals = goalDirectoryTestPage(2, 0)
				fixture.objective = nil
			case "paged":
				next := backend.GoalDirectoryContinuation("next_cut")
				page.Goals, page.Next = goalDirectoryTestPage(64, 0), &next
				fixture.objective = nil
			case "transient":
				fixture.pageErr = backend.ErrGoalUnavailable
				want = http.StatusServiceUnavailable
			}
			fixture.pages = map[backend.GoalDirectoryContinuation]backend.GoalDirectoryPage{"": page}
			presentCalls := 0
			present := func(_ context.Context, got backend.Identity, scope backend.GoalDirectoryScope,
				id string, field backend.GoalDirectoryField, raw *string,
			) (*string, error) {
				presentCalls++
				if got != identity || scope != page.Scope || id != goal || field != backend.GoalDirectoryObjective || raw == nil || *raw != value {
					t.Fatal("presentation detached from the selected page")
				}
				if name == "denied" {
					return nil, errors.New("private diagnosis")
				}
				return &presented, nil
			}
			wantReads := 1
			if name == "no presenter" {
				present = nil
				wantReads = 0
			}
			handler, _ := goalDirectoryHandler(t, fixture, present)
			reply := goalRequest(handler, http.MethodGet, "goal?view=directory&accounting=true&objective=auto", "")
			if reply.Code != want || strings.Contains(reply.Body.String(), value) || strings.Contains(reply.Body.String(), "private diagnosis") ||
				fixture.objectiveCalls != wantReads || fixture.pageCalls != 0 || fixture.fieldCalls != 0 {
				t.Fatalf("status/body or independent reads: %d %s", reply.Code, reply.Body.String())
			}
			if want == http.StatusForbidden && !strings.Contains(reply.Body.String(), `"code":"goal_field_denied"`) {
				t.Fatalf("field refusal was not distinguished from conversation denial: %s", reply.Body.String())
			}
			wantPresentation := name == "exact" || name == "denied"
			if wantPresentation != (presentCalls == 1) {
				t.Fatalf("presentations = %d", presentCalls)
			}
			if name == "exact" && !strings.Contains(reply.Body.String(), `"objective":{"scope":"scope_one","id":"`+goal+`","field":"objective","value":"safe wording"}`) {
				t.Fatalf("wrong embedded objective: %s", reply.Body.String())
			}
			if (name == "paged" || name == "ambiguous") && !strings.Contains(reply.Body.String(), `"objective":null`) {
				t.Fatalf("ambiguous response: %s", reply.Body.String())
			}
		})
	}
	for _, query := range []string{
		"view=directory&objective=auto",
		"view=directory&accounting=true&objective=all",
		"view=directory&accounting=true&objective=auto&cursor=next",
		"view=directory&accounting=true&objective=auto&objective=auto",
	} {
		if _, ok := parseGoalDirectoryRequest(httptest.NewRequest("GET", "/goal?"+query, nil)); ok {
			t.Fatalf("invalid query accepted: %s", query)
		}
	}
}

func TestGoalDirectoryHTTPRejectsInvalidOrUnauthorizedReads(t *testing.T) {
	identity := backend.Identity{BackendID: "fixture", ScopeKey: "member", ConversationID: "trusted", Directory: "/workspace", Generation: "one"}
	fixture := &goalDirectoryFixture{want: identity, pages: map[backend.GoalDirectoryContinuation]backend.GoalDirectoryPage{
		"": {Scope: "scope_one", Goals: []backend.GoalDirectoryEntry{}},
	}}
	handler, _ := goalDirectoryHandler(t, fixture, nil)
	fieldPath := "goal?view=directory&scope=scope_one&id=" + goalDirectoryTestID(1) + "&field=objective"
	denied := goalRequest(handler, http.MethodGet, fieldPath, "")
	if denied.Code != http.StatusForbidden || fixture.fieldCalls != 0 || !strings.Contains(denied.Body.String(), "access to this goal field is denied") {
		t.Fatal(denied.Code, denied.Body.String(), fixture.fieldCalls)
	}

	for _, path := range []string{
		"goal?view=directory&view=directory", "goal?view=directory&", "goal?view=directory&unknown=x",
		"goal?view=directory&cursor=", "goal?view=directory&cursor=bad%2Ftoken",
		"goal?view=directory&cursor=cut&scope=scope_one&id=" + goalDirectoryTestID(1) + "&field=objective",
		"goal?view=directory&scope=scope_one&id=ABCDEF0123456789abcdef0123456789&field=objective",
		"goal?view=directory&scope=scope_one&id=" + goalDirectoryTestID(1) + "&field=unknown",
		"goal?view=" + strings.Repeat("x", maxGoalDirectoryQueryBytes),
	} {
		beforePages, beforeFields := fixture.pageCalls, fixture.fieldCalls
		response := goalRequest(handler, http.MethodGet, path, "")
		if response.Code != http.StatusBadRequest || fixture.pageCalls != beforePages || fixture.fieldCalls != beforeFields {
			t.Fatalf("%s: status=%d page=%d field=%d", path, response.Code, fixture.pageCalls, fixture.fieldCalls)
		}
	}
	bodyResponse := goalRequest(handler, http.MethodGet, "goal?view=directory", "body")
	if bodyResponse.Code != http.StatusBadRequest || fixture.pageCalls != 0 {
		t.Fatal(bodyResponse.Code, bodyResponse.Body.String(), fixture.pageCalls)
	}
	transferRequest := httptest.NewRequest(http.MethodGet, "/codex/conversations/opaque/goal?view=directory", nil)
	transferRequest.Header.Set("Origin", "https://example.test")
	transferRequest.TransferEncoding = []string{"chunked"}
	transferResponse := httptest.NewRecorder()
	handler.ServeHTTP(transferResponse, transferRequest)
	if transferResponse.Code != http.StatusBadRequest || fixture.pageCalls != 0 {
		t.Fatal(transferResponse.Code, transferResponse.Body.String(), fixture.pageCalls)
	}

	fixture.pages["empty_cut"] = backend.GoalDirectoryPage{Scope: "scope_one", Goals: []backend.GoalDirectoryEntry{}}
	repeated := backend.GoalDirectoryContinuation("same_cut")
	fixture.pages["same_cut"] = backend.GoalDirectoryPage{Scope: "scope_one", Goals: goalDirectoryTestPage(64, 0), Next: &repeated}
	for _, cursor := range []string{"empty_cut", "same_cut"} {
		response := goalRequest(handler, http.MethodGet, "goal?view=directory&cursor="+cursor, "")
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "goal_unavailable") {
			t.Fatal(cursor, response.Code, response.Body.String())
		}
	}
}

func TestGoalDirectoryHTTPKeepsOutcomesDistinctAndPrivate(t *testing.T) {
	identity := backend.Identity{BackendID: "fixture", ScopeKey: "member", ConversationID: "trusted", Directory: "/workspace", Generation: "one"}
	for _, test := range []struct {
		name string
		err  error
		code int
		want string
	}{
		{"disabled", backend.ErrGoalDisabled, 503, "goal_disabled"},
		{"unavailable", backend.ErrGoalUnavailable, 503, "goal_unavailable"},
		{"stale", backend.ErrGoalStale, 409, "goal_stale"},
		{"private", errors.New("private provider credential"), 503, "goal_unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := &goalDirectoryFixture{want: identity, pageErr: test.err}
			handler, output := goalDirectoryHandler(t, fixture, nil)
			response := goalRequest(handler, http.MethodGet, "goal?view=directory", "")
			if response.Code != test.code || !strings.Contains(response.Body.String(), test.want) ||
				strings.Contains(response.Body.String(), "credential") || strings.Contains(output.String(), "credential") {
				t.Fatal(response.Code, response.Body.String(), output.String())
			}
		})
	}

	missing := &goalDirectoryFixture{want: identity, fieldErr: backend.ErrGoalMissing}
	present := func(context.Context, backend.Identity, backend.GoalDirectoryScope, string, backend.GoalDirectoryField, *string) (*string, error) {
		t.Fatal("missing field reached the presenter")
		return nil, nil
	}
	handler, _ := goalDirectoryHandler(t, missing, present)
	response := goalRequest(handler, http.MethodGet, "goal?view=directory&scope=scope_one&id="+goalDirectoryTestID(1)+"&field=objective", "")
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "goal_missing") {
		t.Fatal(response.Code, response.Body.String())
	}

	objective := "private objective"
	withdrawn := &goalDirectoryFixture{want: identity, fieldValue: &objective}
	handler, output := goalDirectoryHandler(t, withdrawn, func(context.Context, backend.Identity, backend.GoalDirectoryScope, string, backend.GoalDirectoryField, *string) (*string, error) {
		return nil, errors.New("private authorization reason")
	})
	response = goalRequest(handler, http.MethodGet, "goal?view=directory&scope=scope_one&id="+goalDirectoryTestID(1)+"&field=objective", "")
	if response.Code != http.StatusForbidden || withdrawn.fieldCalls != 1 ||
		strings.Contains(response.Body.String(), "private") || strings.Contains(output.String(), "private") {
		t.Fatal(response.Code, response.Body.String(), output.String())
	}

	unsupported := &goalDirectoryFixture{want: identity}
	output = new(bytes.Buffer)
	handler, err := NewBackendHandler(BackendOptions{AllowedOrigins: []string{"https://example.test"}, Logger: log.New(output, "", 0), Resolver: BackendResolverFunc(func(context.Context, ResolveRequest) (BackendTarget, error) {
		return BackendTarget{Identity: identity, Operations: backend.Operations{Verify: unsupported}, Capabilities: Capabilities{GoalRead: true}}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	response = goalRequest(handler, http.MethodGet, "goal?view=directory", "")
	if response.Code != http.StatusNotImplemented || !strings.Contains(response.Body.String(), "goal_unsupported") {
		t.Fatal(response.Code, response.Body.String())
	}
}

func TestGoalDirectoryHTTPRechecksCancellationBeforePublishing(t *testing.T) {
	identity := backend.Identity{BackendID: "fixture", ScopeKey: "member", ConversationID: "trusted", Directory: "/workspace", Generation: "one"}
	request := func(t *testing.T, handler *Handler, ctx context.Context, path string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/codex/conversations/opaque/"+path, nil).WithContext(ctx)
		request.Header.Set("Origin", "https://example.test")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	assertUnavailable := func(t *testing.T, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"goal_unavailable"`) {
			t.Fatal(response.Code, response.Body.String())
		}
	}

	for _, test := range []struct {
		name string
		err  error
	}{
		{name: "page"},
		{name: "late stale page", err: backend.ErrGoalStale},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			fixture := &goalDirectoryFixture{want: identity, cancel: cancel, pageErr: test.err, pages: map[backend.GoalDirectoryContinuation]backend.GoalDirectoryPage{
				"": {Scope: "scope_one", Goals: []backend.GoalDirectoryEntry{}},
			}}
			handler, _ := goalDirectoryHandler(t, fixture, nil)
			assertUnavailable(t, request(t, handler, ctx, "goal?view=directory"))
		})
	}

	expiredLiteral := "private objective"
	for _, test := range []struct {
		name  string
		err   error
		value *string
	}{
		{name: "late missing field", err: backend.ErrGoalMissing},
		{name: "expired literal", value: &expiredLiteral},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			fixture := &goalDirectoryFixture{want: identity, cancel: cancel, fieldErr: test.err, fieldValue: test.value}
			presenterCalls := 0
			handler, _ := goalDirectoryHandler(t, fixture, func(context.Context, backend.Identity, backend.GoalDirectoryScope, string, backend.GoalDirectoryField, *string) (*string, error) {
				presenterCalls++
				return test.value, nil
			})
			path := "goal?view=directory&scope=scope_one&id=" + goalDirectoryTestID(1) + "&field=objective"
			assertUnavailable(t, request(t, handler, ctx, path))
			if fixture.fieldCalls != 1 || presenterCalls != 0 {
				t.Fatalf("field reads %d, presenter calls %d", fixture.fieldCalls, presenterCalls)
			}
		})
	}
}

func TestGoalHTTPOptionalGrantsAndStrictMutation(t *testing.T) {
	g := goalFixture()
	expected, _ := json.Marshal(g)
	valid := `{"action":"edit","expectedGoal":` + string(expected) + `,"objective":"Updated","tokenBudget":null}`
	for _, test := range []struct {
		name, body   string
		cap, support bool
		status       int
	}{
		{"edit", valid, true, true, 200}, {"denied", valid, false, true, 403}, {"unsupported", valid, true, false, 501},
		{"duplicate", strings.Replace(valid, `"action":"edit"`, `"action":"edit","action":"clear"`, 1), true, true, 400},
		{"case", strings.Replace(valid, `"action"`, `"Action"`, 1), true, true, 400},
		{"provenance", strings.TrimSuffix(valid, "}") + `,"origin":"user"}`, true, true, 400},
		{"routing", strings.TrimSuffix(valid, "}") + `,"threadId":"other"}`, true, true, 400},
		{"status with budget", strings.Replace(valid, `"edit"`, `"resume"`, 1), true, true, 400},
		{"bad budget", strings.Replace(valid, `"tokenBudget":null`, `"tokenBudget":0`, 1), true, true, 400},
		{"no expected", `{"action":"clear"}`, true, true, 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := &goalFixtureProvider{snapshot: backend.GoalSnapshot{ThreadID: "trusted", Goal: &g}}
			w := goalRequest(goalFixtureHandler(t, p, Capabilities{GoalWrite: test.cap}, test.support), "POST", "goal", test.body)
			if w.Code != test.status || (p.writes > 0) != (test.status == 200) {
				t.Fatal(w.Code, w.Body.String(), p.writes)
			}
		})
	}
	for _, kind := range []string{"read", "empty", "disabled", "wrong-thread"} {
		t.Run(kind, func(t *testing.T) {
			p := &goalFixtureProvider{snapshot: backend.GoalSnapshot{ThreadID: "trusted", Goal: &g}}
			status := 200
			switch kind {
			case "empty":
				p.snapshot.Goal = nil
			case "disabled":
				p.err = backend.ErrGoalDisabled
				status = 503
			case "wrong-thread":
				p.snapshot.ThreadID = "other"
				status = 503
			}
			w := goalRequest(goalFixtureHandler(t, p, Capabilities{GoalRead: true}, true), "GET", "goal", "")
			if w.Code != status || p.reads != 1 {
				t.Fatal(w.Code, w.Body.String(), p.reads)
			}
			if kind == "disabled" && !strings.Contains(w.Body.String(), "goal_disabled") {
				t.Fatal(w.Body.String())
			}
		})
	}
}
func TestStopUsesInterruptOnlyGrantAndRedactsGoal(t *testing.T) {
	for _, partial := range []bool{false, true} {
		p := &goalFixtureProvider{stop: backend.StopResult{GoalPaused: true, Interrupted: true, Goal: func() *backend.Goal { g := goalFixture(); g.Status = backend.GoalPaused; return &g }()}}
		if partial {
			p.err = errors.New("private native diagnostic")
			p.stop.Interrupted = false
			p.stop.InterruptError = "private objective or provider diagnostic"
		}
		w := goalRequest(goalFixtureHandler(t, p, Capabilities{Interrupt: true}, true), "POST", "interrupt", "{}")
		status := 202
		if partial {
			status = 503
		}
		if w.Code != status || p.stops != 1 || strings.Contains(w.Body.String(), "Private objective") || strings.Contains(w.Body.String(), "tokenBudget") || strings.Contains(w.Body.String(), "diagnostic") || strings.Contains(w.Body.String(), `"goal"`) {
			t.Fatal(w.Code, w.Body.String(), p.stops)
		}
		if partial && !strings.Contains(w.Body.String(), "stop_incomplete") {
			t.Fatal(w.Body.String())
		}
	}
}

type scopedGoalFixture struct {
	current                  codex.Goal
	set                      codex.GoalSetParams
	calls                    int
	busy                     bool
	absent                   bool
	readErr, turnErr, setErr error
	threads                  []string
}

func (p *scopedGoalFixture) GetGoal(_ context.Context, thread string) (*codex.Goal, error) {
	p.threads = append(p.threads, thread)
	if p.absent || p.readErr != nil {
		return nil, p.readErr
	}
	return &p.current, nil
}
func (p *scopedGoalFixture) SetGoal(_ context.Context, thread string, params codex.GoalSetParams) (codex.Goal, error) {
	p.threads = append(p.threads, thread)
	p.calls++
	p.set = params
	return p.current, p.setErr
}
func (p *scopedGoalFixture) ClearGoal(context.Context, string, codex.GoalMutationOrigin) (bool, error) {
	p.calls++
	return true, nil
}
func (p *scopedGoalFixture) ActiveTurnID(_ context.Context, thread string) (string, error) {
	p.threads = append(p.threads, thread)
	if p.turnErr != nil {
		return "", p.turnErr
	}
	if p.busy {
		return "active", nil
	}
	return "", nil
}
func TestScopedNativeGoalAdapterConflictAndIdleBoundary(t *testing.T) {
	g := goalFixture()
	p := &scopedGoalFixture{current: codex.Goal{ThreadID: g.ThreadID, Objective: g.Objective, Status: codex.GoalActive, TokensUsed: 100, TimeUsedSeconds: 4, CreatedAt: 1, UpdatedAt: 9}}
	ops := CodexGoalOperations(p, p, nil, p)
	id := backend.Identity{ConversationID: "trusted"}
	text := "Amended"
	m := backend.GoalMutation{Action: backend.GoalEdit, ExpectedGoal: &g, Objective: &text}
	if _, err := ops.GoalWrite.MutateGoal(context.Background(), id, m); err != nil || p.calls != 1 || p.set.Origin != codex.GoalOriginUser || p.set.Status != nil || p.set.TokenBudget.Present {
		t.Fatal(err, p.calls, p.set)
	}
	p.busy = true
	if _, err := ops.GoalWrite.MutateGoal(context.Background(), id, m); !errors.Is(err, backend.ErrGoalEditBusy) || p.calls != 1 {
		t.Fatal(err, p.calls)
	}
	p.busy = false
	g.Objective = "Stale"
	if _, err := ops.GoalWrite.MutateGoal(context.Background(), id, m); !errors.Is(err, backend.ErrGoalConflict) || p.calls != 1 {
		t.Fatal(err, p.calls)
	}
	if empty := CodexGoalOperations(nil, nil, nil, nil); empty.GoalRead != nil || empty.GoalWrite != nil || empty.Stop != nil {
		t.Fatal("unsupported groups became available")
	}
}

func TestGoalCreateHTTPStrictMutation(t *testing.T) {
	valid := `{"action":"create","expectedGoal":null,"expectedThreadId":"trusted","objective":"  New objective  "}`
	g, _ := json.Marshal(goalFixture())
	for _, test := range []struct {
		name, body string
		status     int
	}{
		{"create", valid, 200},
		{"configured budget", strings.TrimSuffix(valid, "}") + `,"tokenBudget":null}`, 200},
		{"positive budget", strings.TrimSuffix(valid, "}") + `,"tokenBudget":32}`, 200},
		{"missing null", strings.Replace(valid, `"expectedGoal":null,`, "", 1), 400},
		{"present goal", strings.Replace(valid, `"expectedGoal":null`, `"expectedGoal":`+string(g), 1), 400},
		{"missing thread", strings.Replace(valid, `"expectedThreadId":"trusted",`, "", 1), 400},
		{"wrong thread", strings.Replace(valid, `"trusted"`, `"other"`, 1), 400},
		{"empty thread", strings.Replace(valid, `"trusted"`, `" "`, 1), 400},
		{"null thread", strings.Replace(valid, `"trusted"`, `null`, 1), 400},
		{"numeric thread", strings.Replace(valid, `"trusted"`, `7`, 1), 400},
		{"missing objective", strings.Replace(valid, `,"objective":"  New objective  "`, "", 1), 400},
		{"null objective", strings.Replace(valid, `"  New objective  "`, `null`, 1), 400},
		{"blank objective", strings.Replace(valid, `"  New objective  "`, `" "`, 1), 400},
		{"long objective", strings.Replace(valid, "  New objective  ", strings.Repeat("界", 4001), 1), 400},
		{"invalid UTF-8", strings.Replace(valid, "New objective", string([]byte{0xff}), 1), 400},
		{"bad budget", strings.TrimSuffix(valid, "}") + `,"tokenBudget":0}`, 400},
		{"fraction budget", strings.TrimSuffix(valid, "}") + `,"tokenBudget":1.5}`, 400},
		{"duplicate null", strings.TrimSuffix(valid, "}") + `,"expectedGoal":null}`, 400},
		{"case folded", strings.Replace(valid, "expectedThreadId", "ExpectedThreadId", 1), 400},
		{"routing field", strings.TrimSuffix(valid, "}") + `,"threadId":"trusted"}`, 400},
		{"socket field", strings.TrimSuffix(valid, "}") + `,"socket":"/private/socket"}`, 400},
		{"origin field", strings.TrimSuffix(valid, "}") + `,"origin":"user"}`, 400},
		{"status field", strings.TrimSuffix(valid, "}") + `,"status":"active"}`, 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := &goalFixtureProvider{snapshot: backend.GoalSnapshot{ThreadID: "trusted"}}
			w := goalRequest(goalFixtureHandler(t, p, Capabilities{GoalWrite: true}, true), "POST", "goal", test.body)
			if w.Code != test.status || (p.writes == 1) != (test.status == 200) {
				t.Fatal(w.Code, w.Body.String(), p.writes)
			}
			if test.status == 200 {
				if p.mutation.ExpectedGoal != nil || p.mutation.ExpectedThreadID != "trusted" || p.mutation.Objective == nil || *p.mutation.Objective != "New objective" {
					t.Fatal(p.mutation)
				}
				wire, err := json.Marshal(p.mutation)
				roundTrip, ok := decodeGoalMutation(wire)
				if err != nil || !ok || roundTrip.Action != backend.GoalCreate || roundTrip.ExpectedThreadID != "trusted" || roundTrip.TokenBudget.Present != p.mutation.TokenBudget.Present {
					t.Fatal(string(wire), err, roundTrip, ok)
				}
			}
		})
	}
	for _, action := range []string{"edit", "pause", "resume", "clear"} {
		t.Run(action+" rejects create fields and null", func(t *testing.T) {
			body := `{"action":"` + action + `","expectedGoal":` + string(g)
			if action == "edit" {
				body += `,"objective":"Updated"`
			}
			for _, invalid := range []string{body + `,"expectedThreadId":"trusted"}`, body + `,"expectedThreadId":""}`, strings.Replace(body+`}`, string(g), "null", 1)} {
				p := &goalFixtureProvider{snapshot: backend.GoalSnapshot{ThreadID: "trusted"}}
				w := goalRequest(goalFixtureHandler(t, p, Capabilities{GoalWrite: true}, true), "POST", "goal", invalid)
				if w.Code != 400 || p.writes != 0 {
					t.Fatal(invalid, w.Code, p.writes)
				}
			}
		})
	}
}

func TestGoalCreateHTTPNativeAdmission(t *testing.T) {
	body := `{"action":"create","expectedGoal":null,"expectedThreadId":"trusted","objective":"New objective"}`
	for _, kind := range []string{"default", "null budget", "positive budget", "existing", "complete", "busy", "unknown idle", "missing idle reader", "disabled", "read failure", "malformed goal", "changed identity", "unauthorized", "foreign origin", "unknown write"} {
		t.Run(kind, func(t *testing.T) {
			budget := int64(100)
			p := &scopedGoalFixture{absent: true, current: codex.Goal{ThreadID: "trusted", Objective: "New objective", Status: codex.GoalActive, TokenBudget: &budget, CreatedAt: 7, UpdatedAt: 8}}
			var turns GoalTurnReader = p
			payload, origin, thread := body, "https://example.test", "trusted"
			grant, status, code := true, 200, ""
			switch kind {
			case "null budget":
				payload = strings.TrimSuffix(body, "}") + `,"tokenBudget":null}`
			case "positive budget":
				payload = strings.TrimSuffix(body, "}") + `,"tokenBudget":32}`
				budget = 32
			case "existing", "complete", "malformed goal":
				p.absent = false
				if kind == "complete" {
					p.current.Status = codex.GoalComplete
				} else if kind == "malformed goal" {
					p.current.ThreadID = "other"
				}
				status, code = 409, "goal_conflict"
			case "busy":
				p.busy = true
				status, code = 409, "goal_busy"
			case "unknown idle":
				p.turnErr = errors.New("idle observation failed")
				status, code = 503, "goal_unavailable"
			case "missing idle reader":
				turns = nil
				status, code = 503, "goal_unavailable"
			case "disabled":
				p.readErr = codex.ErrGoalsDisabled
				status, code = 503, "goal_disabled"
			case "read failure":
				p.readErr = errors.New("native read failed")
				status, code = 503, "goal_unavailable"
			case "changed identity":
				thread = "replacement"
				status = 400
			case "unauthorized":
				grant, status = false, 403
			case "foreign origin":
				origin, status = "https://foreign.test", 403
			case "unknown write":
				p.setErr = codex.ErrGoalOutcomeUnknown
				status, code = 503, "goal_outcome_unknown"
			}
			ops := CodexGoalOperations(p, p, nil, turns)
			h, err := NewHandler(Options{AllowedOrigins: []string{"https://example.test"}, Logger: log.New(&bytes.Buffer{}, "", 0), Resolver: ResolverFunc(func(context.Context, ResolveRequest) (Target, error) {
				return Target{Client: &fakeClient{}, ThreadID: thread, Directory: "/workspace", Capabilities: Capabilities{GoalWrite: grant}, MutationLock: NewMutationLock(), GoalRead: ops.GoalRead, GoalWrite: ops.GoalWrite}, nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", "/codex/conversations/opaque/goal", strings.NewReader(payload))
			r.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			writes := 0
			if status == 200 || kind == "unknown write" {
				writes = 1
			}
			if w.Code != status || p.calls != writes || (code != "" && !strings.Contains(w.Body.String(), `"code":"`+code+`"`)) {
				t.Fatal(w.Code, w.Body.String(), p.calls)
			}
			for _, actual := range p.threads {
				if actual != "trusted" {
					t.Fatal("browser guard selected native routing", p.threads)
				}
			}
			if writes == 1 {
				if len(p.threads) != 3 || p.set.Origin != codex.GoalOriginUser || p.set.Status == nil || *p.set.Status != codex.GoalActive || p.set.Objective == nil || *p.set.Objective != "New objective" || p.set.TokenBudget.Present != (kind == "null budget" || kind == "positive budget") {
					t.Fatal(p.threads, p.set)
				}
				if kind == "positive budget" && (p.set.TokenBudget.Value == nil || *p.set.TokenBudget.Value != 32) || kind != "positive budget" && p.set.TokenBudget.Value != nil {
					t.Fatal(p.set.TokenBudget)
				}
			}
			if status == 200 {
				var snapshot backend.GoalSnapshot
				if json.Unmarshal(w.Body.Bytes(), &snapshot) != nil || snapshot.ThreadID != "trusted" || snapshot.Goal == nil || !backend.SameGoalIntent(snapshot.Goal, projectGoal(&p.current)) || snapshot.Goal.CreatedAt != 7 || snapshot.Goal.UpdatedAt != 8 {
					t.Fatal("native result was not preserved", w.Body.String())
				}
			}
		})
	}
	t.Run("adapter independently checks thread guard", func(t *testing.T) {
		p := &scopedGoalFixture{absent: true}
		ops := CodexGoalOperations(p, p, nil, p)
		m, ok := decodeGoalMutation([]byte(body))
		if !ok {
			t.Fatal("invalid fixture")
		}
		for _, expected := range []string{"other", ""} {
			m.ExpectedThreadID = expected
			if _, err := ops.GoalWrite.MutateGoal(context.Background(), backend.Identity{ConversationID: "trusted"}, m); !errors.Is(err, backend.ErrGoalConflict) || p.calls != 0 || len(p.threads) != 0 {
				t.Fatal(err, p.calls, p.threads)
			}
		}
	})
}

func TestScopedNativeGoalStatusActionsRemainUnchanged(t *testing.T) {
	for _, action := range []backend.GoalAction{backend.GoalPause, backend.GoalResume, backend.GoalClear} {
		t.Run(string(action), func(t *testing.T) {
			g := goalFixture()
			p := &scopedGoalFixture{current: codex.Goal{ThreadID: g.ThreadID, Objective: g.Objective, Status: codex.GoalActive, CreatedAt: 1, UpdatedAt: 2}}
			ops := CodexGoalOperations(p, p, nil, p)
			if _, err := ops.GoalWrite.MutateGoal(context.Background(), backend.Identity{ConversationID: "trusted"}, backend.GoalMutation{Action: action, ExpectedGoal: &g}); err != nil || p.calls != 1 {
				t.Fatal(err, p.calls)
			}
			if action != backend.GoalClear {
				status := codex.GoalPaused
				if action == backend.GoalResume {
					status = codex.GoalActive
				}
				if p.set.Origin != codex.GoalOriginUser || p.set.Status == nil || *p.set.Status != status || p.set.Objective != nil || p.set.TokenBudget.Present {
					t.Fatal(p.set)
				}
			}
		})
	}
}

type goalDirectoryWriterFunc func(context.Context, backend.Identity, backend.GoalDirectoryMutation) (backend.GoalDirectoryMutationResult, error)

func (f goalDirectoryWriterFunc) MutateGoalDirectory(ctx context.Context, id backend.Identity, change backend.GoalDirectoryMutation) (backend.GoalDirectoryMutationResult, error) {
	return f(ctx, id, change)
}

func TestGoalDirectoryHTTPMutation(t *testing.T) {
	id := goalDirectoryTestID(65)
	for _, test := range []struct {
		name, change, code    string
		deny, unsupported     bool
		duplicateOrigin       bool
		oversize              bool
		origin                string
		producerErr           error
		cross, cancel         bool
		wantStatus, wantCalls int
		wantAction            backend.GoalAction
		budget                string
	}{
		{name: "create default", change: `"action":"create","objective":"  New goal  "`, wantStatus: 200, wantCalls: 1, wantAction: backend.GoalCreate},
		{name: "edit preserves budget", change: `"action":"edit","id":"` + id + `","objective":"Reword"`, wantStatus: 200, wantCalls: 1, wantAction: backend.GoalEdit},
		{name: "edit clears budget", change: `"action":"edit","id":"` + id + `","tokenBudget":null`, wantStatus: 200, wantCalls: 1, wantAction: backend.GoalEdit, budget: "null"},
		{name: "edit sets exact budget", change: `"action":"edit","id":"` + id + `","tokenBudget":9223372036854775807`, wantStatus: 200, wantCalls: 1, wantAction: backend.GoalEdit, budget: "9223372036854775807"},
		{name: "pause", change: `"action":"pause","id":"` + id + `"`, wantStatus: 200, wantCalls: 1, wantAction: backend.GoalPause},
		{name: "resume", change: `"action":"resume","id":"` + id + `"`, wantStatus: 200, wantCalls: 1, wantAction: backend.GoalResume},
		{name: "clear", change: `"action":"clear","id":"` + id + `"`, wantStatus: 200, wantCalls: 1, wantAction: backend.GoalClear},
		{name: "read grant only", deny: true, wantStatus: 403},
		{name: "opaque origin rejection", origin: "https://other.example.test", wantStatus: 403},
		{name: "ambiguous origin rejection", duplicateOrigin: true, wantStatus: 403},
		{name: "body bound", oversize: true, wantStatus: 413},
		{name: "singleton writer is not directory support", unsupported: true, wantStatus: 501, code: "goal_unsupported"},
		{name: "stale", producerErr: backend.ErrGoalStale, wantStatus: 409, code: "goal_stale", wantCalls: 1},
		{name: "missing", producerErr: backend.ErrGoalMissing, wantStatus: 404, code: "goal_missing", wantCalls: 1},
		{name: "disabled", producerErr: backend.ErrGoalDisabled, wantStatus: 503, code: "goal_disabled", wantCalls: 1},
		{name: "busy", producerErr: backend.ErrGoalEditBusy, wantStatus: 409, code: "goal_busy", wantCalls: 1},
		{name: "uncertain", producerErr: backend.ErrGoalOutcomeUnknown, wantStatus: 503, code: "goal_outcome_unknown", wantCalls: 1},
		{name: "private diagnostic", producerErr: errors.New("private adapter diagnostic"), wantStatus: 503, code: "goal_unavailable", wantCalls: 1},
		{name: "crossed result", cross: true, wantStatus: 503, code: "goal_outcome_unknown", wantCalls: 1},
		{name: "canceled result", cancel: true, wantStatus: 503, code: "goal_outcome_unknown", wantCalls: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			identity := backend.Identity{BackendID: "fixture", ScopeKey: "trusted_scope", ConversationID: "native_target", Directory: "/workspace", Generation: "one"}
			reader := &goalDirectoryFixture{want: identity}
			singleton := &goalFixtureProvider{}
			lock := NewMutationLock()
			calls := 0
			write := goalDirectoryWriterFunc(func(ctx context.Context, got backend.Identity, change backend.GoalDirectoryMutation) (backend.GoalDirectoryMutationResult, error) {
				calls++
				action := test.wantAction
				if action == "" {
					action = backend.GoalEdit
				}
				if got != identity || change.Scope != "scope_one" || change.Action != action ||
					(action == backend.GoalCreate && change.ID != "" || action != backend.GoalCreate && change.ID != id) {
					t.Fatalf("crossed writer admission: %+v %+v", got, change)
				}
				if len(lock.(*mutationLock).permit) != 0 {
					t.Fatal("mutation lock was not held")
				}
				if action == backend.GoalCreate && (change.Objective == nil || *change.Objective != "New goal") {
					t.Fatalf("unexpected create objective: %v", change.Objective)
				}
				budget, err := json.Marshal(change.TokenBudget)
				if err != nil || change.TokenBudget.Present != (test.budget != "") ||
					change.TokenBudget.Present && string(budget) != test.budget {
					t.Fatalf("budget = %+v (%s)", change.TokenBudget, budget)
				}
				if test.cancel {
					cancel()
				}
				resultID := id
				if test.cross {
					resultID = goalDirectoryTestID(66)
				}
				return backend.GoalDirectoryMutationResult{ID: resultID, Scope: "scope_two"}, test.producerErr
			})
			logger := new(bytes.Buffer)
			handler, err := NewBackendHandler(BackendOptions{
				AllowedOrigins: []string{"https://example.test"}, Logger: log.New(logger, "", 0),
				Resolver: BackendResolverFunc(func(_ context.Context, request ResolveRequest) (BackendTarget, error) {
					if !request.Mutation || request.Method != http.MethodPost || request.ID != "opaque" || request.Operation != "goal" {
						t.Fatalf("unexpected resolve: %+v", request)
					}
					ops := backend.Operations{Verify: reader, GoalDirectory: reader, GoalWrite: singleton}
					if !test.unsupported {
						ops.GoalDirectoryWrite = write
					}
					return BackendTarget{
						Identity: identity, Operations: ops, Capabilities: Capabilities{GoalRead: true, GoalWrite: !test.deny}, MutationLock: lock,
					}, nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			change := test.change
			if change == "" {
				change = `"action":"edit","id":"` + id + `","objective":"Reword"`
			}
			payload := `{"scope":"scope_one",` + change + `}`
			if test.oversize {
				payload += strings.Repeat(" ", maxGoalBodyBytes)
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/codex/conversations/opaque/goal?view=directory", strings.NewReader(payload))
			origin := test.origin
			if origin == "" {
				origin = "https://example.test"
			}
			req.Header.Set("Origin", origin)
			if test.duplicateOrigin {
				req.Header.Add("Origin", "https://other.example.test")
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			body := response.Body.String()
			if response.Code != test.wantStatus || calls != test.wantCalls || reader.pageCalls != 0 ||
				reader.fieldCalls != 0 || singleton.writes != 0 || strings.Contains(body+logger.String(), "private adapter diagnostic") {
				t.Fatalf("status = %d, calls = %d, reads = %d/%d, body = %s", response.Code, calls, reader.pageCalls, reader.fieldCalls, body)
			}
			if test.code != "" && (!strings.Contains(body, `"code":"`+test.code+`"`) ||
				strings.Contains(body, "scope_two") || strings.Contains(body, id)) {
				t.Fatalf("unexpected private error: %s", body)
			}
			if test.wantStatus == 200 && body != `{"id":"`+id+`","scope":"scope_two"}`+"\n" {
				t.Fatalf("unexpected result: %s", body)
			}
		})
	}
}

func TestGoalDirectoryMutationRejectsMalformedSelections(t *testing.T) {
	id := goalDirectoryTestID(1)
	for _, body := range []string{
		`{}`, `[]`, `{"scope":"first","scope":"second","action":"create","objective":"Goal"}`,
		`{"scope":"old/scope","action":"create","objective":"Goal"}`,
		`{"scope":"s","action":"create","id":null,"objective":"Goal"}`,
		`{"scope":"s","action":"create","id":"` + id + `","objective":"Goal"}`,
		`{"scope":"s","action":"create","tokenBudget":12}`,
		`{"scope":"s","action":"edit","objective":"Goal"}`,
		`{"scope":"s","action":"edit","id":"` + id + `","objective":null}`,
		`{"scope":"s","action":"edit","id":"` + id + `","objective":"\u0000"}`,
		`{"scope":"s","action":"edit","id":"` + id + `","tokenBudget":0}`,
		`{"scope":"s","action":"edit","id":"` + id + `","tokenBudget":9223372036854775808}`,
		`{"scope":"s","action":"pause","id":"` + id + `","tokenBudget":null}`,
		`{"scope":"s","action":"clear","id":"` + id + `","expectedThreadId":"native"}`,
		`{"scope":"s","action":"replace","id":"` + id + `","objective":"Goal"}`,
		`{"scope":"s","action":"create","objective":"` + strings.Repeat("😀", 4001) + `"}`,
	} {
		if _, ok := decodeGoalDirectoryMutation([]byte(body)); ok {
			t.Fatalf("accepted malformed mutation with body length %d", len(body))
		}
	}
}

func TestGoalDirectoryHTTPNegotiatesAccounting(t *testing.T) {
	identity := backend.Identity{BackendID: "fixture", ScopeKey: "member", ConversationID: "trusted", Directory: "/workspace", Generation: "one"}
	rows := goalDirectoryTestPage(3, 0)
	zero, maximum := int64(0), int64(9223372036854775807)
	rows[0].Accounting = &backend.GoalDirectoryAccounting{TokenBudget: &maximum, TokensUsed: &zero, ActiveMS: &maximum}
	rows[1].Accounting = &backend.GoalDirectoryAccounting{}
	fixture := &goalDirectoryFixture{want: identity, pages: map[backend.GoalDirectoryContinuation]backend.GoalDirectoryPage{
		"": {Scope: "scope_one", Goals: rows},
	}}
	handler, _ := goalDirectoryHandler(t, fixture, nil)
	legacy := goalRequest(handler, http.MethodGet, "goal?view=directory", "")
	if legacy.Code != 200 || strings.Contains(legacy.Body.String(), "accounting") {
		t.Fatalf("legacy directory response = %d %s", legacy.Code, legacy.Body)
	}
	rows[0].Status = backend.GoalDirectoryBudgetLimited
	accounting := goalRequest(handler, http.MethodGet, "goal?view=directory&accounting=true", "")
	var page goalDirectoryPage
	if json.Unmarshal(accounting.Body.Bytes(), &page) != nil || accounting.Code != 200 || len(page.Goals) != 3 ||
		page.Goals[0].Accounting == nil || page.Goals[0].Accounting.TokenBudget == nil || *page.Goals[0].Accounting.TokenBudget != "9223372036854775807" ||
		page.Goals[0].Accounting.TokensUsed == nil || *page.Goals[0].Accounting.TokensUsed != "0" ||
		page.Goals[0].Accounting.ActiveMS == nil || *page.Goals[0].Accounting.ActiveMS != "9223372036854775807" ||
		page.Goals[0].Status != backend.GoalDirectoryBudgetLimited || page.Goals[1].Accounting == nil ||
		*page.Goals[1].Accounting != (goalDirectoryAccounting{}) || page.Goals[2].Accounting != nil || fixture.fieldCalls != 0 {
		t.Fatalf("accounting projection = %d %s", accounting.Code, accounting.Body)
	}
}
