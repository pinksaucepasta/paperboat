package configsync

import _ "embed"

// Schema is the config sync file's JSON Schema (2020-12), generated from SourceConfig
// (cli/internal/hostruntime/configsync, whose TestSchemaIsGenerated keeps the two equal), served by the server at
// GET /v1/schemas/config-sync and printed by `pb config sync schema`.
//
//go:embed schema.json
var Schema []byte
