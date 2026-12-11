package procdiag

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"io"
	"regexp"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
)

const (
	// MaximumProfileBytes bounds one sanitized profile.
	MaximumProfileBytes = 512 << 10
	// MaximumPackedBytes bounds a compressed profile sent between processes: base64 in JSON, it fits the 64 KiB
	// hostd lifecycle frame.
	MaximumPackedBytes = 44 << 10
	// maximumRawBytes bounds what is read from the runtime before sanitizing, which only removes bytes.
	maximumRawBytes = 4 << 20
	truncatedLine   = "...truncated..."

	// A service samples 1 in mutexSampleFraction contended mutex unlocks, and on average one blocking event per
	// blockSampleNanoseconds spent blocked (every longer one). Without these the two profiles are always empty.
	mutexSampleFraction    = 100
	blockSampleNanoseconds = 10_000_000
)

// EnableSampling turns on mutex and block profiling in a long-running service.
func EnableSampling() {
	runtime.SetMutexProfileFraction(mutexSampleFraction)
	runtime.SetBlockProfileRate(blockSampleNanoseconds)
}

// Profile is one sanitized profile.
type Profile struct {
	Name      string
	Text      []byte
	Truncated bool
}

func validProfile(name string) bool { return slices.Contains(Profiles, name) }

// Collect reads one profile of this process.
func Collect(name string) (Profile, error) {
	source := pprof.Lookup(name)
	if !validProfile(name) || source == nil {
		return Profile{}, ErrInvalid
	}
	debug := 1
	if name == "goroutine" {
		debug = 2
	}
	raw := &cappedBuffer{limit: maximumRawBytes}
	if err := source.WriteTo(raw, debug); err != nil {
		return Profile{}, err
	}
	text, truncated := Sanitize(raw.Bytes(), MaximumProfileBytes)
	return Profile{Name: name, Text: text, Truncated: truncated || raw.truncated}, nil
}

// cappedBuffer keeps the first limit bytes and accepts the rest, so a large profile is truncated and not an error.
type cappedBuffer struct {
	buf       bytes.Buffer // not embedded: its ReadFrom (io.Copy, os/exec) would bypass Write's bound
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(value []byte) (int, error) {
	if room := b.limit - b.buf.Len(); len(value) > room {
		b.truncated = true
		b.buf.Write(value[:max(room, 0)])
	} else {
		b.buf.Write(value)
	}
	return len(value), nil
}

func (b *cappedBuffer) Bytes() []byte { return b.buf.Bytes() }

var (
	goroutineLine = regexp.MustCompile(`^(goroutine \d+)(?: gp=\S+ m=\S+(?: mp=\S+)?)? (\[[A-Za-z0-9 ,.()/_*+-]{1,96}\])`)
	elidedLine    = regexp.MustCompile(`^\.\.\.[a-z0-9 ]{1,64}\.\.\.$`)
	createdLine   = regexp.MustCompile(`^created by (\S+)( in goroutine \d+)?$`)
	locationLine  = regexp.MustCompile(`^\t(.+):(\d+)(?: \+0x[0-9a-f]+)?(?: fp=.*)?$`)
	frameLine     = regexp.MustCompile(`^#\s+0x[0-9a-f]+\s+(\S+?)(\+0x[0-9a-f]+)?\s+(\S.*):(\d+)$`)
	// keptFrameLine is frameLine as Sanitize writes it, so that sanitizing again keeps it.
	keptFrameLine = regexp.MustCompile(`^#\t([A-Za-z0-9_./()*\[\]{}·%~-]{1,256}(?:\+0x[0-9a-f]+)?)\t(?:[A-Za-z0-9_.-]{1,128}|\?):\d+$`)
	sampleLine    = regexp.MustCompile(`^(\d+: \d+ \[\d+: \d+\]|\d+ \d+) @(?: 0x[0-9a-f]+)*$`)
	headerLine    = regexp.MustCompile(`^(?:heap profile: \d+: \d+ \[\d+: \d+\] @ heap/\d+|--- (?:mutex|contention):|cycles/second=\d+|sampling period=\d+|# runtime\.MemStats|# [A-Za-z]{1,32} = (?:true|false|\[[0-9 ]*\]|[0-9][0-9 ./]*))$`)
	functionName  = regexp.MustCompile(`^[A-Za-z0-9_./()*\[\]{}·%~+-]{1,256}$`)
	fileName      = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
)

// Sanitize holds a text profile to the support bundle's rules, line by line: only the shapes the runtime writes are
// kept, a source file is its base name (no build or home directory), and argument words, addresses and goroutine labels
// are removed. A line of any other shape is dropped. The result is at most limit bytes of whole lines.
func Sanitize(raw []byte, limit int) ([]byte, bool) {
	var result bytes.Buffer
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 64<<10), 64<<10)
	truncated := false
	for scanner.Scan() {
		line, keep := sanitizeLine(scanner.Text())
		if !keep {
			continue
		}
		if result.Len()+len(line)+len(truncatedLine)+2 > limit {
			truncated = true
			break
		}
		result.WriteString(line)
		result.WriteByte('\n')
		truncated = truncated || line == truncatedLine
	}
	if scanner.Err() != nil {
		truncated = true
	}
	if truncated && !bytes.HasSuffix(result.Bytes(), []byte(truncatedLine+"\n")) && result.Len()+len(truncatedLine)+1 <= limit {
		result.WriteString(truncatedLine + "\n")
	}
	return result.Bytes(), truncated
}

func sanitizeLine(line string) (string, bool) {
	if line == "" || line == truncatedLine || elidedLine.MatchString(line) || headerLine.MatchString(line) {
		return line, true
	}
	if m := goroutineLine.FindStringSubmatch(line); m != nil {
		return m[1] + " " + m[2] + ":", true
	}
	if m := createdLine.FindStringSubmatch(line); m != nil {
		return "created by " + m[1] + m[2], functionName.MatchString(m[1])
	}
	if m := locationLine.FindStringSubmatch(line); m != nil {
		return "\t" + baseName(m[1]) + ":" + m[2], true
	}
	if keptFrameLine.MatchString(line) {
		return line, true
	}
	if m := frameLine.FindStringSubmatch(line); m != nil {
		return "#\t" + m[1] + m[2] + "\t" + baseName(m[3]) + ":" + m[4], functionName.MatchString(m[1])
	}
	if m := sampleLine.FindStringSubmatch(line); m != nil {
		return m[1] + " @", true
	}
	// A call: name(argument words).
	if strings.HasSuffix(line, ")") {
		depth := 0
		for i := len(line) - 1; i > 0; i-- {
			switch line[i] {
			case ')':
				depth++
			case '(':
				depth--
			}
			if depth == 0 {
				return line[:i] + "(...)", functionName.MatchString(line[:i])
			}
		}
	}
	return "", false
}

// baseName takes either separator: a bundle is read on a different system from the one that built the binary.
func baseName(path string) string {
	name := path[strings.LastIndexAny(path, `/\`)+1:]
	if !fileName.MatchString(name) {
		return "?"
	}
	return name
}

// pack compresses a profile, cutting it until it fits one answer.
func pack(profile Profile) (Answer, error) {
	text, truncated := profile.Text, profile.Truncated
	for limit := len(text); ; limit /= 2 {
		var packed bytes.Buffer
		writer := gzip.NewWriter(&packed)
		if _, err := writer.Write(text); err != nil {
			return Answer{}, err
		}
		if err := writer.Close(); err != nil {
			return Answer{}, err
		}
		if packed.Len() <= MaximumPackedBytes {
			return Answer{Data: packed.Bytes(), Truncated: truncated}, nil
		}
		text, _ = Sanitize(profile.Text, limit/2)
		truncated = true
	}
}

// Unpack reads a profile another process sent. It is bounded and sanitized again, so what enters a bundle never
// depends on the other process's version.
func Unpack(name string, answer Answer) (Profile, error) {
	if !validProfile(name) || !answer.Valid() || len(answer.Data) == 0 {
		return Profile{}, ErrInvalid
	}
	reader, err := gzip.NewReader(bytes.NewReader(answer.Data))
	if err != nil {
		return Profile{}, ErrInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(reader, MaximumProfileBytes+1))
	if err != nil {
		return Profile{}, ErrInvalid
	}
	text, truncated := Sanitize(raw, MaximumProfileBytes)
	return Profile{Name: name, Text: text, Truncated: truncated || answer.Truncated || len(raw) > MaximumProfileBytes}, nil
}
