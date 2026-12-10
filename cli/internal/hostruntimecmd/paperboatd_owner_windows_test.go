package hostruntimecmd

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowstest"
)

func ownNewObjectsAsAdministrators(t *testing.T) { windowstest.OwnNewObjectsAsAdministrators(t) }
