//go:build !coreedition

package e2e

import (
	"github.com/pinksaucepasta/paperboat/server/ee"
	"github.com/pinksaucepasta/paperboat/server/internal/app"
)

// These tests run the full server. With -tags coreedition the same tests run the core alone (edition_core_test.go).
const coreEdition = false

func edition() app.Edition { return ee.Edition() }
