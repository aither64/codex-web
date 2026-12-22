package conversation_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
)

type deliveryFixture struct {
	status     backend.DeliveryStatus
	requests   []backend.DeliveryRequest
	err        error
	entries    []backend.DeliveryStatus
	collection *backend.DeliveryCollection
}

func (f *deliveryFixture) Deliveries(context.Context, backend.Identity) (backend.DeliveryCollection, error) {
	if f.collection != nil {
		return *f.collection, f.err
	}
	entries := f.entries
	if entries == nil {
		entries = []backend.DeliveryStatus{f.status}
	}
	return backend.DeliveryCollection{Version: 1, Scope: f.status.Scope, CanEnqueue: false, DeliveryModes: []string{}, Entries: entries}, f.err
}

func TestDurableDeliveryNegativeProofIsBoundToAuthenticatedCanonicalRequest(t *testing.T) {
	h, _, target, _ := neutralFixture(t)
	input := backend.DeliveryRequest{Version: 1, ClientUserMessageID: attempt, Message: "saved", Delivery: "steer", Selection: strings.Repeat("a", 64)}
	f := &deliveryFixture{}
	target.Operations.Deliveries, target.Capabilities.DurableDelivery = f, true
	body, _ := json.Marshal(input)
	proof := backend.DeliveryNotQueuedProof{Version: 1, Scope: target.Identity.ScopeKey, Request: input}
	proof.Request.AttachmentIDs = []string{}
	f.err = &backend.DeliveryError{Code: "delivery_selection_changed", NotQueued: &proof}
	w := callNeutral(h, "POST", "deliveries", string(body))
	if w.Code != 409 || !strings.Contains(w.Body.String(), `"notQueued":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	f.err = &backend.DeliveryError{Code: "delivery_forbidden", NotQueued: &proof}
	if w := callNeutral(h, "POST", "deliveries", string(body)); w.Code != 503 || strings.Contains(w.Body.String(), `"notQueued":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, mutate := range []func(*backend.DeliveryNotQueuedProof){
		func(p *backend.DeliveryNotQueuedProof) { p.Version = 2 }, func(p *backend.DeliveryNotQueuedProof) { p.Scope = "foreign" },
		func(p *backend.DeliveryNotQueuedProof) { p.Request.Message = "other" }, func(p *backend.DeliveryNotQueuedProof) { p.Request.Selection = strings.Repeat("b", 64) },
		func(p *backend.DeliveryNotQueuedProof) { p.Request.AttachmentIDs = []string{attempt} }, func(p *backend.DeliveryNotQueuedProof) { p.Request.Delivery = "followUp" },
	} {
		changed := proof
		mutate(&changed)
		f.err = &backend.DeliveryError{Code: "delivery_selection_changed", NotQueued: &changed}
		w = callNeutral(h, "POST", "deliveries", string(body))
		if w.Code != 503 || strings.Contains(w.Body.String(), `"notQueued":true`) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}

func TestRetiredDeliveryLeavesCapacityButNeverBecomesAcceptance(t *testing.T) {
	h, _, target, _ := neutralFixture(t)
	f := &deliveryFixture{status: backend.DeliveryStatus{Version: 1, Scope: target.Identity.ScopeKey, Selection: strings.Repeat("a", 64), Sequence: 1, State: "unknown", Retired: true, Message: "saved", Delivery: "steer", CreatedAtMS: 1, UpdatedAtMS: 1}}
	target.Operations.Deliveries, target.Capabilities.DurableDelivery = f, true
	for i := 0; i < 100; i++ {
		v := f.status
		v.ClientUserMessageID = fmt.Sprintf("%032x", i)
		f.entries = append(f.entries, v)
	}
	if w := callNeutral(h, "GET", "deliveries", ""); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	f.entries[0].State = "queued"
	if w := callNeutral(h, "GET", "deliveries", ""); w.Code != 503 {
		t.Fatal(w.Code, w.Body.String())
	}
}
func (f *deliveryFixture) AdmitDelivery(_ context.Context, _ backend.Identity, input backend.DeliveryRequest) (backend.DeliveryStatus, error) {
	f.requests = append(f.requests, input)
	return f.status, f.err
}
func (f *deliveryFixture) Delivery(context.Context, backend.Identity, string) (backend.DeliveryStatus, error) {
	return f.status, f.err
}

func TestDurableDeliveryIsOptInAndSeparateFromNativeSend(t *testing.T) {
	h, b, target, _ := neutralFixture(t)
	f := &deliveryFixture{status: backend.DeliveryStatus{Version: 1, Scope: target.Identity.ScopeKey, ClientUserMessageID: attempt,
		Selection: strings.Repeat("a", 64), Sequence: 1, State: "queued", Message: "saved", Delivery: "steer", CreatedAtMS: 1, UpdatedAtMS: 1}}
	target.Operations.Deliveries = f
	body, _ := json.Marshal(backend.DeliveryRequest{Version: 1, ClientUserMessageID: attempt, Message: "saved", Delivery: "steer", Selection: f.status.Selection})
	if w := callNeutral(h, "POST", "deliveries", string(body)); w.Code != 501 || len(f.requests) != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	target.Capabilities.DurableDelivery = true
	for range 2 {
		w := callNeutral(h, "POST", "deliveries", string(body))
		if w.Code != 202 || strings.Contains(w.Body.String(), `"turnId"`) || !strings.Contains(w.Body.String(), `"state":"queued"`) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	for _, route := range []string{"deliveries", "deliveries/" + attempt} {
		if w := callNeutral(h, "GET", route, ""); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if len(b.sends) != 0 || len(f.requests) != 2 {
		t.Fatal("delivery used native sender")
	}
	f.status.State = "sent"
	if w := callNeutral(h, "GET", "deliveries/"+attempt, ""); w.Code == 200 {
		t.Fatal("invented native acceptance")
	}
}

func TestDurableDeliveryValidationAndSafeErrors(t *testing.T) {
	h, b, target, _ := neutralFixture(t)
	f := &deliveryFixture{}
	target.Operations.Deliveries = f
	target.Capabilities.DurableDelivery = true
	for _, body := range []string{`{}`, `{"version":1,"nativeId":"foreign"}`, `{"version":2}`, `{"version":1,"clientUserMessageId":"../x"}`} {
		if w := callNeutral(h, "POST", "deliveries", body); w.Code != 400 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if len(f.requests) != 0 || len(b.sends) != 0 {
		t.Fatal("invalid input reached provider")
	}
	f.err = &backend.DeliveryError{Code: "delivery_selection_changed"}
	if w := callNeutral(h, "GET", "deliveries", ""); w.Code != 409 || !strings.Contains(w.Body.String(), "delivery_selection_changed") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestDurableDeliveryCollectionOmitsSentOnlyAfterFullValidation(t *testing.T) {
	h, b, target, _ := neutralFixture(t)
	base := backend.DeliveryStatus{Version: 1, Scope: target.Identity.ScopeKey, Selection: strings.Repeat("a", 64), ClientUserMessageID: attempt, Sequence: 1, State: "sent", Message: "original", Delivery: "steer", CreatedAtMS: 1, UpdatedAtMS: 1, Receipt: &backend.SendReceipt{ClientUserMessageID: attempt, TurnID: "original-turn"}}
	entries := []backend.DeliveryStatus{base}
	for i, state := range []string{"queued", "dispatching", "pending", "not_sent", "unknown", "unknown"} {
		row := base
		row.ClientUserMessageID = fmt.Sprintf("%032x", i+1)
		row.Sequence = uint64(i + 2)
		row.State = state
		row.Receipt = nil
		row.Retired = i == 5
		entries = append(entries, row)
	}
	original := backend.DeliveryCollection{Version: 1, Scope: base.Scope, Selection: base.Selection, CanEnqueue: true, DeliveryModes: []string{"steer", "followUp"}, Settings: backend.Settings{Model: "saved-model"}, Entries: entries}
	f := &deliveryFixture{status: base, collection: &original}
	target.Operations.Deliveries = f
	target.Capabilities.DurableDelivery = true
	before, _ := json.Marshal(original)
	w := callNeutral(h, "GET", "deliveries", "")
	var got backend.DeliveryCollection
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	expected := original
	expected.Entries = entries[1:]
	if !reflect.DeepEqual(got, expected) {
		t.Fatal(got, expected)
	}
	after, _ := json.Marshal(original)
	if string(before) != string(after) {
		t.Fatal("provider collection mutated")
	}
	input, _ := json.Marshal(backend.DeliveryRequest{Version: 1, ClientUserMessageID: attempt, Message: base.Message, Delivery: base.Delivery, Selection: base.Selection})
	for _, method := range []string{"GET", "POST", "POST"} {
		route, body := "deliveries/"+attempt, ""
		if method == "POST" {
			route, body = "deliveries", string(input)
		}
		response := callNeutral(h, method, route, body)
		var status backend.DeliveryStatus
		if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil || !reflect.DeepEqual(status, base) {
			t.Fatal(response.Code, response.Body.String(), err)
		}
	}
	if len(b.sends) != 0 || len(f.requests) != 2 {
		t.Fatal("status recovery used native send")
	}
	original.Entries = []backend.DeliveryStatus{base}
	w = callNeutral(h, "GET", "deliveries", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"entries":[]`) {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, name := range []string{"receipt", "duplicate", "scope", "count", "outstanding"} {
		t.Run(name, func(t *testing.T) {
			bad := original
			bad.Entries = []backend.DeliveryStatus{base}
			switch name {
			case "receipt":
				bad.Entries[0].Receipt = nil
			case "duplicate":
				bad.Entries = append(bad.Entries, base)
			case "scope":
				bad.Scope = "foreign"
			case "count":
				for i := 1; i < 121; i++ {
					row := base
					row.ClientUserMessageID = fmt.Sprintf("%032x", i)
					bad.Entries = append(bad.Entries, row)
				}
			case "outstanding":
				for i := 1; i < 22; i++ {
					row := base
					row.ClientUserMessageID = fmt.Sprintf("%032x", i)
					row.State = "queued"
					row.Receipt = nil
					bad.Entries = append(bad.Entries, row)
				}
			}
			f.collection = &bad
			response := callNeutral(h, "GET", "deliveries", "")
			if response.Code != 503 {
				t.Fatal(response.Code, response.Body.String())
			}
		})
	}
}

type deliveryFixtureV2 struct {
	collection backend.DeliveryCollectionV2
	status     backend.DeliveryStatusV2
	input      backend.DeliveryRequestV2
	admits     int
	drops      int
}

func (f *deliveryFixtureV2) DeliveriesV2(context.Context, backend.Identity) (backend.DeliveryCollectionV2, error) {
	return f.collection, nil
}

func (f *deliveryFixtureV2) AdmitDeliveryV2(_ context.Context, _ backend.Identity, input backend.DeliveryRequestV2) (backend.DeliveryStatusV2, error) {
	f.admits++
	f.input = input
	return f.status, nil
}

func (f *deliveryFixtureV2) DeliveryV2(context.Context, backend.Identity, string) (backend.DeliveryStatusV2, error) {
	return f.status, nil
}

func (f *deliveryFixtureV2) DropDeliveryV2(context.Context, backend.Identity, string) (backend.DeliveryStatusV2, error) {
	f.drops++
	return f.status, nil
}

func TestDurableDeliveryV2PreNativeReceiptAndPassiveRead(t *testing.T) {
	h, b, target, _ := neutralFixture(t)
	scope, selection := target.Identity.ScopeKey, strings.Repeat("a", 64)
	f := &deliveryFixtureV2{status: backend.DeliveryStatusV2{
		Version: 2, ClientUserMessageID: attempt, Scope: scope, Sequence: 1, Mode: backend.DeliverySend, State: backend.DeliveryQueued,
	}}
	target.Operations.DeliveriesV2 = f
	body := `{"version":2,"clientUserMessageId":"` + attempt + `","message":"  original  ","selection":"` + selection + `","mode":"send"}`
	if w := callNeutral(h, "POST", "deliveries", body); w.Code != 501 || f.admits != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	target.Capabilities.DurableDeliveryV2 = true

	for range 2 {
		w := callNeutral(h, "POST", "deliveries", body)
		if w.Code != 202 || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), `"state":"queued"`) ||
			strings.Contains(w.Body.String(), "original") || strings.Contains(w.Body.String(), "receipt") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if f.input.Message != "original" {
		t.Fatal("provider did not receive canonical text")
	}
	f.status.State = backend.DeliverySent
	f.status.Receipt = &backend.DeliveryReceiptV2{EventKind: "input_received", EventSequence: 4}
	f.collection = backend.DeliveryCollectionV2{Version: 2, Scope: scope, CanEnqueue: true, Selection: selection,
		Modes: []backend.DeliveryMode{backend.DeliverySend}, Entries: []backend.DeliveryStatusV2{f.status}}
	for _, route := range []string{"deliveries", "deliveries/" + attempt} {
		w := callNeutral(h, "GET", route, "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"eventSequence":4`) || strings.Contains(w.Body.String(), "turnId") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if f.admits != 2 || f.drops != 0 || len(b.sends) != 0 {
		t.Fatal("passive status triggered admission, withdrawal or native send")
	}
	w := callNeutral(h, "DELETE", "deliveries/"+attempt, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"sent"`) || f.drops != 1 {
		t.Fatal(w.Code, w.Body.String(), f.drops)
	}
	f.status.Mode, f.status.State, f.status.Receipt = "", backend.DeliveryWithdrawn, nil
	for _, method := range []string{"DELETE", "POST"} {
		route, input := "deliveries/"+attempt, ""
		if method == "POST" {
			route, input = "deliveries", body
		}
		w := callNeutral(h, method, route, input)
		if w.Code >= 300 || !strings.Contains(w.Body.String(), `"state":"withdrawn"`) || strings.Contains(w.Body.String(), "mode") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}

func TestDurableDeliveryV2RejectsInputBeforeLockOrProvider(t *testing.T) {
	h, b, target, _ := neutralFixture(t)
	f := new(deliveryFixtureV2)
	target.Operations.DeliveriesV2, target.Capabilities.DurableDeliveryV2 = f, true
	r := httptest.NewRequest("POST", "/codex/conversations/application-id/deliveries", strings.NewReader("{}"))
	r.Header.Set("Origin", "https://foreign.test")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := target.MutationLock.Lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer target.MutationLock.Unlock()
	valid := `{"version":2,"clientUserMessageId":"` + attempt + `","message":"input","selection":"` + strings.Repeat("a", 64) + `","mode":"send"}`
	for _, input := range []string{`{}`, strings.Replace(valid, `"version":2`, `"version":1`, 1),
		strings.Replace(valid, `"send"`, `"steer"`, 1), strings.TrimSuffix(valid, "}") + `,"turnId":"unexpected"}`,
		strings.TrimSuffix(valid, "}") + `,"nativeId":"foreign"}`, strings.TrimSuffix(valid, "}") + `,"mode":"send"}`,
		strings.Replace(valid, `"mode"`, `"Mode"`, 1), valid + "{}"} {
		req := httptest.NewRequest("POST", "/codex/conversations/application-id/deliveries", strings.NewReader(input))
		req.Header.Set("Origin", "https://portal.test")
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req.WithContext(ctx))
		cancel()
		if w.Code != 400 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if f.admits != 0 || len(b.identities) != 0 {
		t.Fatal("invalid input reached verifier or provider")
	}
}

func TestDurableDeliveryV2QueueCreationSequenceWithoutQueueID(t *testing.T) {
	h, _, target, _ := neutralFixture(t)
	scope := target.Identity.ScopeKey
	f := &deliveryFixtureV2{status: backend.DeliveryStatusV2{
		Version: 2, Scope: scope, ClientUserMessageID: attempt,
		Sequence: 1, Mode: backend.DeliveryQueue, State: backend.DeliverySent,
		Receipt: &backend.DeliveryReceiptV2{EventKind: "future_turn_queued", EventSequence: 19},
	}}
	target.Operations.DeliveriesV2, target.Capabilities.DurableDeliveryV2 = f, true
	for _, test := range []struct {
		name, kind, queueID string
		sequence            uint64
		want                int
	}{
		{"creation only", "future_turn_queued", "", 19, 200},
		{"proved ID", "future_turn_queued", "queue-id", 19, 200},
		{"edited event is not a creation", "future_turn_edited", "", 19, 503},
		{"missing sequence", "future_turn_queued", "", 0, 503},
		{"invalid ID", "future_turn_queued", "bad/id", 19, 503},
	} {
		t.Run(test.name, func(t *testing.T) {
			f.status.Receipt = &backend.DeliveryReceiptV2{EventKind: test.kind, EventSequence: test.sequence, QueueID: test.queueID}
			w := callNeutral(h, "GET", "deliveries/"+attempt, "")
			if w.Code != test.want {
				t.Fatalf("status = %d, want %d", w.Code, test.want)
			}
			if test.want == 200 && strings.Contains(w.Body.String(), "queueId") != (test.queueID != "") {
				t.Fatal("queue identity was changed")
			}
		})
	}
}
