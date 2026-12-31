//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/environmentkey"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedfiles"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedmanifest"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

type storedFileControl struct {
	client      *api.Client
	bucket      *http.Client
	keys        environmentkey.Source
	receiver    *filetransfer.Service
	machine     string
	operationID func() (string, error)
	events      *machineevents.Subscription
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
}

func productionStoredFiles(base *url.URL, stateRoot string, transport http.RoundTripper, credentials api.MachineAuthSource, registration runtimeidentity.Registration, operationID func() (string, error), events *machineevents.Hub) func(*filetransfer.Service) (Service, error) {
	return func(receiver *filetransfer.Service) (Service, error) {
		keys, err := productionEnvironmentKeySourceForState(stateRoot, registration)
		if err != nil {
			return nil, err
		}
		client := api.New(base.String(), clientconfig.Credential{}, &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: rejectRuntimePolicyRedirect})
		client.SetMachineAuth(credentials)
		return &storedFileControl{client: client, bucket: &http.Client{Timeout: 90 * time.Second, CheckRedirect: rejectRuntimePolicyRedirect}, keys: keys, receiver: receiver, machine: registration.MachineID, operationID: operationID, events: events.Subscribe(machineevents.TopicStoredFiles), done: make(chan struct{})}, nil
	}
}

func (c *storedFileControl) Start(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx == nil || c.cancel != nil {
		return ErrProductionInvalid
	}
	run, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	go func() {
		defer safego.Report()
		defer close(c.done)
		failures := 0
		// Files waiting for this machine are not delivered while pulls fail: reported once per failure streak.
		streak := errorreport.Streak{Component: "paperboat-daemon", Operation: "inbox", Code: "file_transfer_failed"}
		for {
			pass, cancel := context.WithTimeout(run, 15*time.Minute)
			err := c.pull(pass)
			cancel()
			interval := 30 * time.Second
			if err != nil {
				failures++
				interval = backoff.Retry(failures, 30*time.Second, 15*time.Minute)
				if run.Err() == nil {
					streak.Fail(run, "delivery", err)
				}
			} else {
				failures = 0
				streak.Succeed(run)
			}
			wait := c.events.Wait
			if err != nil {
				wait = c.events.Retry
			}
			if !c.waitForFiles(run, wait, interval) {
				return
			}
		}
	}()
	return nil
}

// waitForFiles waits as wait does, and also ends when a machine handed over the files it kept for this one.
func (c *storedFileControl) waitForFiles(run context.Context, wait func(context.Context, time.Duration) bool, interval time.Duration) bool {
	ctx, cancel := context.WithCancel(run)
	defer cancel()
	go func() {
		defer safego.Report()
		select {
		case <-c.receiver.HeldArrived():
			cancel()
		case <-ctx.Done():
		}
	}()
	return wait(ctx, interval) || run.Err() == nil
}

func (c *storedFileControl) Shutdown(ctx context.Context) error {
	c.mu.Lock()
	cancel := c.cancel
	c.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return nil
	}
}
func (c *storedFileControl) pull(ctx context.Context) error {
	operation, err := c.operationID()
	if err != nil {
		return err
	}
	page, err := c.client.MachineStoredFiles(ctx, operation)
	if err != nil {
		return err
	}
	if len(page.Transfers) == 0 {
		return nil
	}
	material, err := c.keys.Load(ctx)
	if err != nil {
		return err
	}
	defer material.Destroy()
	var failures []error
	for _, d := range page.Transfers {
		if d.Held {
			if err := c.pullHeld(ctx, d, material.Private[:]); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		if err := c.pullOne(ctx, d, material.Private[:], nil); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// pullHeld opens what a machine kept for this computer, once it handed it over; before that there is nothing to do.
func (c *storedFileControl) pullHeld(ctx context.Context, d wire.Delivery, private []byte) error {
	path, transfer, err := c.receiver.HeldSend(ctx, d.RequestID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	sealed, err := os.Open(path)
	if err != nil {
		return err
	}
	err = c.pullOne(ctx, d, private, sealed)
	err = errors.Join(err, sealed.Close())
	if err != nil {
		return err
	}
	return c.receiver.Receipt(ctx, transfer.ID, d.RequestID, "stored", "")
}

// pullOne delivers one waiting send to the Inbox; sealed has its parts when a machine handed them over.
func (c *storedFileControl) pullOne(ctx context.Context, d wire.Delivery, private []byte, sealed io.ReaderAt) error {
	key, err := environmente2ee.OpenStoredFileKey(ctx, d.Metadata.SealedKeys[c.machine], d.Metadata.WriterPublic, private, d.RequestID, d.ManifestDigest, c.machine)
	if err != nil {
		return err
	}
	err = storedfiles.Pull(ctx, storedfiles.PullConfig{RequestID: d.RequestID, ManifestDigest: d.ManifestDigest, MachineID: c.machine,
		SourceMachineID: d.SourceMachineID, SenderAccount: d.SenderAccount, Sender: inbox.Sender{Name: d.SenderName, Machine: d.SourceMachineName}, SealedManifest: d.SealedManifest, FileCount: d.FileCount, TotalBytes: d.TotalBytes, Metadata: d.Metadata, Key: key, Receiver: c.receiver, Client: c.bucket, Sealed: sealed,
		URLs: func(ctx context.Context, first, count int) ([]teambucket.Authority, error) {
			op, err := c.operationID()
			if err != nil {
				return nil, err
			}
			urls, err := c.client.MachineStoredDownloads(ctx, op, d.RequestID, first, count)
			return urls.URLs, err
		}})
	clear(key)
	if err != nil {
		return err
	}
	operation, err := c.operationID()
	if err != nil {
		return err
	}
	return c.client.MachineStoredReceived(ctx, operation, d.RequestID, d.ManifestDigest)
}

// openFileLists opens the file lists of live sends to or from this machine with its host key. One that does not open
// (sealed to an earlier key) is left out: its viewer sees the number of files and their size.
func (c *storedFileControl) openFileLists(ctx context.Context, lists []terminaldetails.SealedList) ([]terminaldetails.FileList, error) {
	material, err := c.keys.Load(ctx)
	if err != nil {
		return nil, err
	}
	defer material.Destroy()
	opened := []terminaldetails.FileList{}
	for _, list := range lists {
		key, err := environmente2ee.OpenStoredFileKey(ctx, list.SealedKey, list.WriterPublic, material.Private[:], list.RequestID, list.ManifestDigest, c.machine)
		if err != nil {
			continue
		}
		files, err := storedmanifest.OpenManifest(list.RequestID, list.ManifestDigest, list.SealedManifest, key)
		clear(key)
		if err == nil {
			opened = append(opened, terminaldetails.FileList{RequestID: list.RequestID, Files: files})
		}
	}
	return opened, ctx.Err()
}
