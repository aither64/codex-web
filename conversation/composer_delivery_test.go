package conversation_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
)

func TestNeutralComposerDeliveryLookupHasNoFreshFallback(t *testing.T) {
	h, sender, target, _ := neutralFixture(t)
	lock := &lookupMutationLock{}
	target.MutationLock = lock
	attachments := &lookupAttachments{}
	target.Attachments = attachments
	var got []backend.SendRequest
	target.LookupDelivery = func(ctx context.Context, id backend.Identity, input backend.SendRequest) (backend.SendResult, error) {
		if !lock.held || id != target.Identity {
			t.Fatal("lookup ran without the exact identity and destination lock")
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("lookup ran without the operation deadline")
		}
		got = append(got, input)
		return backend.SendResult{Outcome: backend.Pending}, nil
	}
	target.Capabilities.Send = false
	for _, mode := range []string{"steer", "followUp"} {
		body := fmt.Sprintf(`{"message":"  original  ","clientUserMessageId":%q,"retry":true,"delivery":%q}`, attempt, mode)
		w := callNeutral(h, http.MethodPost, "message", body)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"message_pending"`) ||
			!strings.Contains(w.Body.String(), `"clientUserMessageId":"`+attempt+`"`) || lock.held ||
			got[len(got)-1] != (backend.SendRequest{Message: "original", ClientUserMessageID: attempt, Retry: true, Delivery: mode}) {
			t.Fatalf("passive delivery %q = %d %s, lookups %+v", mode, w.Code, w.Body, got)
		}
	}
	target.Capabilities.Send = true
	target.Capabilities.InputDelivery = true
	for _, body := range []string{
		`{"message":"original","clientUserMessageId":"` + attempt + `","retry":true,"delivery":"unknown"}`,
		`{"message":"original","clientUserMessageId":"` + attempt + `","retry":true,"delivery":"followUp","attachmentIds":["blocked"]}`,
		`{"message":"original","clientUserMessageId":"` + attempt + `","delivery":"steer","attachmentIds":["blocked"]}`,
	} {
		if w := callNeutral(h, http.MethodPost, "message", body); w.Code < 400 {
			t.Fatalf("unauthorized delivery = %d %s", w.Code, w.Body)
		}
	}
	if len(got) != 2 || len(sender.sends) != 0 || attachments.prepares != 0 {
		t.Fatal("invalid delivery reached an attachment or native operation")
	}
}

type queueMutationFixture func(context.Context, backend.Identity, backend.QueueMutationRequest) (backend.SendResult, error)

func (f queueMutationFixture) MutateQueue(ctx context.Context, identity backend.Identity, value backend.QueueMutationRequest) (backend.SendResult, error) {
	return f(ctx, identity, value)
}

func TestNeutralQueueMutationAndPassiveRetry(t *testing.T) {
	h, _, target, _ := neutralFixture(t)
	lock := &lookupMutationLock{}
	target.MutationLock = lock
	var fresh, passive []backend.QueueMutationRequest
	mutate := func(records *[]backend.QueueMutationRequest) queueMutationFixture {
		return func(ctx context.Context, identity backend.Identity, req backend.QueueMutationRequest) (backend.SendResult, error) {
			if !lock.held || identity != target.Identity {
				t.Fatal("queue mutation crossed destination")
			}
			*records = append(*records, req)
			return backend.SendResult{Outcome: backend.Accepted,
				Receipt: backend.SendReceipt{ClientUserMessageID: req.ClientUserMessageID}}, ctx.Err()
		}
	}
	target.Operations.QueueMutate = mutate(&fresh)
	target.LookupQueueMutation = mutate(&passive)
	post := func(body string) *httptest.ResponseRecorder {
		return callNeutral(h, http.MethodPost, "queue/mutate", body)
	}
	edit := fmt.Sprintf(`{"action":"edit","queuedSubmissionId":"original-token","clientUserMessageId":%q,"message":"  exact edit  "}`, attempt)
	if w := post(edit); w.Code != http.StatusForbidden {
		t.Fatalf("fresh edit without permission = %+v", w)
	}
	target.Capabilities.QueueMutate = true
	if w := post(edit); w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"turnId":""`) {
		t.Fatalf("fresh edit = %+v", w)
	}
	target.Capabilities.QueueMutate = false
	if w := post(strings.TrimSuffix(edit, "}") + `,"retry":true}`); w.Code != http.StatusAccepted {
		t.Fatalf("passive edit = %+v", w)
	}
	if len(fresh) != 1 || len(passive) != 1 ||
		fresh[0] != (backend.QueueMutationRequest{Action: backend.QueueEdit, QueuedSubmissionID: "original-token",
			ClientUserMessageID: attempt, Message: "exact edit"}) {
		t.Fatalf("unexpected queue actions: fresh=%+v passive=%+v", fresh, passive)
	}
	if recovered := passive[0]; !recovered.Retry {
		t.Fatal("passive queue mutation lost retry")
	}
	bad := fmt.Sprintf(`{"action":"withdraw","queuedSubmissionId":"original-token","clientUserMessageId":%q,"retry":true,"message":null}`, attempt)
	if w := post(bad); w.Code != http.StatusBadRequest || len(passive) != 1 {
		t.Fatalf("withdraw with a message field reached its callback: %+v", w)
	}
	target.LookupQueueMutation = nil
	target.Capabilities.QueueMutate = true
	if w := post(strings.TrimSuffix(edit, "}") + `,"retry":true}`); w.Code != http.StatusForbidden || len(fresh) != 1 {
		t.Fatalf("retry fell back to fresh edit: %+v", w)
	}
}
