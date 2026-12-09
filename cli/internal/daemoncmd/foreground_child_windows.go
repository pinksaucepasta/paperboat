//go:build windows

package daemoncmd

import (
	"context"
	"io"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
)

type foregroundChild struct {
	argv    []string
	service func(context.Context) int
	values  func(context.Context) []string
	refresh func(context.Context)
	stderr  io.Writer
	signals []os.Signal
}

// run: there is no foreground service on Windows; runPaperboatd says so.
func (f foregroundChild) run(ctx context.Context) int { return f.service(ctx) }

var foregroundSignals []os.Signal

func waitRecipeValues(string, systemenv.Env, recipeRunner, io.Writer) func(context.Context) []string {
	return func(context.Context) []string { return nil }
}
