package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Phone is one of the account's signed-in phones (the Paperboat app), as a send destination. ID is its session id.
type Phone struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	Online     bool       `json:"online"`
	LastSeenAt *time.Time `json:"last_seen_at"`
}

// PhoneDelivery is a send held on one of the account's machines until the calling phone collects it.
type PhoneDelivery struct {
	ID          string    `json:"id"`
	MachineID   string    `json:"machine_id"`
	MachineName string    `json:"machine_name"`
	FileCount   int       `json:"file_count"`
	TotalBytes  int64     `json:"total_bytes"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// PhoneDeliveryGrant is the descriptor for one side of a phone delivery: the sender's upload into its machine's
// spool (send with session id DeliveryID) or the phone's collection from it.
type PhoneDeliveryGrant struct {
	DeliveryID        string       `json:"delivery_id"`
	EnvironmentID     string       `json:"environment_id"`
	MachineGeneration int64        `json:"machine_generation"`
	Descriptor        FileTransfer `json:"descriptor"`
}

// ListPhones is GET /v1/phones.
func (c *Client) ListPhones(ctx context.Context) ([]Phone, error) {
	var out struct {
		Phones []Phone `json:"phones"`
	}
	err := c.do(ctx, http.MethodGet, "/v1/phones", nil, &out)
	return out.Phones, err
}

// PhoneSendDescriptor is POST /v1/phones/{id}/file-transfer-descriptor: the upload of one batch from this machine
// into its own spool, held for the phone. Repeating it for the same batch renews the descriptor.
func (c *Client) PhoneSendDescriptor(ctx context.Context, phoneID, sourceMachineID, batchID string, fileCount int, declared TransferDeclaration) (PhoneDeliveryGrant, error) {
	if strings.TrimSpace(phoneID) == "" || strings.TrimSpace(sourceMachineID) == "" || batchID == "" || fileCount < 1 {
		return PhoneDeliveryGrant{}, errors.New("a phone, source machine, batch and files are required")
	}
	var out PhoneDeliveryGrant
	body := map[string]any{"source_machine_id": sourceMachineID, "batch_id": batchID, "file_count": fileCount, "transfer_mode": declared.Mode, "declared_bytes": declared.Bytes}
	err := c.do(ctx, http.MethodPost, "/v1/phones/"+url.PathEscape(phoneID)+"/file-transfer-descriptor", body, &out)
	return out, err
}

// PhoneDeliveries is GET /v1/phone-deliveries: what waits for the calling phone.
func (c *Client) PhoneDeliveries(ctx context.Context) ([]PhoneDelivery, error) {
	var out struct {
		Deliveries []PhoneDelivery `json:"deliveries"`
	}
	err := c.do(ctx, http.MethodGet, "/v1/phone-deliveries", nil, &out)
	return out.Deliveries, err
}

// CollectPhoneDelivery is POST /v1/phone-deliveries/{id}/descriptor.
func (c *Client) CollectPhoneDelivery(ctx context.Context, deliveryID string) (PhoneDeliveryGrant, error) {
	var out PhoneDeliveryGrant
	err := c.do(ctx, http.MethodPost, "/v1/phone-deliveries/"+url.PathEscape(deliveryID)+"/descriptor", map[string]any{}, &out)
	return out, err
}

// FinishPhoneDelivery is DELETE /v1/phone-deliveries/{id}.
func (c *Client) FinishPhoneDelivery(ctx context.Context, deliveryID string) error {
	return c.do(ctx, http.MethodDelete, "/v1/phone-deliveries/"+url.PathEscape(deliveryID), nil, nil)
}
