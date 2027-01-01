import { defineConfig, globalIgnores } from "eslint/config"
import shared from "../packages/ui/eslint.config.mjs"

export default defineConfig([
  ...shared,
  globalIgnores([
    // The browser terminal runtime, copied as built.
    "public/terminal/**",
    // The ENV vault worker and the Go toolchain's wasm_exec.js, copied as built.
    "public/environment-vault/**",
  ]),
])
