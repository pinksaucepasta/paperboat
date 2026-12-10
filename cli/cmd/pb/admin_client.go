package main

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
)

// adminDo sends one admin operation to paperboatd and escalates a role refusal (sudo/UAC re-run, or the exact
// command, or the other-account sentence). A seam for tests.
var adminDo = adminclient.Do
