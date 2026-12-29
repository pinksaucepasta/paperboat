package report

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail"
)

// The watcher only looks and tells: it never changes anything on any machine.
const (
	lookEvery = 30 * time.Second
	// silentAfter is how long the server must not answer before anybody is told.
	silentAfter = 3 * time.Minute
)

// NoMail is what a watcher says when the server has no mail server for it to tell anybody with.
const NoMail = "This watcher can see a dead server but cannot tell you: there is no mail server. Set one in the server's settings file and run pbh apply there."

// CannotTell reports whether the watcher whose state is in dir was told there is no mail server.
func CannotTell(dir string) bool {
	state, err := newWatcher(Options{StateDir: dir}).read()
	return err == nil && state.Watch != nil && state.Watch.Mail.Host == ""
}

// watchFile holds the mail server's password: owner only.
const watchFile = "watch.json"

// watchState is what the watcher keeps across restarts, since a silent server cannot be asked.
type watchState struct {
	Watch *installation.Watch `json:"watch,omitempty"`
	// Since is the start of the outage somebody was told about, and Told who.
	Since time.Time `json:"since,omitzero"`
	Told  []string  `json:"told,omitempty"`
}

type watcher struct {
	o  Options
	mu sync.Mutex
	// down is when the server stopped answering; zero while it answers.
	down time.Time
	mail func(ctx context.Context, watch installation.Watch, to string, message smtpmail.Message) error
}

func newWatcher(o Options) *watcher { return &watcher{o: o, mail: sendMail} }

func sendMail(ctx context.Context, watch installation.Watch, to string, message smtpmail.Message) error {
	m := watch.Mail
	message.From, message.To = m.From, []string{to}
	_, err := smtpmail.Server{Host: m.Host, Port: m.Port, ImplicitTLS: m.Port == 465, Username: m.Username, Password: m.Password, IdempotencyHeader: m.IdempotencyHeader}.Send(ctx, message)
	return err
}

func (w *watcher) read() (watchState, error) {
	var state watchState
	raw, err := os.ReadFile(filepath.Join(w.o.StateDir, watchFile))
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	return state, json.Unmarshal(raw, &state)
}

func (w *watcher) write(state watchState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	// CreateTemp makes the file 0600, and the rename leaves a reader either the old or the new one.
	file, err := os.CreateTemp(w.o.StateDir, watchFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(raw)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(w.o.StateDir, watchFile))
}

// keep stores what the server said the watcher needs.
func (w *watcher) keep(watch installation.Watch) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	state, err := w.read()
	if err != nil {
		state = watchState{} // an unreadable file is replaced
	}
	state.Watch = &watch
	return w.write(state)
}

// answers asks the server whether it is ready: a server whose database is gone is not, and cannot mail that itself.
func (w *watcher) answers(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(w.o.ServerURL, "/")+"/readyz", nil)
	if err != nil {
		return false
	}
	response, err := w.o.Client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, answerLimit))
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

// look takes one answer, or the lack of one, and mails what follows from it. A mail that fails is tried at the next look.
func (w *watcher) look(ctx context.Context, now time.Time, up bool) error {
	if up {
		w.down = time.Time{}
	} else if w.down.IsZero() {
		w.down = now
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	state, err := w.read()
	if err != nil {
		return fmt.Errorf("read the watcher's file: %w", err)
	}
	if state.Watch == nil || state.Watch.Mail.Host == "" {
		return nil // the server never said how to send mail, or has no way
	}
	host := w.o.ServerURL
	if u, err := url.Parse(w.o.ServerURL); err == nil && u.Host != "" {
		host = u.Host
	}
	switch {
	case up && len(state.Told) > 0:
		text := fmt.Sprintf("%s answers again. It did not from %s UTC.", host, state.Since.UTC().Format("2 Jan 15:04"))
		for len(state.Told) > 0 {
			if err = w.tell(ctx, *state.Watch, state.Told[0], "up", state.Since, "Paperboat: "+host+" answers again", text); err != nil {
				return err
			}
			state.Told = state.Told[1:]
			if err = w.write(state); err != nil {
				return err
			}
		}
	case !up && now.Sub(w.down) >= silentAfter:
		if len(state.Told) == 0 {
			state.Since = w.down // after a restart the outage keeps the time it was first told with
		}
		machine, _ := os.Hostname()
		text := fmt.Sprintf("The watcher on %s has had no answer from %s since %s UTC. Look at the machine the server runs on. The watcher only looks; it changes nothing.",
			machine, host, state.Since.UTC().Format("2 Jan 15:04"))
		var failed []error
		for _, to := range state.Watch.To {
			if slices.Contains(state.Told, to) {
				continue
			}
			if err = w.tell(ctx, *state.Watch, to, "down", state.Since, "Paperboat: "+host+" does not answer", text); err != nil {
				failed = append(failed, err)
				continue
			}
			state.Told = append(state.Told, to)
			if err = w.write(state); err != nil {
				return err
			}
		}
		return errors.Join(failed...)
	}
	return nil
}

// tell sends one mail. An address the mail server says does not exist counts as told, or it would be tried forever.
func (w *watcher) tell(ctx context.Context, watch installation.Watch, to, kind string, since time.Time, subject, text string) error {
	err := w.mail(ctx, watch, to, smtpmail.Message{ID: fmt.Sprintf("installation-watcher:%s:%s:%d:%s", w.o.MachineID, kind, since.Unix(), to), Date: since, Subject: subject, Text: text})
	if smtpmail.Refused(err) {
		return nil
	}
	return err
}

func (w *watcher) run(ctx context.Context) {
	log := hourly{out: w.o.Out}
	for {
		up := w.answers(ctx)
		if ctx.Err() != nil {
			return
		}
		if err := w.look(ctx, time.Now(), up); err != nil {
			log.print("the watcher could not send its mail: " + err.Error())
		}
		if CannotTell(w.o.StateDir) {
			log.print(NoMail)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(lookEvery):
		}
	}
}
