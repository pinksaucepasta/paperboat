package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// App is one of the account's signed-in apps (the Paperboat app), as a send destination. ID is its session id.
type App struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	Online     bool       `json:"online"`
	LastSeenAt *time.Time `json:"last_seen_at"`
}

// AppDelivery is a send held on one of the account's machines until the calling app collects it.
type AppDelivery struct {
	ID          string    `json:"id"`
	MachineID   string    `json:"machine_id"`
	MachineName string    `json:"machine_name"`
	FileCount   int       `json:"file_count"`
	TotalBytes  int64     `json:"total_bytes"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// AppDeliveryGrant is the descriptor for one side of an app delivery: the sender's upload into its machine's
// spool (send with session id DeliveryID) or the app's collection from it.
type AppDeliveryGrant struct {
	DeliveryID        string       `json:"delivery_id"`
	EnvironmentID     string       `json:"environment_id"`
	MachineGeneration int64        `json:"machine_generation"`
	Descriptor        FileTransfer `json:"descriptor"`
}

// GetApp is GET /v1/apps/{id}: one app of the account, the calling device when id is its own session.
func (c *Client) GetApp(ctx context.Context, id string) (App, error) {
	var out App
	err := c.do(ctx, http.MethodGet, "/v1/apps/"+url.PathEscape(id), nil, &out)
	return out, err
}

// RenameApp is PATCH /v1/apps/{id}: the name the account's devices list shows for the app.
func (c *Client) RenameApp(ctx context.Context, id, label string) (App, error) {
	var out App
	err := c.do(ctx, http.MethodPatch, "/v1/apps/"+url.PathEscape(id), map[string]string{"label": label}, &out)
	return out, err
}

// maxAppPages bounds ListApps: 200 apps a page, so 10,000 apps.
const maxAppPages = 50

// ListApps is GET /v1/apps, every page.
func (c *Client) ListApps(ctx context.Context) ([]App, error) {
	var apps []App
	cursor := ""
	for range maxAppPages {
		query := url.Values{"limit": {"200"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var out struct {
			Items      []App  `json:"items"`
			NextCursor string `json:"next_cursor"`
		}
		if err := c.do(ctx, http.MethodGet, "/v1/apps?"+query.Encode(), nil, &out); err != nil {
			return nil, err
		}
		apps = append(apps, out.Items...)
		if out.NextCursor == "" {
			return apps, nil
		}
		if out.NextCursor == cursor {
			return nil, errors.New("the server repeated an app page cursor; update pb or retry")
		}
		cursor = out.NextCursor
	}
	return nil, errors.New("too many apps to list; remove the ones you no longer use")
}

// AppSendDescriptor is POST /v1/apps/{id}/file-transfer-descriptor: the upload of one batch from this machine
// into its own spool, held for the app. Repeating it for the same batch renews the descriptor.
func (c *Client) AppSendDescriptor(ctx context.Context, appID, sourceMachineID, batchID string, fileCount int, declared TransferDeclaration) (AppDeliveryGrant, error) {
	if strings.TrimSpace(appID) == "" || strings.TrimSpace(sourceMachineID) == "" || batchID == "" || fileCount < 1 {
		return AppDeliveryGrant{}, errors.New("an app, source machine, batch and files are required")
	}
	var out AppDeliveryGrant
	body := map[string]any{"source_machine_id": sourceMachineID, "batch_id": batchID, "file_count": fileCount, "transfer_mode": declared.Mode, "declared_bytes": declared.Bytes}
	err := c.do(ctx, http.MethodPost, "/v1/apps/"+url.PathEscape(appID)+"/file-transfer-descriptor", body, &out)
	return out, err
}

// HoldAppDelivery is POST /v1/apps/{id}/deliveries/{delivery_id}/held: the machine has every file of the delivery, so it
// waits there until the app collects it, for as long as machines keep transfers. Until this call it lasts minutes.
func (c *Client) HoldAppDelivery(ctx context.Context, appID, deliveryID string) error {
	return c.do(ctx, http.MethodPost, "/v1/apps/"+url.PathEscape(appID)+"/deliveries/"+url.PathEscape(deliveryID)+"/held", map[string]any{}, nil)
}

// AppDevice is what an app says it runs on.
type AppDevice struct {
	Model      string `json:"model"`
	OSVersion  string `json:"os_version"`
	AppVersion string `json:"app_version"`
}

// SetAppDevice is PUT /v1/apps/{id}/device, for the calling app's own session.
func (c *Client) SetAppDevice(ctx context.Context, appID string, device AppDevice) error {
	return c.do(ctx, http.MethodPut, "/v1/apps/"+url.PathEscape(appID)+"/device", device, nil)
}

// AppDeliveries is GET /v1/app-deliveries: what waits for the calling app.
func (c *Client) AppDeliveries(ctx context.Context) ([]AppDelivery, error) {
	var out struct {
		Deliveries []AppDelivery `json:"deliveries"`
	}
	err := c.do(ctx, http.MethodGet, "/v1/app-deliveries", nil, &out)
	return out.Deliveries, err
}

// CollectAppDelivery is POST /v1/app-deliveries/{id}/descriptor.
func (c *Client) CollectAppDelivery(ctx context.Context, deliveryID string) (AppDeliveryGrant, error) {
	var out AppDeliveryGrant
	err := c.do(ctx, http.MethodPost, "/v1/app-deliveries/"+url.PathEscape(deliveryID)+"/descriptor", map[string]any{}, &out)
	return out, err
}

// FinishAppDelivery is DELETE /v1/app-deliveries/{id}.
func (c *Client) FinishAppDelivery(ctx context.Context, deliveryID string) error {
	return c.do(ctx, http.MethodDelete, "/v1/app-deliveries/"+url.PathEscape(deliveryID), nil, nil)
}
