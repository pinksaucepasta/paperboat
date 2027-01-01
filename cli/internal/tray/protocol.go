package tray

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
)

// The app (cmd/pb-tray) runs `pb __tray-feed` as its child: the feed reads the local service, builds the menu and
// does what an item asks, with pb's own code paths; the app only draws. They speak JSON lines: Message from the
// feed on its stdout, Request from the app on its stdin. The feed exits when its stdin closes.

// Message is one line from the feed.
type Message struct {
	Menu   *Menu         `json:"menu,omitempty"`
	Notify *Notification `json:"notify,omitempty"`
	Copy   string        `json:"copy,omitempty"` // text for the clipboard
	// Restart asks the app to start itself again: a new Paperboat version is installed, the app included.
	Restart bool `json:"restart,omitempty"`
	// Quit asks the app to exit: it was started at login and the user turned Open at Login off or hid the app, or the user
	// chose Hide from Menu Bar.
	Quit bool `json:"quit,omitempty"`
}

// Notification is one OS notification. Action is the item ID a click on it runs (empty: none).
type Notification struct {
	Title  string `json:"title"`
	Body   string `json:"body"`
	Action string `json:"action,omitempty"`
}

// Request is one line from the app: the ID of the item (or notification) the user clicked.
type Request struct {
	Action string `json:"action"`
	Click  int    `json:"click,omitempty"` // the number of this click on the connection switch (Latch)
}

// maxLine bounds one protocol line (a menu of MaxMachines machines is a few KiB).
const maxLine = 1 << 20

// ErrLineTooLong is a protocol line over maxLine.
var ErrLineTooLong = errors.New("tray protocol line is too long")

// Lines reads JSON lines into v's type, one call of next per line, until r ends (nil) or a line fails to decode.
func Lines[T any](r io.Reader, next func(T) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), maxLine)
	for scanner.Scan() {
		var value T
		if err := json.Unmarshal(scanner.Bytes(), &value); err != nil {
			return err
		}
		if err := next(value); err != nil {
			return err
		}
	}
	if errors.Is(scanner.Err(), bufio.ErrTooLong) {
		return ErrLineTooLong
	}
	return scanner.Err()
}
