"use client"

import { DownloadSimpleIcon } from "@phosphor-icons/react"
import { AuditList } from "@/components/audit-list"
import { ListToolbar } from "@/components/list-toolbar"
import { Page } from "@/components/page"
import { Button } from "@/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/dropdown-menu"
import { TimeZoneHint } from "@/components/fields"
import { Input } from "@/components/input"
import { useFeature, type Schemas } from "@/lib/api"
import { formatTimeZoneHint } from "@/lib/format"
import { useAllPages } from "@/lib/paging"
import { useUrlParam, useUrlSearch } from "@/lib/url-state"
import { useNow } from "@/lib/use-now"

/** The words before the dot of the actions each choice covers (server/internal/audit/catalog.go). */
const what = (own: boolean, sells: boolean, publishes: boolean): Record<string, string> => ({
  "user,team,member,invitation": "Users and teams",
  "customer_record.opened": "Customer records opened",
  "machine,ssh,file,terminal,recording": "Machines",
  "tunnel,domain": "Tunnels and domains",
  ...(sells && { "plan,allowance,bandwidth,payment,plan_settings": "Plans and payments" }),
  ...(own ? { "hostname,ip": "Blocked addresses" } : { "hostname,ip,abuse_report": "Abuse" }),
  "region,node,server": "Regions and nodes",
  ...(publishes && { "release,oldest_version": "Releases" }),
  "announcement,notice,mail": "Announcements",
  "operator,emergency,signing_key": "Operators and emergency",
})
const spans: Record<string, number> = { day: 1, week: 7, month: 30 }

/** A time picked in the viewer's zone as the server takes it; `end` includes the picked minute. */
const pickedTime = (picked: string, end = false) => {
  const at = Date.parse(picked)
  return Number.isNaN(at) ? "" : new Date(at + (end ? 60_000 : 0)).toISOString()
}

export default function AuditPage() {
  const own = useFeature("own_accounts")
  const sells = useFeature("billing")
  const publishes = useFeature("releases")
  const [typed, setTyped, about] = useUrlSearch("q")
  const [who, setWho] = useUrlParam("who")
  const [action, setAction] = useUrlParam("what")
  const [when, setWhen] = useUrlParam("when")
  const [from, setFrom] = useUrlParam("from")
  const [to, setTo] = useUrlParam("to")
  const [result, setResult] = useUrlParam("result")
  // To the hour, so the list's address stays the same while it is open.
  const now = useNow(60_000)
  const hour = Math.floor(now / 3_600_000) * 3_600_000
  const fromZone = now ? formatTimeZoneHint(from, now) : ""
  const toZone = now ? formatTimeZoneHint(to, now) : ""
  const splitZone = Boolean(fromZone && toZone && fromZone !== toZone)
  const operators = useAllPages<Schemas["OperatorSummary"]>("/v1/admin/operators")
  const names: Record<string, string> = {
    staff: "Any operator",
    ...Object.fromEntries((operators.data ?? []).map((o) => [o.email, o.name ? `${o.name} (${o.email})` : o.email])),
  }
  const filters = {
    about,
    by: who === "staff" ? "staff" : "",
    actor: who === "staff" ? "" : who,
    action,
    result,
    since:
      when === "custom"
        ? pickedTime(from)
        : when && hour
          ? new Date(hour - spans[when] * 86_400_000).toISOString()
          : "",
    until: when === "custom" ? pickedTime(to, true) : "",
  }
  const exported = (format: string) =>
    `/api/v1/admin/audit/export?${new URLSearchParams(Object.entries({ ...filters, format }).filter(([, value]) => value))}`
  return (
    <Page title="Audit log">
      <div className="flex flex-col gap-3">
        <ListToolbar
          search={{ value: typed, onChange: setTyped, placeholder: "Search the log" }}
          filters={[
            {
              key: "who",
              label: "Who",
              value: who || undefined,
              valueLabel: names[who] ?? who,
              onChange: (v) => setWho(v ?? ""),
              options: names,
            },
            {
              key: "what",
              label: "What",
              value: action || undefined,
              onChange: (v) => setAction(v ?? ""),
              options: what(own, sells, publishes),
            },
            {
              key: "when",
              label: "When",
              value: when || undefined,
              onChange: (v) => setWhen(v ?? ""),
              options: { day: "Last 24 hours", week: "Last 7 days", month: "Last 30 days", custom: "Pick times" },
              extra: when === "custom" && (
                <span className="flex flex-wrap items-center gap-1.5 text-sm text-muted-foreground max-sm:w-full max-sm:flex-col max-sm:items-stretch">
                  <Input
                    type="datetime-local"
                    aria-label="From"
                    className="h-8 sm:w-52"
                    value={from}
                    onChange={(e) => setFrom(e.target.value)}
                  />
                  {splitZone && <TimeZoneHint value={from} />}
                  <span className="max-sm:hidden">to</span>
                  <Input
                    type="datetime-local"
                    aria-label="To"
                    className="h-8 sm:w-52"
                    value={to}
                    onChange={(e) => setTo(e.target.value)}
                  />
                  <TimeZoneHint value={to || from} />
                </span>
              ),
            },
            {
              key: "result",
              label: "Result",
              value: result || undefined,
              onChange: (v) => setResult(v ?? ""),
              options: { success: "Done", denied: "Refused", failed: "Failed" },
            },
          ]}
        >
          <DropdownMenu>
            <DropdownMenuTrigger render={<Button variant="outline" size="lg" />}>
              <DownloadSimpleIcon data-icon="inline-start" />
              Export
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem render={<a href={exported("csv")} download />}>CSV, for a spreadsheet</DropdownMenuItem>
              <DropdownMenuItem render={<a href={exported("jsonl")} download />}>
                JSON lines, for a program
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </ListToolbar>
        <AuditList
          filters={filters}
          empty={Object.values(filters).some(Boolean) ? "Nothing matches." : "Nothing yet."}
        />
      </div>
    </Page>
  )
}
