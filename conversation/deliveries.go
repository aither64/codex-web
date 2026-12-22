package conversation

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/aither64/codex-web/conversation/backend"
)

var deliveryAttemptPattern = regexp.MustCompile(`^([0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)

func validDeliveryStatus(value backend.DeliveryStatus, scope string) bool {
	if value.Version != 1 || value.Scope != scope || !deliveryAttemptPattern.MatchString(value.ClientUserMessageID) ||
		value.Sequence == 0 || !messageDigestPattern.MatchString(value.Selection) || value.CreatedAtMS <= 0 || value.UpdatedAtMS < value.CreatedAtMS ||
		(value.Delivery != "" && value.Delivery != "steer" && value.Delivery != "followUp") || len(value.Failure) > 512 || value.Retired && value.State != "unknown" {
		return false
	}
	if value.State == "sent" {
		return value.Receipt != nil && value.Receipt.ClientUserMessageID == value.ClientUserMessageID && value.Receipt.TurnID != ""
	}
	return value.Receipt == nil && (value.State == "queued" || value.State == "dispatching" || value.State == "pending" || value.State == "not_sent" || value.State == "unknown")
}

func sameDeliveryRequest(a, b backend.DeliveryRequest) bool {
	return a.Version == b.Version && a.ClientUserMessageID == b.ClientUserMessageID && a.Message == b.Message &&
		a.Selection == b.Selection && a.Delivery == b.Delivery && slices.Equal(a.AttachmentIDs, b.AttachmentIDs)
}

func (h *Handler) deliveryError(w http.ResponseWriter, r *http.Request, err error, scope string, input *backend.DeliveryRequest) {
	var disposition *backend.DeliveryError
	if errors.As(err, &disposition) {
		statuses := map[string]int{"delivery_not_found": 404, "delivery_conflict": 409, "delivery_selection_changed": 409,
			"delivery_capacity": 429, "delivery_unavailable": 503, "delivery_forbidden": 403, "delivery_invalid": 400}
		if status := statuses[disposition.Code]; status != 0 {
			body := map[string]any{"error": "Delivery request could not be completed.", "code": disposition.Code}
			if proof := disposition.NotQueued; proof != nil {
				if disposition.Code == "delivery_forbidden" || disposition.Code == "delivery_not_found" || disposition.Code == "delivery_conflict" ||
					input == nil || proof.Version != 1 || proof.Scope != scope || !sameDeliveryRequest(proof.Request, *input) {
					h.serverError(w, r, errors.New("invalid negative delivery proof"))
					return
				}
				body["notQueued"], body["proof"] = true, proof
			}
			writeJSON(w, status, body)
			return
		}
	}
	h.serverError(w, r, err)
}

func (h *Handler) deliveries(w http.ResponseWriter, r *http.Request, target BackendTarget, id string) {
	if !target.Capabilities.DurableDelivery || target.Operations.Deliveries == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "Durable delivery is unavailable.", "code": "durable_delivery_unavailable"})
		return
	}
	provider := target.Operations.Deliveries
	if r.URL.RawQuery != "" || id != "" && !deliveryAttemptPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, "delivery request is invalid")
		return
	}
	if r.Method == http.MethodGet && id == "" {
		collection, err := provider.Deliveries(r.Context(), target.Identity)
		if err != nil {
			h.deliveryError(w, r, err, target.Identity.ScopeKey, nil)
			return
		}
		valid := collection.Version == 1 && collection.Scope == target.Identity.ScopeKey && len(collection.Entries) <= 120 &&
			(!collection.CanEnqueue || messageDigestPattern.MatchString(collection.Selection))
		seen := map[string]bool{}
		outstanding := 0
		for _, entry := range collection.Entries {
			valid = valid && validDeliveryStatus(entry, collection.Scope) && !seen[entry.ClientUserMessageID]
			seen[entry.ClientUserMessageID] = true
			if entry.State != "sent" && entry.State != "not_sent" && !entry.Retired {
				outstanding++
			}
		}
		if !valid || outstanding > 20 {
			h.serverError(w, r, errors.New("invalid delivery collection"))
			return
		}
		// Validate every provider row before selecting the outstanding status view.
		entries := make([]backend.DeliveryStatus, 0, len(collection.Entries))
		for _, entry := range collection.Entries {
			if entry.State != "sent" {
				entries = append(entries, entry)
			}
		}
		collection.Entries = entries
		writeJSON(w, http.StatusOK, collection)
		return
	}
	var status backend.DeliveryStatus
	var err error
	var submitted *backend.DeliveryRequest
	if r.Method == http.MethodGet && id != "" {
		status, err = provider.Delivery(r.Context(), target.Identity, id)
	} else if r.Method == http.MethodPost && id == "" {
		var input backend.DeliveryRequest
		if !h.decode(w, r, &input) {
			return
		}
		input.Message = strings.TrimSpace(input.Message)
		valid := input.Version == 1 && deliveryAttemptPattern.MatchString(input.ClientUserMessageID) && messageDigestPattern.MatchString(input.Selection) &&
			(input.Message != "" || len(input.AttachmentIDs) > 0) && len(input.Message) <= h.maxMessageBytes && len(input.AttachmentIDs) <= 100 &&
			(input.Delivery == "" || input.Delivery == "steer" || input.Delivery == "followUp")
		seen := map[string]bool{}
		for _, attachment := range input.AttachmentIDs {
			valid = valid && browserAttemptPattern.MatchString(attachment) && !seen[attachment]
			seen[attachment] = true
		}
		if !valid {
			writeError(w, http.StatusBadRequest, "delivery request is invalid")
			return
		}
		id = input.ClientUserMessageID
		submitted = &input
		// This provider owns attachment preparation and its final local authority
		// recheck. The native attachment/send routes remain unchanged.
		status, err = provider.AdmitDelivery(r.Context(), target.Identity, input)
	} else {
		h.rejectOperation(w, r)
		return
	}
	if err != nil {
		h.deliveryError(w, r, err, target.Identity.ScopeKey, submitted)
		return
	}
	if !validDeliveryStatus(status, target.Identity.ScopeKey) || status.ClientUserMessageID != id {
		h.serverError(w, r, errors.New("invalid delivery status"))
		return
	}
	code := http.StatusOK
	if r.Method == http.MethodPost {
		code = http.StatusAccepted
	}
	writeJSON(w, code, status)
}

const maxDeliverySafeInteger = 1<<53 - 1

var deliveryEventKind = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

func validDeliveryMode(mode backend.DeliveryMode) bool {
	return mode == backend.DeliverySend || mode == backend.DeliverySteer || mode == backend.DeliveryQueue
}

func validDeliveryStatusV2(value backend.DeliveryStatusV2, scope string) bool {
	if value.Version != 2 || value.Scope != scope || !deliveryAttemptPattern.MatchString(value.ClientUserMessageID) ||
		value.Sequence == 0 || value.Sequence > maxDeliverySafeInteger ||
		(!validDeliveryMode(value.Mode) && !(value.Mode == "" && value.State == backend.DeliveryWithdrawn)) {
		return false
	}
	switch value.State {
	case backend.DeliveryQueued, backend.DeliveryDispatching, backend.DeliveryPending,
		backend.DeliveryNotSent, backend.DeliveryUnknown, backend.DeliveryWithdrawn:
		return value.Receipt == nil
	case backend.DeliverySent:
		receipt := value.Receipt
		return receipt != nil && deliveryEventKind.MatchString(receipt.EventKind) &&
			receipt.EventSequence > 0 && receipt.EventSequence <= maxDeliverySafeInteger &&
			(receipt.TurnID == "" || validOpaqueID(receipt.TurnID)) &&
			(receipt.QueueID == "" || validOpaqueID(receipt.QueueID)) &&
			(value.Mode != backend.DeliverySteer || receipt.TurnID != "") &&
			(value.Mode != backend.DeliveryQueue || receipt.QueueID != "" || receipt.EventKind == "future_turn_queued")
	default:
		return false
	}
}

func validDeliveryCollectionV2(value backend.DeliveryCollectionV2, scope string) bool {
	if value.Version != 2 || value.Scope != scope || len(value.Entries) > 120 ||
		(value.CanEnqueue && (len(value.Modes) == 0 || !messageDigestPattern.MatchString(value.Selection))) ||
		(!value.CanEnqueue && value.Selection != "") {
		return false
	}
	modes := make(map[backend.DeliveryMode]bool, len(value.Modes))
	for _, mode := range value.Modes {
		if !validDeliveryMode(mode) || modes[mode] {
			return false
		}
		modes[mode] = true
	}
	seen := make(map[string]bool, len(value.Entries))
	var sequence uint64
	var outstanding, recent int
	for _, entry := range value.Entries {
		if !validDeliveryStatusV2(entry, scope) || seen[entry.ClientUserMessageID] || entry.Sequence <= sequence {
			return false
		}
		seen[entry.ClientUserMessageID], sequence = true, entry.Sequence
		switch entry.State {
		case backend.DeliverySent, backend.DeliveryNotSent, backend.DeliveryWithdrawn:
			recent++
		default:
			outstanding++
		}
	}
	return outstanding <= 20 && recent <= 100
}

type stagedDeliveryV2 struct {
	id    string
	input backend.DeliveryRequestV2
}

// Stage the bounded body before verification or mutation locking. The resolver
// for v2 only identifies the local adapter and must not take these locks.
func (h *Handler) stageDeliveryV2(w http.ResponseWriter, r *http.Request, suffix string) *stagedDeliveryV2 {
	staged := &stagedDeliveryV2{id: strings.TrimPrefix(suffix, "/")}
	if r.URL.ForceQuery || r.URL.RawQuery != "" || (suffix != "" && !deliveryAttemptPattern.MatchString(staged.id)) {
		writeError(w, http.StatusBadRequest, "delivery request is invalid")
		return nil
	}
	switch {
	case r.Method == http.MethodGet:
		return staged
	case r.Method == http.MethodDelete && staged.id != "":
		if h.decodeEmpty(w, r) {
			return staged
		}
		return nil
	case r.Method == http.MethodPost && staged.id == "":
		if !h.decodeDeliveryV2(w, r, &staged.input) {
			return nil
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		if staged.id != "" {
			w.Header().Set("Allow", "GET, DELETE")
		}
		writeError(w, http.StatusMethodNotAllowed, "method is not allowed")
		return nil
	}
	input := &staged.input
	input.Message = strings.TrimSpace(input.Message)
	valid := input.Version == 2 && deliveryAttemptPattern.MatchString(input.ClientUserMessageID) &&
		messageDigestPattern.MatchString(input.Selection) && validDeliveryMode(input.Mode) &&
		(input.Message != "" || len(input.AttachmentIDs) > 0) && len(input.Message) <= h.maxMessageBytes &&
		len(input.AttachmentIDs) <= 100 &&
		(input.Mode == backend.DeliverySteer && validOpaqueID(input.TurnID) ||
			input.Mode != backend.DeliverySteer && input.TurnID == "")
	seen := make(map[string]bool, len(input.AttachmentIDs))
	for _, attachment := range input.AttachmentIDs {
		valid = valid && browserAttemptPattern.MatchString(attachment) && !seen[attachment]
		seen[attachment] = true
	}
	if !valid {
		writeError(w, http.StatusBadRequest, "delivery request is invalid")
		return nil
	}
	staged.id = input.ClientUserMessageID
	return staged
}

func (h *Handler) decodeDeliveryV2(w http.ResponseWriter, r *http.Request, input *backend.DeliveryRequestV2) bool {
	var body json.RawMessage
	if !h.decode(w, r, &body) {
		return false
	}
	if !exactDeliveryV2Fields(body) || json.Unmarshal(body, input) != nil {
		writeError(w, http.StatusBadRequest, "request body is invalid")
		return false
	}
	return true
}

// Reject duplicate and differently cased keys before decoding the input.
func exactDeliveryV2Fields(body []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool, 7)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return false
		}
		switch key {
		case "version", "clientUserMessageId", "message", "attachmentIds", "selection", "mode", "turnId":
		default:
			return false
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return false
		}
		seen[key] = true
	}
	return true
}

func (h *Handler) deliveriesV2(w http.ResponseWriter, r *http.Request, target BackendTarget, staged stagedDeliveryV2) {
	provider, identity := target.Operations.DeliveriesV2, target.Identity
	if r.Method == http.MethodGet && staged.id == "" {
		collection, err := provider.DeliveriesV2(r.Context(), identity)
		if err != nil {
			h.deliveryError(w, r, err, identity.ScopeKey, nil)
			return
		}
		if !validDeliveryCollectionV2(collection, identity.ScopeKey) {
			h.serverError(w, r, errors.New("invalid delivery collection"))
			return
		}
		if collection.Modes == nil {
			collection.Modes = []backend.DeliveryMode{}
		}
		if collection.Entries == nil {
			collection.Entries = []backend.DeliveryStatusV2{}
		}
		writeJSON(w, http.StatusOK, collection)
		return
	}
	var status backend.DeliveryStatusV2
	var err error
	code := http.StatusOK
	switch r.Method {
	case http.MethodGet:
		status, err = provider.DeliveryV2(r.Context(), identity, staged.id)
	case http.MethodPost:
		status, err = provider.AdmitDeliveryV2(r.Context(), identity, staged.input)
		code = http.StatusAccepted
	case http.MethodDelete:
		status, err = provider.DropDeliveryV2(r.Context(), identity, staged.id)
	}
	if err != nil {
		h.deliveryError(w, r, err, identity.ScopeKey, nil)
		return
	}
	if !validDeliveryStatusV2(status, identity.ScopeKey) || status.ClientUserMessageID != staged.id ||
		(r.Method == http.MethodPost && status.Mode != staged.input.Mode && status.Mode != "") {
		h.serverError(w, r, errors.New("invalid delivery status"))
		return
	}
	writeJSON(w, code, status)
}
