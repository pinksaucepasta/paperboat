package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// AppDelivery is a send held on one of the account's machines until the calling app collects it.
type AppDelivery struct {
	ID          string    `json:"id"`
	MachineID   string    `json:"machine_id"`
	MachineName string    `json:"machine_name"`
	FileCount   int       `json:"file_count"`
	TotalBytes  int64     `json:"total_bytes"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// WaitingDelivery is a send as its sender sees it while it waits for the phone.
type WaitingDelivery struct {
	AppDelivery
	MachineOnline bool `json:"machine_online"`
	Overdue       bool `json:"overdue"` // waking the phone has not got it collected
}

// Waits names what the send waits for: "app" while it is on its way to the phone, "app_overdue" once the phone has
// not collected it, "app_holder_offline" while the machine that keeps the files is off.
func (d WaitingDelivery) Waits() string {
	switch {
	case !d.MachineOnline:
		return "app_holder_offline"
	case d.Overdue:
		return "app_overdue"
	}
	return "app"
}

// AppDeliveryGrant is the descriptor for one side of an app delivery: the sender's upload into its machine's
// spool (send with session id DeliveryID) or the app's collection from it.
type AppDeliveryGrant struct {
	DeliveryID        string       `json:"delivery_id"`
	MachineID         string       `json:"machine_id,omitempty"` // of a held send: the machine the upload goes to
	EnvironmentID     string       `json:"environment_id"`
	MachineGeneration int64        `json:"machine_generation"`
	Descriptor        FileTransfer `json:"descriptor"`
}

// FindPhone is the account's signed-in phone a person named, by its machine id or by its name, nil when there is none.
// A phone belongs to the account, so it is looked up in the personal workspace whichever one is selected.
func (c *Client) FindPhone(ctx context.Context, requested string) (*UserMachine, error) {
	requested = strings.TrimSpace(requested)
	phones, err := c.ListPhones(ctx, requested)
	if err != nil {
		return nil, err
	}
	var named []UserMachine
	for _, phone := range phones {
		if phone.ID == requested {
			return &phone, nil
		}
		if strings.EqualFold(phone.Alias, requested) {
			named = append(named, phone)
		}
	}
	if len(named) == 0 {
		return nil, nil
	}
	if len(named) > 1 {
		ids := make([]string, len(named))
		for i, phone := range named {
			ids[i] = phone.ID
		}
		return nil, &APIError{Status: http.StatusConflict, Code: PhoneRefused, Message: fmt.Sprintf("%q names more than one app machine (%s); use the machine ID.", requested, strings.Join(ids, ", "))}
	}
	return &named[0], nil
}

// ListPhones is the account's signed-in phones whose name or id holds q (all with "").
func (c *Client) ListPhones(ctx context.Context, q string) ([]UserMachine, error) {
	personal, err := c.ForWorkspace("personal")
	if err != nil {
		return nil, err
	}
	machines, err := personal.ListMachines(ctx, url.Values{"q": {q}})
	return slices.DeleteFunc(machines, func(m UserMachine) bool { return m.Phone == nil }), err
}

// PhoneSend is a send that waits on a machine until one of the account's phones collects it.
type PhoneSend struct {
	WaitingDelivery
	PhoneID, PhoneName string
}

// PhoneSends is everything that waits for the account's phones.
func (c *Client) PhoneSends(ctx context.Context) ([]PhoneSend, error) {
	phones, err := c.ListPhones(ctx, "")
	if err != nil {
		return nil, err
	}
	var sends []PhoneSend
	for _, phone := range phones {
		for _, delivery := range phone.Phone.Waiting {
			sends = append(sends, PhoneSend{WaitingDelivery: delivery, PhoneID: phone.ID, PhoneName: phone.Alias})
		}
	}
	return sends, nil
}

// CancelPhoneSend is DELETE /v1/apps/{id}/deliveries/{delivery_id}: the phone no longer gets the files.
func (c *Client) CancelPhoneSend(ctx context.Context, phoneID, deliveryID string) error {
	return c.do(ctx, http.MethodDelete, "/v1/apps/"+url.PathEscape(phoneID)+"/deliveries/"+url.PathEscape(deliveryID), nil, nil)
}

// PhoneRefused is the server's code for asking of a phone what only a computer has.
const PhoneRefused = "machine_is_an_app"

// IsPhoneRefusal reports that err is the answer of the server or of PhoneRefusal that a machine is a phone.
func IsPhoneRefusal(err error) bool {
	var refused *APIError
	return errors.As(err, &refused) && refused.Code == PhoneRefused
}

// PhoneRefusal says that a named machine is a phone, for a command that needs a computer.
func PhoneRefusal(phone UserMachine) error {
	return &APIError{Status: http.StatusConflict, Code: PhoneRefused, Message: phone.Alias + " runs the Paperboat app and has no terminal, commands or ports. Send it files with `pb send <file> --to " + strconv.Quote(phone.Alias) + "`."}
}

// RenamePhone names a phone as typed: unlike a computer's, its name is no hostname.
func (c *Client) RenamePhone(ctx context.Context, machineID, name string) (UserMachine, error) {
	var out UserMachine
	err := c.do(ctx, http.MethodPatch, "/v1/machines/"+url.PathEscape(machineID), map[string]string{"alias": name}, &out)
	return out, err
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
	Model      string `json:"model,omitempty"`
	OSVersion  string `json:"os_version,omitempty"`
	AppVersion string `json:"app_version,omitempty"`
	// TerminalNotices is whether its person wants to be told when a terminal needs them; nil leaves the server's.
	TerminalNotices *bool `json:"terminal_notices,omitempty"`
	// Offline is the app's goodbye, sent alone.
	Offline bool `json:"offline,omitempty"`
	// PushAddress is where the server wakes the closed app; left out while the app does not know it.
	PushAddress string `json:"push_address,omitempty"`
}

// SetAppDevice is PUT /v1/apps/{id}/device, for the calling phone itself.
func (c *Client) SetAppDevice(ctx context.Context, appID string, device AppDevice) error {
	return c.do(ctx, http.MethodPut, "/v1/apps/"+url.PathEscape(appID)+"/device", device, nil)
}

// AppTerminal is a terminal of the phone's person that needs them ("needs_you") or finished long work ("done").
type AppTerminal struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	MachineID   string    `json:"machine_id"`
	MachineName string    `json:"machine_name"`
	State       string    `json:"state"`
	Since       time.Time `json:"since"`
	Workspace   string    `json:"workspace"`
}

// AppWaiting is what waits for the calling app.
type AppWaiting struct {
	Deliveries []AppDelivery `json:"deliveries"`
	Terminals  []AppTerminal `json:"terminals"`
	// PushAddressMissing: the server has no address to wake the app at although it wakes phones.
	PushAddressMissing bool `json:"push_address_missing"`
}

// AppDeliveries is GET /v1/app-deliveries.
func (c *Client) AppDeliveries(ctx context.Context) (out AppWaiting, err error) {
	err = c.do(ctx, http.MethodGet, "/v1/app-deliveries", nil, &out)
	return out, err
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
