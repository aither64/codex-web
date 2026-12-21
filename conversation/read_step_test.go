package conversation

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
)

type steppedReadFixture struct {
	goalDirectoryFixture
	detailsCalls int
	page         backend.GoalDirectoryPage
	values       []backend.GoalDirectoryFieldValue
	err          error
}

func (f *steppedReadFixture) ReadPage(_ context.Context, id backend.Identity, _ backend.HistoryCursor) (backend.TranscriptPage, error) {
	return backend.TranscriptPage{Transcript: backend.Transcript{
		ThreadID: id.ConversationID, Entries: []backend.TranscriptEntry{},
	}}, f.err
}

func (f *steppedReadFixture) ReadGoalPageWithDetails(context.Context, backend.Identity) (backend.GoalDirectoryPage, []backend.GoalDirectoryFieldValue, error) {
	f.detailsCalls++
	return f.page, f.values, f.err
}

func TestReadStepHTTPAuthorizationAndContents(t *testing.T) {
	id := backend.Identity{BackendID: "fixture", ScopeKey: "member", ConversationID: "trusted", Directory: "/workspace", Generation: "one"}
	token := strings.Repeat("a", 64)
	const details = "goal?view=directory&accounting=true&details=auto"
	const field = "goal?view=directory&scope=scope_one&id=00000000000000000000000000000001&field=objective"
	for _, tc := range []struct {
		name, path, method string
		step               []string
		qualified          bool
		code               int
		reads              int
	}{
		{"page progression", "thread/page", "GET", []string{"1"}, true, 202, 1},
		{"field progression", field, "GET", []string{"1"}, true, 202, 1},
		{"bundle progression", details, "GET", []string{"1"}, true, 202, 1},
		{"same handle", details, "GET", []string{token}, true, 503, 1},
		{"unoffered client", "thread/page", "GET", nil, true, 503, 1},
		{"unqualified capability", details, "GET", []string{"1"}, false, 403, 1},
		{"duplicate header", details, "GET", []string{"1", "1"}, true, 400, 0},
		{"invalid header", details, "GET", []string{"1, " + token}, true, 400, 0},
		{"empty header", details, "GET", []string{""}, true, 400, 0},
		{"write forbidden", "goal?view=directory", "POST", []string{"1"}, true, 400, 0},
		{"summary remains one-shot", "goal?view=directory&accounting=true&objective=auto", "GET", []string{"1"}, true, 400, 0},
		{"different query", details + "&cursor=opaque", "GET", []string{"1"}, true, 400, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			progress := &backend.ReadProgress{Continuation: token}
			f := &steppedReadFixture{goalDirectoryFixture: goalDirectoryFixture{want: id, fieldErr: progress}, err: progress}
			calls := 0
			w := httptest.NewRecorder()
			h, err := NewBackendHandler(BackendOptions{
				AllowedOrigins: []string{"https://example.test"},
				Resolver: BackendResolverFunc(func(_ context.Context, r ResolveRequest) (BackendTarget, error) {
					calls++
					expected := ""
					if len(tc.step) == 1 {
						expected = tc.step[0]
					}
					if r.ReadStep != expected {
						t.Error("resolver did not receive the exact step")
					}
					w.Header().Set("X-Workspace-Send-Frontier", "fixture")
					return BackendTarget{
						Identity: id, Operations: backend.Operations{Verify: f, Page: f, GoalDirectory: f},
						Capabilities: Capabilities{Read: true, GoalRead: true, ReadSteps: tc.qualified},
						PresentGoalField: func(context.Context, backend.Identity, backend.GoalDirectoryScope, string,
							backend.GoalDirectoryField, *string) (*string, error) {
							t.Error("an advancing response presented a literal")
							return nil, backend.ErrGoalUnavailable
						},
					}, nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(tc.method, "/codex/conversations/opaque/"+tc.path, nil)
			r.Header.Set("Origin", "https://example.test")
			for _, step := range tc.step {
				r.Header.Add(ReadStepHeader, step)
			}
			h.ServeHTTP(w, r)
			if w.Code != tc.code || calls != tc.reads {
				t.Fatalf("status %d or resolver calls %d, want %d/%d", w.Code, calls, tc.code, tc.reads)
			}
			if tc.code == http.StatusAccepted {
				var reply map[string]string
				if json.Unmarshal(w.Body.Bytes(), &reply) != nil || len(reply) != 1 || reply["continuation"] != token ||
					w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Workspace-Send-Frontier") != "" {
					t.Fatal("progress carried another header, field, or invalid continuation")
				}
			} else if strings.Contains(w.Body.String(), token) {
				t.Fatal("a refusal disclosed progress")
			}
		})
	}
}

func TestGoalDirectoryDetailsHTTPValidatesWholeFieldSet(t *testing.T) {
	id := backend.Identity{BackendID: "fixture", ScopeKey: "member", ConversationID: "trusted", Directory: "/workspace", Generation: "one"}
	for _, tc := range []struct {
		name string
		code int
	}{
		{"exact", 200}, {"missing", 502}, {"crossed", 502}, {"duplicate", 502}, {"reordered", 502},
		{"null objective", 502}, {"presenter denial", 403}, {"absent capability", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := backend.GoalDirectoryPage{Scope: "fixture_scope", Goals: goalDirectoryTestPage(2, 0)}
			var zero int64
			for i := range page.Goals {
				page.Goals[i].Status = backend.GoalDirectoryBlocked
				page.Goals[i].Accounting = &backend.GoalDirectoryAccounting{TokensUsed: &zero, ActiveMS: &zero}
			}
			text := " literal field "
			values := make([]backend.GoalDirectoryFieldValue, 0, 6)
			for _, selection := range page.AutomaticDetailsSelection() {
				value := &text
				if selection.Field == backend.GoalDirectoryWaitFor {
					value = nil
				}
				values = append(values, backend.GoalDirectoryFieldValue{Scope: page.Scope,
					GoalDirectoryFieldSelection: selection, Value: value})
			}
			switch tc.name {
			case "missing":
				values = values[:5]
			case "crossed":
				values[4].Scope = "other"
			case "duplicate":
				values[4] = values[3]
			case "reordered":
				values[4], values[5] = values[5], values[4]
			case "null objective":
				values[0].Value = nil
			}
			f := &steppedReadFixture{goalDirectoryFixture: goalDirectoryFixture{want: id}, page: page, values: values}
			presented := 0
			h, err := NewBackendHandler(BackendOptions{
				AllowedOrigins: []string{"https://example.test"},
				Resolver: BackendResolverFunc(func(context.Context, ResolveRequest) (BackendTarget, error) {
					return BackendTarget{
						Identity: id, Operations: backend.Operations{Verify: f, GoalDirectory: f},
						Capabilities: Capabilities{GoalRead: true, ReadSteps: tc.name != "absent capability"},
						PresentGoalField: func(_ context.Context, actual backend.Identity, scope backend.GoalDirectoryScope, goal string,
							field backend.GoalDirectoryField, value *string) (*string, error) {
							presented++
							if actual != id || scope != page.Scope || goal != values[presented-1].ID || field != values[presented-1].Field {
								t.Error("presenter did not receive exact selected field")
							}
							if tc.name == "presenter denial" && presented == 4 {
								return nil, backend.ErrGoalFieldDenied
							}
							return value, nil
						},
					}, nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("GET", "/codex/conversations/opaque/goal?view=directory&accounting=true&details=auto", nil)
			r.Header.Set(ReadStepHeader, "1")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.code {
				t.Fatalf("details status %d, want %d", w.Code, tc.code)
			}
			switch tc.name {
			case "exact":
				var reply struct {
					Goals  []goalDirectoryRow
					Fields []goalDirectoryField
				}
				if json.Unmarshal(w.Body.Bytes(), &reply) != nil || len(reply.Goals) != 2 || len(reply.Fields) != 6 ||
					*reply.Goals[0].Accounting.TokensUsed != "0" || reply.Fields[4].Value != nil ||
					reply.Fields[5].Value != nil || presented != 6 || f.detailsCalls != 1 {
					t.Fatal("exact details lost accounting or selected fields")
				}
			case "presenter denial":
				if presented != 4 || strings.Contains(w.Body.String(), text) || !strings.Contains(w.Body.String(), "goal_field_denied") {
					t.Fatal("field denial disclosed values or lost its typed status")
				}
			default:
				if presented != 0 || strings.Contains(w.Body.String(), text) {
					t.Fatal("partial details were presented")
				}
			}
		})
	}
}
