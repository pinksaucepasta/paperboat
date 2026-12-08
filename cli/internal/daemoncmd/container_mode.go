package daemoncmd

import "github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"

// inContainerMode is a daemon in a pb daemon --foreground container, whoever started it; tests replace it.
var inContainerMode = hostruntimecmd.InContainerMode
