// The rules of the console, the admin panel and this package; both apps start from them.
import { defineConfig, globalIgnores } from "eslint/config"
import nextVitals from "eslint-config-next/core-web-vitals"
import nextTs from "eslint-config-next/typescript"

// shadcn's files in components/ui are never edited; what we add is in the wrapper of the same name, and only it imports them.
const wrapped = [
  "alert-dialog",
  "breadcrumb",
  "button",
  "command",
  "context-menu",
  "dialog",
  "dropdown-menu",
  "input",
  "input-group",
  "resizable",
  "select",
  "sheet",
  "switch",
  "toggle-group",
]

const eslintConfig = defineConfig([
  ...nextVitals,
  ...nextTs,
  // Rendering must not read the clock, zone or locale directly: the server and the browser's
  // hydrating render would disagree (a hydration error). Times go through useTimeFormat/useNow
  // (lib/use-time-format.ts), which render a stable form until hydrated. Code that runs only in
  // event handlers or effects may disable this per line with the reason.
  {
    files: ["app/**/*.{ts,tsx}", "components/**/*.{ts,tsx}", "hooks/**/*.{ts,tsx}"],
    rules: {
      "no-restricted-syntax": [
        "error",
        {
          selector: "CallExpression[callee.object.name='Date'][callee.property.name='now']",
          message: "Date.now() in a component differs between server and browser; use useNow() or useTimeFormat().",
        },
        {
          selector: "NewExpression[callee.name='Date'][arguments.length=0]",
          message: "new Date() in a component differs between server and browser; use useNow() or useTimeFormat().",
        },
        {
          selector: "CallExpression[callee.property.name=/^toLocale(Date|Time)?String$/]",
          message: "toLocale*String depends on the viewer's locale and zone; use useTimeFormat().",
        },
        {
          selector:
            "NewExpression[callee.object.name='Intl'][callee.property.name=/^(DateTimeFormat|RelativeTimeFormat)$/]",
          message: "Date formatters belong in lib/format.ts and render through useTimeFormat().",
        },
      ],
      "no-restricted-imports": [
        "error",
        {
          paths: [
            {
              name: "@/lib/format",
              importNames: ["formatDate", "formatDateStable", "formatDateTime", "formatExact", "formatStable"],
              message: "Use useTimeFormat() so the first render is the same on the server and in the browser.",
            },
            ...wrapped.map((name) => ({
              name: `@/components/ui/${name}`,
              message: `Import from @/components/${name}.`,
            })),
            { name: "@/components/ui/table", message: "A list is Table from @/components/data-table." },
          ],
        },
      ],
    },
  },
  {
    files: [
      "components/ui/**",
      "components/sidebar.tsx",
      "components/list-table.tsx",
      ...wrapped.map((name) => `components/${name}.tsx`),
    ],
    rules: { "no-restricted-imports": "off" },
  },
  // Override default ignores of eslint-config-next.
  globalIgnores([
    // Default ignores of eslint-config-next:
    ".next/**",
    ".next-*/**",
    "out/**",
    "build/**",
    "next-env.d.ts",
    // Generated from server/docs/openapi.json.
    "lib/api-schema.d.ts",
  ]),
])

export default eslintConfig
