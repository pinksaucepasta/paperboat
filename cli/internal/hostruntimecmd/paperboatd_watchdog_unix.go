//go:build darwin || linux

package hostruntimecmd

import "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"

func newWatchdogNotifier() (watchdogNotifier, error) {
	notifier, err := service.NewPaperboatdNotifier()
	if err != nil {
		return nil, err
	}
	return notifier, nil
}
