//go:build !windows

package windowsopenssh

import "github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"

func withoutServiceSecurity(options atomicfile.Options) atomicfile.Options { return options }
