"use client"

import { Change, countryName, Metrics, sourceName, Steps, TopList } from "@/components/analytics"
import type { Bar } from "@/components/bar-chart"
import { ErrorBlock } from "@/components/error-block"
import { FilterChip } from "@/components/filters"
import { Page, Panel } from "@/components/page"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { Time } from "@/components/time"
import { useApiQuery, useFeature, type Data } from "@/lib/api"
import { formatCount } from "@/lib/format"
import { useCount } from "@/lib/last-count"
import { useTab, useUrlParam } from "@/lib/url-state"
import { useTimeFormat } from "@/lib/use-time-format"
import { TextSkeleton } from "@/components/skeletons"
import { KeptWidth } from "@/components/kept"

type Site = Data<"/v1/admin/analytics/site">
type Console = Data<"/v1/admin/analytics/console">

const features: Record<string, string> = {
  terminal: "Terminal",
  exec: "Commands",
  ssh: "SSH",
  transfer: "File transfers",
  tunnel: "Tunnels",
  env: "ENV",
  recipe: "Recipes",
}
const funnelSteps = ["Signed up", "Added a machine", "Used it"]
const periods = { "7": "7 days", "30": "30 days", "90": "90 days" }
const share = (part: number, whole: number) => (whole > 0 ? Math.round((part / whole) * 100) : 0)

type Series = { day: string; value: number }[]

/** Days as the analytics service counts them; noon keeps the date in every zone. */
function useBars() {
  const time = useTimeFormat()
  return (series: Series | undefined, unit: string): Bar[] =>
    (series ?? []).map(({ day, value }) => ({
      key: day,
      label: time.date(`${day}T12:00:00Z`, "day"),
      value,
      text: `${formatCount(value)} ${unit}`,
    }))
}

export default function AnalyticsPage() {
  const [tab, setApp] = useTab(["site", "console"])
  // The website is ours, and only PostHog counts its visits.
  const own = useFeature("own_accounts")
  const posthog = useFeature("analytics")
  const website = !own && posthog
  const app = website ? tab : "console"
  const [asked, setDays] = useUrlParam("days", "30")
  const days = asked in periods ? asked : "30"
  return (
    <Page title="Analytics">
      <div className="flex flex-col gap-6">
        {website && (
          <PageTabs
            label="Analytics"
            value={app}
            onChange={setApp}
            tabs={[
              { id: "site", title: "Website" },
              { id: "console", title: "Console" },
            ]}
          />
        )}
        <div {...(website && tabPanelProps(app))} className="flex min-w-0 flex-col gap-8">
          <View
            key={app}
            app={app}
            days={days}
            firstUse={!website}
            period={
              <FilterChip
                filter={{
                  key: "period",
                  label: "Last",
                  value: days,
                  onChange: (v) => setDays(v ?? "30"),
                  required: true,
                  options: periods,
                }}
              />
            }
          />
        </div>
      </div>
    </Page>
  )
}

function View({
  app,
  days,
  period,
  firstUse,
}: {
  app: "site" | "console"
  days: string
  period: React.ReactNode
  /** The way to the first use stands here when there is no Website tab that has it. */
  firstUse: boolean
}) {
  const site = useApiQuery<Site>(
    ["analytics", "site", days],
    app === "site" ? `/v1/admin/analytics/site?days=${days}` : null,
    300_000,
  )
  const product = useApiQuery<Console>(
    ["analytics", "console", days],
    `/v1/admin/analytics/console?days=${days}`,
    300_000,
  )
  const query = app === "site" ? site : product
  const data = query.data
  const linked = useCount("linked", data && Number(Boolean(data.url)), 1) === 1
  if (query.isError && !data) return <ErrorBlock what="analytics" error={query.error} retry={() => query.refetch()} />
  const failed = Object.keys(data?.errors ?? {})
  return (
    <>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2 text-xs text-muted-foreground">
        {period}
        <span className="flex h-[1lh] items-center">
          <KeptWidth name="online" className="h-2.5 w-16">
            {data && <>{formatCount(data.online)} here now</>}
          </KeptWidth>
        </span>
        <span className="flex h-[1lh] items-center">
          <KeptWidth name="updated" className="h-2.5 w-32">
            {data && (
              <>
                Updated <Time iso={data.observed_at} relative />
              </>
            )}
          </KeptWidth>
        </span>
        {linked && (
          <a
            href={data?.url || undefined}
            target="_blank"
            rel="noreferrer"
            className="underline-offset-4 hover:text-foreground hover:underline"
          >
            Open in PostHog
          </a>
        )}
      </div>
      {failed.length > 0 && (
        <p role="alert" className="rounded-lg bg-warning/10 px-4 py-3 text-sm">
          PostHog didn’t answer for: {failed.map((name) => name.replaceAll("_", " ")).join(", ")}. Try again in a few
          minutes.
        </p>
      )}
      {app === "site" ? <Website d={site.data} product={product} /> : <Product d={product.data} firstUse={firstUse} />}
    </>
  )
}

function Website({ d, product }: { d?: Site; product: { data?: Console; isPending: boolean } }) {
  const bars = useBars()
  // The steps after the first are the console's, which answers by itself.
  const funnel = product.data?.funnel
  const steps = useCount("steps", product.isPending ? undefined : (funnel?.length ?? 0), 3) > 0
  return (
    <>
      <Metrics
        metrics={[
          {
            id: "visits",
            title: "Visits",
            counts: "Browser tabs that opened the website",
            ...d?.visitors,
            chart: {
              title: "Visits per day",
              bars: bars(
                d?.daily.map((r) => ({ day: r.day, value: r.visitors })),
                "visits",
              ),
            },
          },
          {
            id: "signups",
            title: "New accounts",
            counts: "People who finished signing up",
            ...d?.signups,
            chart: {
              title: "New accounts per day",
              bars: bars(
                d?.daily.map((r) => ({ day: r.day, value: r.signups })),
                "new",
              ),
            },
          },
        ]}
      />
      {steps && (
        <Steps
          title="From visit to first use"
          info="Everyone who signed up in this period, and how far they have come since, also after the period."
          steps={[
            { title: "Visited the website", count: d?.visitors.value },
            ...(funnel?.map((s, index) => ({ title: funnelSteps[index] ?? s.step, count: s.count })) ??
              funnelSteps.map((title) => ({ title }))),
          ]}
        />
      )}
      <div className="grid grid-cols-1 gap-x-10 gap-y-8 md:grid-cols-2">
        <TopList title="Pages" info="Visits that opened the page." empty="No visits yet." rows={d?.pages} />
        <TopList
          title="Sources"
          info="The site a visit came from, and how many of its visits clicked sign up."
          empty="No visits yet."
          rows={d?.referrers.map((r) => ({
            name: sourceName(r.name),
            count: r.visitors,
            note: r.signup_clicks > 0 ? `${r.signup_clicks} to sign-up` : undefined,
          }))}
        />
        <TopList
          title="Countries"
          info="Where the visits came from."
          empty="No visits yet."
          rows={d?.countries.map((r) => ({ name: countryName(r.name), count: r.count }))}
        />
        <TopList
          title="Campaigns"
          info="Visits through a link with a campaign name (utm_campaign)."
          empty="No campaign links were used."
          rows={d?.campaigns.map((r) => ({
            name: r.name,
            count: r.visitors,
            note: r.signup_clicks > 0 ? `${r.signup_clicks} to sign-up` : undefined,
          }))}
        />
      </div>
    </>
  )
}

function Product({ d, firstUse }: { d?: Console; firstUse: boolean }) {
  const sells = useFeature("billing")
  const bars = useBars()
  const stay = d?.retention
  const before = d && d.weekly_active.previous + d.paid.previous + d.retention.previous_size
  // A server nobody uses yet loads as that one line.
  const some = useCount("some", d && Number(d.active_accounts + d.online + before! > 0 || d.funnel.length > 0), 1) > 0
  const steps = useCount("steps", d?.funnel.length, 3) > 0
  if (!some)
    return (
      <p className="py-12 text-center text-sm text-muted-foreground">
        No numbers for this period yet. They start as soon as somebody uses Paperboat.
      </p>
    )
  const active = {
    title: "Active people per day",
    bars: bars(
      d?.daily.map((r) => ({ day: r.day, value: r.active })),
      "active",
    ),
  }
  return (
    <>
      <Metrics
        metrics={[
          {
            id: "day",
            title: "Active today",
            counts: "Used Paperboat in the last 24 hours",
            ...d?.daily_active,
            chart: active,
          },
          {
            id: "week",
            title: "Active this week",
            counts: "Used Paperboat in the last 7 days",
            ...d?.weekly_active,
            chart: {
              title: "Active people per week",
              bars: bars(
                d?.weekly.map((r) => ({ day: r.name, value: r.count })),
                "active in the week",
              ),
            },
          },
          ...(sells
            ? [
                {
                  id: "paid",
                  title: "New paying customers",
                  counts: "Finished a checkout in this period",
                  ...d?.paid,
                  chart: {
                    title: "New paying customers per day",
                    bars: bars(
                      d?.daily.map((r) => ({ day: r.day, value: r.paid })),
                      "new",
                    ),
                  },
                },
              ]
            : []),
        ]}
      />
      {firstUse && steps && (
        <Steps
          title="From sign-up to first use"
          info="Everyone who signed up in this period, and how far they have come since, also after the period."
          steps={
            d?.funnel.map((s, index) => ({ title: funnelSteps[index] ?? s.step, count: s.count })) ??
            funnelSteps.map((title) => ({ title }))
          }
        />
      )}
      <div className="grid grid-cols-1 gap-x-10 gap-y-8 md:grid-cols-2">
        <TopList
          title="What they use"
          info={`Of the ${formatCount(d?.active_accounts ?? 0)} people active in this period, how many used each.`}
          empty="Nothing used yet."
          rows={d?.adoption
            .filter((a) => features[a.name])
            .sort((a, b) => b.count - a.count)
            .map((a) => ({ name: features[a.name], count: a.count, note: `${share(a.count, d.active_accounts)}%` }))}
        />
        <Panel
          title="Do they stay"
          info="People who signed up at least a week ago in this period and were still active a week or more later."
        >
          {!stay ? (
            <div className="flex flex-col gap-2">
              <TextSkeleton line="text-2xl" className="w-14" />
              <span className="h-2 rounded-full bg-surface" />
              <TextSkeleton className="w-56" />
            </div>
          ) : stay.size === 0 ? (
            <p className="py-6 text-center text-sm text-muted-foreground">
              Nobody signed up a week ago or more in this period.
            </p>
          ) : (
            <div className="flex flex-col gap-2 text-sm">
              <span className="flex items-baseline gap-2">
                <span className="text-2xl font-semibold tabular-nums">{share(stay.retained, stay.size)}%</span>
                {stay.previous_size > 0 && (
                  <span className="text-xs">
                    <Change
                      points
                      value={share(stay.retained, stay.size)}
                      previous={share(stay.previous_retained, stay.previous_size)}
                    />
                  </span>
                )}
              </span>
              <span className="h-2 overflow-hidden rounded-full bg-surface">
                <span
                  className="block h-full rounded-full bg-primary/70"
                  style={{ width: `${share(stay.retained, stay.size)}%` }}
                />
              </span>
              <span className="text-muted-foreground">
                {formatCount(stay.retained)} of {formatCount(stay.size)} still active after a week
              </span>
            </div>
          )}
        </Panel>
      </div>
    </>
  )
}
