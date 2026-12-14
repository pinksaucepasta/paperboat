package main

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

const serverRecordCommandName = "__server-record"

// serverRecordLoginUser: an elevated pb on Windows runs as the signed-in user, whose own sign-in it reads.
var serverRecordLoginUser = func() (statedir.Install, bool) { return statedir.Install{}, false }

var removeServerRecordAs = func(*command.Context, statedir.Install) string { return "" }
