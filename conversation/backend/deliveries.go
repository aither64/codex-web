package backend

import "context"

// DurableDeliveries owns an application's inbox independently of native send
// receipts. Admission is create-or-get; it must never replay an ambiguous native
// effect. Its verifier and lock authorize local storage, not native execution.
type DurableDeliveries interface {
	Deliveries(context.Context, Identity) (DeliveryCollection, error)
	AdmitDelivery(context.Context, Identity, DeliveryRequest) (DeliveryStatus, error)
	Delivery(context.Context, Identity, string) (DeliveryStatus, error)
}

type DeliveryRequest struct {
	Version             int      `json:"version"`
	ClientUserMessageID string   `json:"clientUserMessageId"`
	Message             string   `json:"message"`
	AttachmentIDs       []string `json:"attachmentIds,omitempty"`
	Delivery            string   `json:"delivery"`
	Selection           string   `json:"selection"`
}

// DeliveryStatus deliberately differs from SendReceipt. Only sent carries native
// acceptance evidence. Message and attachments are the saved display input.
type DeliveryStatus struct {
	Version             int          `json:"version"`
	ClientUserMessageID string       `json:"clientUserMessageId"`
	Scope               string       `json:"scope"`
	Selection           string       `json:"selection"`
	Delivery            string       `json:"delivery"`
	Sequence            uint64       `json:"sequence"`
	State               string       `json:"state"`
	Message             string       `json:"message"`
	AttachmentIDs       []string     `json:"attachmentIds,omitempty"`
	CreatedAtMS         int64        `json:"createdAtMs"`
	UpdatedAtMS         int64        `json:"updatedAtMs"`
	Receipt             *SendReceipt `json:"receipt,omitempty"`
	Failure             string       `json:"failure,omitempty"`
	Retired             bool         `json:"retired,omitempty"`
}

type DeliveryCollection struct {
	Version       int              `json:"version"`
	Scope         string           `json:"scope"`
	CanEnqueue    bool             `json:"canEnqueue"`
	Selection     string           `json:"selection"`
	DeliveryModes []string         `json:"deliveryModes"`
	Settings      Settings         `json:"settings"`
	Entries       []DeliveryStatus `json:"entries"`
}

// DeliveryError exposes only bounded, intentional admission dispositions.
type DeliveryNotQueuedProof struct {
	Version int             `json:"version"`
	Scope   string          `json:"scope"`
	Request DeliveryRequest `json:"request"`
}

type DeliveryError struct {
	Code      string
	NotQueued *DeliveryNotQueuedProof
}

func (e *DeliveryError) Error() string { return e.Code }

// DurableDeliveriesV2 admits application-owned input before native readiness.
// Resolve and verify local authority without native I/O. Admit and Drop recheck
// mutation authority under the application's mutation lock before changing the
// inbox. Collection and exact lookup only observe durable state.
type DurableDeliveriesV2 interface {
	DeliveriesV2(context.Context, Identity) (DeliveryCollectionV2, error)
	AdmitDeliveryV2(context.Context, Identity, DeliveryRequestV2) (DeliveryStatusV2, error)
	DeliveryV2(context.Context, Identity, string) (DeliveryStatusV2, error)
	DropDeliveryV2(context.Context, Identity, string) (DeliveryStatusV2, error)
}

type DeliveryMode string

const (
	DeliverySend  DeliveryMode = "send"
	DeliverySteer DeliveryMode = "steer"
	DeliveryQueue DeliveryMode = "queue"
)

type DeliveryRequestV2 struct {
	Version             int          `json:"version"`
	ClientUserMessageID string       `json:"clientUserMessageId"`
	Message             string       `json:"message"`
	AttachmentIDs       []string     `json:"attachmentIds,omitempty"`
	Selection           string       `json:"selection"`
	Mode                DeliveryMode `json:"mode"`
	TurnID              string       `json:"turnId,omitempty"`
}

type DeliveryState string

const (
	DeliveryQueued      DeliveryState = "queued"
	DeliveryDispatching DeliveryState = "dispatching"
	DeliveryPending     DeliveryState = "pending"
	DeliverySent        DeliveryState = "sent"
	DeliveryNotSent     DeliveryState = "not_sent"
	DeliveryUnknown     DeliveryState = "unknown"
	DeliveryWithdrawn   DeliveryState = "withdrawn"
)

// DeliveryReceiptV2 identifies a proved native event without returning
// private input or raw diagnostics. A plain Send need not have a turn ID.
type DeliveryReceiptV2 struct {
	EventKind     string `json:"eventKind"`
	EventSequence uint64 `json:"eventSequence"`
	TurnID        string `json:"turnId,omitempty"`
	QueueID       string `json:"queueId,omitempty"`
}

type DeliveryStatusV2 struct {
	Version             int                `json:"version"`
	ClientUserMessageID string             `json:"clientUserMessageId"`
	Scope               string             `json:"scope"`
	Sequence            uint64             `json:"sequence"`
	Mode                DeliveryMode       `json:"mode,omitempty"`
	State               DeliveryState      `json:"state"`
	Receipt             *DeliveryReceiptV2 `json:"receipt,omitempty"`
}

type DeliveryCollectionV2 struct {
	Version    int                `json:"version"`
	Scope      string             `json:"scope"`
	CanEnqueue bool               `json:"canEnqueue"`
	Selection  string             `json:"selection,omitempty"`
	Modes      []DeliveryMode     `json:"modes"`
	Entries    []DeliveryStatusV2 `json:"entries"`
}
