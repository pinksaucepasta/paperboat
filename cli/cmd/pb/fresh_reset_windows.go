//go:build windows

package main

import (
	"errors"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

func existingFreshEnrollmentExecutable() (string, error) {
	layout, err := service.DefaultLayout("windows")
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(layout.Binary); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	if _, err := installsource.Inspect(layout.Binary, "resume", installsource.Custom); err != nil {
		return "", err
	}
	return layout.Binary, nil
}
