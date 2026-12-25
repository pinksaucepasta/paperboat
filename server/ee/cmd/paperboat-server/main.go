// The hosted Paperboat server: the core with server/ee.
package main

import (
	"github.com/pinksaucepasta/paperboat/server/ee"
	"github.com/pinksaucepasta/paperboat/server/internal/servercmd"
)

func main() { servercmd.Main(ee.Edition()) }
