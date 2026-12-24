// Package command defines the injected action boundary used by the Cobra
// command tree. It does not parse process arguments or write global output.
package command

import (
	"context"
	"flag"
	"io"
)

type Action func(*Context) error

type Context struct {
	Context   context.Context
	Reader    io.Reader
	Writer    io.Writer
	ErrWriter io.Writer
	set       *flag.FlagSet
}

func NewContext(set *flag.FlagSet, reader io.Reader) *Context {
	return &Context{Context: context.Background(), Reader: reader, set: set}
}

func (c *Context) String(name string) string {
	if c == nil || c.set == nil {
		return ""
	}
	entry := c.set.Lookup(name)
	if entry == nil {
		return ""
	}
	return entry.Value.String()
}
func (c *Context) Bool(name string) bool {
	entry := c.set.Lookup(name)
	if entry == nil {
		return false
	}
	value, ok := entry.Value.(flag.Getter)
	if !ok {
		return false
	}
	result, _ := value.Get().(bool)
	return result
}
func (c *Context) Uint(name string) uint {
	entry := c.set.Lookup(name)
	if entry == nil {
		return 0
	}
	value, ok := entry.Value.(flag.Getter)
	if !ok {
		return 0
	}
	result, _ := value.Get().(uint)
	return result
}
func (c *Context) Args() Args { return Args{values: c.set.Args()} }

type Args struct{ values []string }

func (a Args) First() string { return a.Get(0) }
func (a Args) Get(index int) string {
	if index < 0 || index >= len(a.values) {
		return ""
	}
	return a.values[index]
}
func (a Args) Len() int { return len(a.values) }
