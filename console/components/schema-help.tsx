"use client"

import { ArrowSquareOutIcon, SparkleIcon } from "@phosphor-icons/react"
import { clientConfigQuery, useApiQuery } from "@/lib/api"
import { CommandBlock } from "@/components/add-machine-dialog"
import { CopyRow } from "@/components/copy-button"
import { Button } from "@/components/ui/button"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"

const files = {
  policy: { name: "Paperboat access policy (JSON with comments)", edit: "my current policy and what should change" },
  recipe: { name: "Paperboat recipe (JSON with comments)", edit: "what the machines are for" },
  "config-sync": { name: "Paperboat config-sync.jsonc file", edit: "which files I want on every machine" },
} as const

/**
 * "Write with AI": the address of a file's JSON Schema and a prompt around it, to hand to an agent. The server
 * serves the schema its own validator is tested against, to anyone, so the agent needs no sign-in.
 */
export function SchemaHelp({ file }: { file: keyof typeof files }) {
  const issuer = useApiQuery(clientConfigQuery).data?.issuer
  const url = issuer && `${issuer.replace(/\/+$/, "")}/v1/schemas/${file}`
  const { name, edit } = files[file]
  return (
    <Popover>
      <PopoverTrigger render={<Button type="button" variant="outline" size="lg" disabled={!url} />}>
        <SparkleIcon data-icon="inline-start" />
        Write with AI
      </PopoverTrigger>
      {url && (
        <PopoverContent
          align="end"
          className="w-96 max-w-(--available-width) gap-3 p-4 text-sm"
          data-schema-help={file}
        >
          <div className="flex flex-col gap-1.5">
            <span className="font-medium">Give this to your AI agent</span>
            <CommandBlock
              wrap="words"
              label="Copy prompt"
              command={`Write a ${name} for me. Read its JSON Schema first and follow it exactly: ${url}\n\nAsk me for ${edit}, then give me the whole file.`}
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <span className="font-medium">Schema</span>
            <CopyRow value={url} className="bg-muted font-mono text-xs" />
            <a
              href={url}
              target="_blank"
              rel="noopener"
              className="flex items-center gap-1 self-start text-muted-foreground hover:text-foreground hover:underline"
            >
              Open the schema
              <ArrowSquareOutIcon className="size-3.5" />
            </a>
          </div>
        </PopoverContent>
      )}
    </Popover>
  )
}
