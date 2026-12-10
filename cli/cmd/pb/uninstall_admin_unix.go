//go:build !windows

package main

import "os"

func currentProcessIsAdmin() bool { return os.Geteuid() == 0 }
