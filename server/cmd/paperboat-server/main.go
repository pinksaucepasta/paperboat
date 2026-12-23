// The core Paperboat server, without server/ee.
package main

import (
	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/servercmd"
)

func main() { servercmd.Main(app.Edition{}) }
