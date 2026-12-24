package dnsrecords

import (
	"context"
	"io"
	"log"
	"log/slog"
	"runtime"
	"strings"
	"sync"

	"github.com/libdns/linode"
)

var logging sync.Mutex

// quietModules keeps what modules print with the standard logger out of our log: some print whole records.
func quietModules() {
	logging.Lock()
	defer logging.Unlock()
	if _, done := log.Writer().(withoutModules); !done {
		log.SetOutput(withoutModules{log.Writer()})
	}
}

type withoutModules struct{ io.Writer }

// Write is called by the goroutine that logs, so its stack names the module.
func (w withoutModules) Write(line []byte) (int, error) {
	var stack [16]uintptr
	frames := runtime.CallersFrames(stack[:runtime.Callers(2, stack[:])])
	for {
		frame, more := frames.Next()
		if strings.HasPrefix(frame.Function, "github.com/libdns/") {
			return len(line), nil
		}
		if !more {
			return w.Writer.Write(line)
		}
	}
}

// openLinode puts our logger back: the module replaces it for the whole program at its first call, which sends nothing here.
func openLinode(token string) *linode.Provider {
	logging.Lock()
	defer logging.Unlock()
	logger, out, flags := slog.Default(), log.Writer(), log.Flags()
	p := &linode.Provider{APIToken: token}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = p.ListZones(ended)
	slog.SetDefault(logger)
	log.SetOutput(out)
	log.SetFlags(flags)
	return p
}
