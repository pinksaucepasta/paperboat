"use client"

import { CaretUpDownIcon, PlusIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useApiQuery, useWorkspace } from "@/lib/api"
import { usableDomains, workspaceDomainsQuery } from "@/lib/workspace-domains"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { fieldBox, FieldValue } from "@/components/crumb-picker"
import { cn } from "@/lib/utils"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"

/** A name under a domain; `domain` is "" for the one Paperboat gives. */
export type Address = { name: string; domain: string }

/** Splits a hostname into the name typed and the workspace domain it sits under; "@" is the domain itself. */
export function splitHostname(hostname: string, domains: string[]): Address {
  const domain = [...domains]
    .sort((a, b) => b.length - a.length)
    .find((d) => hostname === d || hostname.endsWith(`.${d}`))
  if (!domain) {
    const dot = hostname.indexOf(".")
    return { name: hostname.slice(0, dot), domain: hostname.slice(dot + 1) }
  }
  return { name: hostname === domain ? "@" : hostname.slice(0, -domain.length - 1), domain }
}

/** The hostname on your own domain. */
export const hostnameOf = ({ name, domain }: Address) => (name === "@" ? domain : `${name}.${domain}`)

/**
 * An address in one box: a name, and the domain it is under. The domains are the one Paperboat gives (`ours`) and the
 * workspace's verified ones, whose DNS and certificate are set up already.
 */
export function AddressInput({
  id,
  value,
  onChange,
  ours,
  given,
  fixed,
  placeholder = "random",
  invalid,
  describedBy,
}: {
  id: string
  value: Address
  onChange: (value: Address) => void
  /** Paperboat's domain; without it only your own are offered. */
  ours?: string
  /** Where a port enters on Paperboat's domain, which has no name to choose; "" while it is asked. */
  given?: string
  /** The name under Paperboat's domain where it cannot be chosen here: what it is, or "" for a random one. */
  fixed?: string
  placeholder?: string
  invalid?: boolean
  /** The line below, which says what is wrong with it. */
  describedBy?: string
}) {
  const workspace = useWorkspace()
  const list = useApiQuery({ ...workspaceDomainsQuery(workspace?.id ?? ""), enabled: Boolean(workspace) })
  const domains = usableDomains(list.data)
  const domain = value.domain || (ours || given !== undefined ? "" : (domains[0] ?? ""))
  const locked = !domain && fixed !== undefined
  const menu = (
    <DropdownMenuContent align="end" className="w-max max-w-80 min-w-44">
      <DropdownMenuRadioGroup value={domain} onValueChange={(next) => onChange({ ...value, domain: String(next) })}>
        {(ours || given ? ["", ...domains] : domains).map((each) => (
          <DropdownMenuRadioItem key={each} value={each} closeOnClick className="font-mono">
            <span className="truncate">{each || given || ours}</span>
          </DropdownMenuRadioItem>
        ))}
      </DropdownMenuRadioGroup>
      {(ours || given || domains.length > 0) && <DropdownMenuSeparator />}
      <DropdownMenuItem render={<Link href="/network/domains#domains" />}>
        <PlusIcon />
        Add a domain
      </DropdownMenuItem>
    </DropdownMenuContent>
  )
  if (given !== undefined && !domain)
    return (
      <DropdownMenu>
        <DropdownMenuTrigger id={id} render={fieldBox} aria-label={`Domain: ${given}`} aria-describedby={describedBy}>
          <FieldValue>
            <span className="truncate font-mono">{given}</span>
          </FieldValue>
        </DropdownMenuTrigger>
        {menu}
      </DropdownMenu>
    )
  return (
    <InputGroup>
      <InputGroupInput
        id={id}
        placeholder={placeholder}
        value={locked ? fixed : value.name}
        disabled={locked || Boolean(list.data && !domain && !ours)}
        onChange={(event) => onChange({ name: event.target.value.trim().toLowerCase(), domain })}
        aria-invalid={invalid}
        aria-describedby={describedBy}
        className="font-mono"
        autoComplete="off"
        autoCapitalize="none"
        spellCheck={false}
      />
      <InputGroupAddon align="inline-end" className="max-w-3/5 has-[>button]:mr-0">
        <DropdownMenu>
          <DropdownMenuTrigger
            aria-label={`Domain: ${domain || ours || "none yet"}`}
            className="inline-flex h-5 min-w-0 items-center gap-1.5 rounded-sm font-mono text-sm font-normal text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/30 md:text-xs/relaxed"
          >
            <span className="truncate">{domain || ours ? `.${domain || ours}` : "Your domain"}</span>
            <CaretUpDownIcon className="size-3.5 shrink-0 text-muted-foreground" />
          </DropdownMenuTrigger>
          {menu}
        </DropdownMenu>
      </InputGroupAddon>
    </InputGroup>
  )
}
