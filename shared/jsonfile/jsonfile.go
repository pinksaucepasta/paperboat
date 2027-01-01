// Package jsonfile says where in a file people write (JSON with comments: a policy, a recipe, a config sync file)
// something stands, and what they may have meant by a word it does not know.
package jsonfile

import (
	"bytes"
	"math"
	"strconv"
	"strings"

	"github.com/tailscale/hujson"
)

// Locator maps a path (["tunnels", "0", "target"]) to its line and columns in the source.
type Locator struct {
	src        []byte
	positions  map[string][2]int // path → offset of the key (or list item), offset of its value
	Duplicates []Duplicate       // keys that appear more than once
}

// Duplicate is a key written again: its path and where it stands the second time.
type Duplicate struct {
	Path   []string
	Offset int
}

// Locate finds everything in v, which was parsed from src.
func Locate(src []byte, v hujson.Value) *Locator {
	v.UpdateOffsets()
	l := &Locator{src: src, positions: map[string][2]int{}}
	l.walk(nil, v, v.StartOffset)
	return l
}

func (l *Locator) walk(path []string, v hujson.Value, keyAt int) {
	l.positions[strings.Join(path, "\x00")] = [2]int{keyAt, v.StartOffset}
	switch c := v.Value.(type) {
	case *hujson.Object:
		seen := map[string]bool{}
		for _, m := range c.Members {
			name := m.Name.Value.(hujson.Literal).String()
			child := append(append([]string(nil), path...), name)
			if seen[name] {
				l.Duplicates = append(l.Duplicates, Duplicate{child, m.Name.StartOffset})
				continue
			}
			seen[name] = true
			l.walk(child, m.Value, m.Name.StartOffset)
		}
	case *hujson.Array:
		for i, e := range c.Elements {
			l.walk(append(append([]string(nil), path...), strconv.Itoa(i)), e, e.StartOffset)
		}
	}
}

// LineCol turns a byte offset into a 1-based line and column.
func (l *Locator) LineCol(offset int) (int, int) {
	offset = min(offset, len(l.src))
	line := 1 + bytes.Count(l.src[:offset], []byte("\n"))
	return line, 1 + offset - (bytes.LastIndexByte(l.src[:offset], '\n') + 1)
}

// Key returns the line, the column of the key and the column of its value (0 when it is on another line). For a path the
// file does not have, like a key that is missing, it is what should hold it.
func (l *Locator) Key(path []string) (line, keyCol, valueCol int) {
	p, ok := l.positions[strings.Join(path, "\x00")]
	for !ok && len(path) > 0 {
		path = path[:len(path)-1]
		p, ok = l.positions[strings.Join(path, "\x00")]
	}
	line, keyCol = l.LineCol(p[0])
	valueLine, valueCol := l.LineCol(p[1])
	if valueLine != line {
		valueCol = 0
	}
	return line, keyCol, valueCol
}

// Suggest returns the candidate closest to s, or "" when none is close: a small edit distance,
// or one name containing the other ("ssh" → "managed_ssh").
func Suggest(s string, candidates []string) string {
	best, bestDistance := "", math.MaxInt
	for _, c := range candidates {
		d := distance(s, c)
		if len(s) >= 3 && (strings.Contains(c, s) || strings.Contains(s, c)) {
			d = min(d, 1)
		}
		if d < bestDistance {
			best, bestDistance = c, d
		}
	}
	if bestDistance <= max(2, len(s)/3) {
		return best
	}
	return ""
}

func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
