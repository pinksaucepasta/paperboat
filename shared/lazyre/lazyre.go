// Package lazyre is a regular expression that is compiled when it is first used, for package-level patterns: pb and each
// of the daemon's processes link in over a hundred, most run only for a failure or a support bundle, and compiling them
// all took 8 ms and 6.7 MB at every start. The design is Go's own internal/lazyregexp.
package lazyre

import (
	"os"
	"regexp"
	"strings"
	"sync"
)

// Regexp is a pattern compiled at its first use; safe for concurrent use.
type Regexp struct {
	source string
	once   sync.Once
	rx     *regexp.Regexp
}

var inTest = len(os.Args) > 0 && strings.HasSuffix(strings.TrimSuffix(os.Args[0], ".exe"), ".test")

// New panics on a bad pattern when it is first used; in a test binary at once, so every package's tests check its patterns.
func New(source string) *Regexp {
	r := &Regexp{source: source}
	if inTest {
		r.re()
	}
	return r
}

func (r *Regexp) re() *regexp.Regexp {
	r.once.Do(func() { r.rx = regexp.MustCompile(r.source) })
	return r.rx
}

func (r *Regexp) String() string                             { return r.source }
func (r *Regexp) Match(b []byte) bool                        { return r.re().Match(b) }
func (r *Regexp) MatchString(s string) bool                  { return r.re().MatchString(s) }
func (r *Regexp) FindString(s string) string                 { return r.re().FindString(s) }
func (r *Regexp) FindStringIndex(s string) []int             { return r.re().FindStringIndex(s) }
func (r *Regexp) FindStringSubmatch(s string) []string       { return r.re().FindStringSubmatch(s) }
func (r *Regexp) FindStringSubmatchIndex(s string) []int     { return r.re().FindStringSubmatchIndex(s) }
func (r *Regexp) FindSubmatch(b []byte) [][]byte             { return r.re().FindSubmatch(b) }
func (r *Regexp) FindAllString(s string, n int) []string     { return r.re().FindAllString(s, n) }
func (r *Regexp) FindAllStringIndex(s string, n int) [][]int { return r.re().FindAllStringIndex(s, n) }
func (r *Regexp) FindAllStringSubmatch(s string, n int) [][]string {
	return r.re().FindAllStringSubmatch(s, n)
}
func (r *Regexp) ReplaceAllString(s, repl string) string { return r.re().ReplaceAllString(s, repl) }
func (r *Regexp) ReplaceAllLiteralString(s, repl string) string {
	return r.re().ReplaceAllLiteralString(s, repl)
}
func (r *Regexp) ReplaceAllFunc(b []byte, repl func([]byte) []byte) []byte {
	return r.re().ReplaceAllFunc(b, repl)
}
func (r *Regexp) ReplaceAllStringFunc(s string, repl func(string) string) string {
	return r.re().ReplaceAllStringFunc(s, repl)
}
