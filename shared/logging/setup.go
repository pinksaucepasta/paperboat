package logging

import (
	"bytes"
	"context"
	"io"
	"log"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// JSON is a logger writing slog's JSON lines to w, reporting through the process bridge.
func JSON(w io.Writer) *slog.Logger {
	return slog.New(Wrap(slog.NewJSONHandler(w, nil)))
}

// SetDefault makes slog's default logger report through the process bridge while it keeps writing the line the
// built-in default writes ("2006/01/02 15:04:05 LEVEL message key=value"), which operators and journald read. The
// standard log package is left as it was.
//
// The built-in handler itself cannot be wrapped: installing any other handler redirects the log package, which the
// built-in handler writes through, back into slog.
func SetDefault() (restore func()) {
	previous := slog.Default()
	writer, prefix, flags := log.Writer(), log.Prefix(), log.Flags()
	slog.SetDefault(slog.New(Wrap(newLineHandler(log.New(writer, prefix, flags)))))
	// SetDefault routed the log package into the new handler; undo that.
	log.SetOutput(writer)
	log.SetFlags(flags)
	return func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
	}
}

// lineHandler writes records as slog's built-in default handler does: the attributes are formatted by a
// TextHandler, as there, and the level and message precede them unquoted.
type lineHandler struct {
	out    *log.Logger
	buffer *lineBuffer
	attrs  slog.Handler
}

type lineBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

// emptyLine is what the TextHandler writes for the placeholder record, before the attributes.
const emptyLine = `level=INFO msg=""`

func newLineHandler(out *log.Logger) *lineHandler {
	buffer := &lineBuffer{}
	return &lineHandler{out: out, buffer: buffer, attrs: slog.NewTextHandler(&buffer.Buffer, nil)}
}

func (h *lineHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}

func (h *lineHandler) Handle(ctx context.Context, record slog.Record) error {
	// A zero time is omitted; level and message are written here instead.
	placeholder := slog.NewRecord(time.Time{}, slog.LevelInfo, "", 0)
	record.Attrs(func(attr slog.Attr) bool {
		placeholder.AddAttrs(attr)
		return true
	})
	h.buffer.mu.Lock()
	h.buffer.Reset()
	err := h.attrs.Handle(ctx, placeholder)
	attrs := strings.TrimSuffix(strings.TrimPrefix(h.buffer.String(), emptyLine), "\n")
	h.buffer.mu.Unlock()
	if err != nil {
		return err
	}
	return h.out.Output(0, record.Level.String()+" "+record.Message+attrs)
}

func (h *lineHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &lineHandler{out: h.out, buffer: h.buffer, attrs: h.attrs.WithAttrs(attrs)}
}

func (h *lineHandler) WithGroup(name string) slog.Handler {
	return &lineHandler{out: h.out, buffer: h.buffer, attrs: h.attrs.WithGroup(name)}
}
