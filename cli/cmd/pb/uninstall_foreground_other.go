//go:build !linux

package main

import "context"

func refuseForegroundDaemonAsPID1() error         { return nil }
func stopForegroundDaemons(context.Context) error { return nil }
