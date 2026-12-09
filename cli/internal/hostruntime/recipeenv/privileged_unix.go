//go:build !windows

package recipeenv

import "os"

func privileged() bool { return os.Geteuid() == 0 }
