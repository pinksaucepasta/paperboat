import { defineConfig, globalIgnores } from "eslint/config"
import shared from "../packages/ui/eslint.config.mjs"

export default defineConfig([
  ...shared,
  globalIgnores([
    // Generated from paperboat-server's OpenAPI document.
    "lib/api-schema.d.ts",
  ]),
])
