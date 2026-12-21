package backend_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
)

const (
	goalID       = "0123456789abcdef0123456789abcdef"
	parentID     = "11111111111111111111111111111111"
	replacedBy   = "22222222222222222222222222222222"
	missingID    = "33333333333333333333333333333333"
	goalScope    = backend.GoalDirectoryScope("opaque-scope")
	goalNext     = backend.GoalDirectoryContinuation("opaque-next")
	conversation = "trusted-conversation"
)

type singletonGoalReader struct{ calls int }

func (reader *singletonGoalReader) ReadGoal(_ context.Context, id backend.Identity) (backend.GoalSnapshot, error) {
	reader.calls++
	return backend.GoalSnapshot{ThreadID: id.ConversationID}, nil
}

type representativeGoalDirectory struct {
	want       backend.Identity
	pageCalls  int
	fieldCalls int
	pageErr    error
	fieldErr   error
}

func (reader *representativeGoalDirectory) ReadGoalPage(_ context.Context, id backend.Identity, continuation backend.GoalDirectoryContinuation) (backend.GoalDirectoryPage, error) {
	reader.pageCalls++
	if id != reader.want {
		return backend.GoalDirectoryPage{}, backend.ErrGoalUnavailable
	}
	if reader.pageErr != nil {
		return backend.GoalDirectoryPage{}, reader.pageErr
	}
	if continuation == goalNext {
		rows := make([]backend.GoalDirectoryEntry, 4)
		for i := range rows {
			rows[i] = backend.GoalDirectoryEntry{ID: fmt.Sprintf("%032x", i+200), Status: backend.GoalDirectoryActive, Revision: 1}
		}
		return backend.GoalDirectoryPage{Scope: goalScope, Goals: rows}, nil
	}
	if continuation != "" {
		return backend.GoalDirectoryPage{}, backend.ErrGoalStale
	}
	rows := make([]backend.GoalDirectoryEntry, 64)
	rows[0] = backend.GoalDirectoryEntry{
		ID: goalID, Status: backend.GoalDirectoryBlocked, Revision: 3, Turns: 0,
		Parent: pointer(parentID), ReplacedBy: pointer(replacedBy),
	}
	rows[1] = backend.GoalDirectoryEntry{
		ID: parentID, Status: backend.GoalDirectoryCompleted, Revision: 1, Turns: 2,
	}
	for i := 2; i < len(rows); i++ {
		rows[i] = backend.GoalDirectoryEntry{ID: fmt.Sprintf("%032x", i+100), Status: backend.GoalDirectoryPaused, Revision: 1}
	}
	return backend.GoalDirectoryPage{Scope: goalScope, Goals: rows, Next: pointerContinuation(goalNext)}, nil
}

func (reader *representativeGoalDirectory) ReadGoalField(_ context.Context, id backend.Identity, scope backend.GoalDirectoryScope, goal string, field backend.GoalDirectoryField) (*string, error) {
	reader.fieldCalls++
	if id != reader.want || scope != goalScope {
		return nil, backend.ErrGoalStale
	}
	if reader.fieldErr != nil {
		return nil, reader.fieldErr
	}
	if goal != goalID && goal != parentID {
		return nil, backend.ErrGoalMissing
	}
	if field == backend.GoalDirectoryBlocker || field == backend.GoalDirectoryWaitFor {
		return nil, nil
	}
	value := " literal objective \n"
	return &value, nil
}

func pointer(value string) *string { return &value }

func TestGoalDirectoryIsIndependentAndUsesTrustedIdentity(t *testing.T) {
	id := backend.Identity{BackendID: "fixture", ScopeKey: "member", ConversationID: conversation, Directory: "/trusted", Generation: "generation"}
	singleton := new(singletonGoalReader)
	directory := &representativeGoalDirectory{want: id}
	operations := backend.Operations{GoalRead: singleton, GoalDirectory: directory}

	snapshot, err := operations.GoalRead.ReadGoal(t.Context(), id)
	if err != nil || snapshot.ThreadID != conversation || snapshot.Goal != nil || singleton.calls != 1 {
		t.Fatalf("singleton absence changed: snapshot=%+v calls=%d err=%v", snapshot, singleton.calls, err)
	}
	page, err := operations.GoalDirectory.ReadGoalPage(t.Context(), id, "")
	if err != nil || !page.Valid() || len(page.Goals) != 64 || page.Goals[0].ID != goalID || page.Next == nil || *page.Next != goalNext ||
		directory.pageCalls != 1 || directory.fieldCalls != 0 {
		t.Fatalf("directory page = %+v, pages=%d fields=%d err=%v", page, directory.pageCalls, directory.fieldCalls, err)
	}
	later, err := operations.GoalDirectory.ReadGoalPage(t.Context(), id, *page.Next)
	if err != nil || !later.Valid() || len(later.Goals) != 4 || later.Next != nil || directory.pageCalls != 2 {
		t.Fatalf("directory continuation = %+v, pages=%d err=%v", later, directory.pageCalls, err)
	}
	value, err := operations.GoalDirectory.ReadGoalField(t.Context(), id, page.Scope, page.Goals[0].ID, backend.GoalDirectoryObjective)
	if err != nil || !backend.GoalDirectoryObjective.Valid(value) || value == nil || *value != " literal objective \n" ||
		directory.pageCalls != 2 || directory.fieldCalls != 1 {
		t.Fatalf("directory field = %q, pages=%d fields=%d err=%v", valueOrEmpty(value), directory.pageCalls, directory.fieldCalls, err)
	}

	// The operation is independently optional. Its presence does not fabricate
	// a singleton reader, and a singleton does not imply directory support.
	if (backend.Operations{GoalDirectory: directory}).GoalRead != nil ||
		(backend.Operations{GoalRead: singleton}).GoalDirectory != nil {
		t.Fatal("optional goal contracts became implicit")
	}
}

func TestGoalDirectoryOutcomesStayDistinct(t *testing.T) {
	id := backend.Identity{ConversationID: conversation}
	for _, outcome := range []error{
		backend.ErrGoalDisabled,
		backend.ErrGoalUnsupported,
		backend.ErrGoalUnavailable,
		backend.ErrGoalStale,
	} {
		reader := &representativeGoalDirectory{want: id, pageErr: outcome}
		if _, err := reader.ReadGoalPage(t.Context(), id, ""); !errors.Is(err, outcome) {
			t.Fatalf("page error = %v, want %v", err, outcome)
		}
		for _, other := range []error{backend.ErrGoalDisabled, backend.ErrGoalUnsupported, backend.ErrGoalUnavailable, backend.ErrGoalStale, backend.ErrGoalMissing} {
			if other != outcome && errors.Is(outcome, other) {
				t.Fatalf("%v aliases %v", outcome, other)
			}
		}
	}
	reader := &representativeGoalDirectory{want: id}
	if value, err := reader.ReadGoalField(t.Context(), id, goalScope, parentID, backend.GoalDirectoryObjective); err != nil || value == nil {
		t.Fatalf("representative parent field = %q, %v", valueOrEmpty(value), err)
	}
	if _, err := reader.ReadGoalField(t.Context(), id, goalScope, missingID, backend.GoalDirectoryObjective); !errors.Is(err, backend.ErrGoalMissing) {
		t.Fatalf("missing field error = %v", err)
	}
	empty := backend.GoalDirectoryPage{Scope: goalScope, Goals: []backend.GoalDirectoryEntry{}}
	if !empty.Valid() {
		t.Fatal("successful empty page was not representable")
	}
	if (backend.GoalDirectoryPage{Scope: goalScope}).Valid() {
		t.Fatal("missing page entries became a proved empty directory")
	}
	if !backend.GoalDirectoryBlocker.Valid(nil) || !backend.GoalDirectoryWaitFor.Valid(nil) || backend.GoalDirectoryObjective.Valid(nil) {
		t.Fatal("null field semantics changed")
	}
}

func TestGoalDirectoryValidationPreservesBoundsAndLiteralText(t *testing.T) {
	statuses := []backend.GoalDirectoryStatus{
		backend.GoalDirectoryActive,
		backend.GoalDirectoryPaused,
		backend.GoalDirectoryBlocked,
		backend.GoalDirectoryCompleted,
		backend.GoalDirectoryCancelled,
		backend.GoalDirectoryReplaced,
	}
	for _, status := range statuses {
		entry := backend.GoalDirectoryEntry{ID: goalID, Status: status, Revision: 1}
		if !entry.Valid() {
			t.Fatalf("valid status %q rejected", status)
		}
	}
	for name, entry := range map[string]backend.GoalDirectoryEntry{
		"uppercase ID":   {ID: strings.ToUpper(goalID), Status: backend.GoalDirectoryActive, Revision: 1},
		"unknown status": {ID: goalID, Status: "complete", Revision: 1},
		"zero revision":  {ID: goalID, Status: backend.GoalDirectoryActive},
		"negative turns": {ID: goalID, Status: backend.GoalDirectoryActive, Revision: 1, Turns: -1},
		"bad parent":     {ID: goalID, Status: backend.GoalDirectoryActive, Revision: 1, Parent: pointer("short")},
	} {
		if entry.Valid() {
			t.Fatalf("%s was accepted", name)
		}
	}

	rows := make([]backend.GoalDirectoryEntry, 64)
	for i := range rows {
		id := strings.Repeat("0", 30) + string("0123456789abcdef"[i/16]) + string("0123456789abcdef"[i%16])
		rows[i] = backend.GoalDirectoryEntry{ID: id, Status: backend.GoalDirectoryActive, Revision: 1}
	}
	page := backend.GoalDirectoryPage{Scope: goalScope, Goals: rows, Next: pointerContinuation(goalNext)}
	if !page.Valid() {
		t.Fatal("maximum page was rejected")
	}
	duplicate := backend.GoalDirectoryPage{Scope: goalScope, Goals: []backend.GoalDirectoryEntry{rows[0], rows[0]}}
	if duplicate.Valid() {
		t.Fatal("duplicate page ID was accepted")
	}
	short := backend.GoalDirectoryPage{Scope: goalScope, Goals: rows[:1], Next: pointerContinuation(goalNext)}
	if short.Valid() {
		t.Fatal("continuation on a short page was accepted")
	}
	page.Goals = append(page.Goals, backend.GoalDirectoryEntry{ID: goalID, Status: backend.GoalDirectoryActive, Revision: 1})
	if page.Valid() {
		t.Fatal("over-limit page was accepted")
	}

	objective := strings.Repeat("x", 1<<20)
	detail := strings.Repeat("x", 64<<10)
	if !backend.GoalDirectoryObjective.Valid(&objective) || !backend.GoalDirectoryBlocker.Valid(&detail) {
		t.Fatal("maximum literal field was rejected")
	}
	objective += "x"
	detail += "x"
	empty, nul, invalid := "", "x\x00y", string([]byte{0xff})
	if backend.GoalDirectoryObjective.Valid(&objective) || backend.GoalDirectoryWaitFor.Valid(&detail) ||
		backend.GoalDirectoryObjective.Valid(&empty) || backend.GoalDirectoryObjective.Valid(&nul) ||
		backend.GoalDirectoryObjective.Valid(&invalid) {
		t.Fatal("invalid literal field was accepted")
	}
}

func pointerContinuation(value backend.GoalDirectoryContinuation) *backend.GoalDirectoryContinuation {
	return &value
}

func valueOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func TestGoalDirectoryDetailsSelection(t *testing.T) {
	entry := func(id string, status backend.GoalDirectoryStatus) backend.GoalDirectoryEntry {
		return backend.GoalDirectoryEntry{ID: id, Status: status, Revision: 1}
	}
	blocked := entry(goalID, backend.GoalDirectoryBlocked)
	other := entry(replacedBy, backend.GoalDirectoryBlocked)
	completed := entry(parentID, backend.GoalDirectoryCompleted)
	pair := []backend.GoalDirectoryFieldSelection{
		{ID: goalID, Field: backend.GoalDirectoryObjective},
		{ID: replacedBy, Field: backend.GoalDirectoryObjective},
		{ID: goalID, Field: backend.GoalDirectoryBlocker},
		{ID: replacedBy, Field: backend.GoalDirectoryBlocker},
		{ID: goalID, Field: backend.GoalDirectoryWaitFor},
		{ID: replacedBy, Field: backend.GoalDirectoryWaitFor},
	}
	objective := []backend.GoalDirectoryFieldSelection{{ID: goalID, Field: backend.GoalDirectoryObjective}}
	for _, tc := range []struct {
		name string
		rows []backend.GoalDirectoryEntry
		next *backend.GoalDirectoryContinuation
		want []backend.GoalDirectoryFieldSelection
	}{
		{name: "both blocked in page order", rows: []backend.GoalDirectoryEntry{completed, blocked, other}, want: pair},
		{name: "ordinary single blocked", rows: []backend.GoalDirectoryEntry{completed, blocked}, want: objective},
		{name: "ordinary unique active", rows: []backend.GoalDirectoryEntry{other, entry(goalID, backend.GoalDirectoryActive)}, want: objective},
		{name: "terminal singleton", rows: []backend.GoalDirectoryEntry{entry(goalID, backend.GoalDirectoryCompleted)}, want: objective},
		{name: "three unfinished", rows: []backend.GoalDirectoryEntry{blocked, other, entry(missingID, backend.GoalDirectoryPaused)}},
		{name: "continued page", rows: []backend.GoalDirectoryEntry{blocked, other}, next: pointerContinuation(goalNext)},
		{name: "proved empty", rows: []backend.GoalDirectoryEntry{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := backend.GoalDirectoryPage{Scope: goalScope, Goals: tc.rows, Next: tc.next}
			got := page.AutomaticDetailsSelection()
			if len(got) != len(tc.want) {
				t.Fatalf("selected %d output fields, want %d", len(got), len(tc.want))
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("field %d did not match the page selection", i)
				}
			}
		})
	}
}
