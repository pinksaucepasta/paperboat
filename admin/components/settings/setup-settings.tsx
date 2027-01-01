"use client"

import { ErrorBlock } from "@/components/error-block"
import { HoverTip } from "@/components/hover-tip"
import { OneLine } from "@/components/one-line"
import { Panel } from "@/components/page"
import { TextSkeleton } from "@/components/skeletons"
import { useApiQuery, type Data } from "@/lib/api"
import { useCount } from "@/lib/last-count"
import { isTelling, plainName, reason, withTracker } from "@/lib/setup-settings"

/** What was set when the server was set up, from the settings file on its machine: read only and without its secrets. */
export function SetupSettings() {
  const file = useApiQuery<Data<"/v1/admin/settings/file">>(["settings-file"], "/v1/admin/settings/file")
  const servers = useApiQuery<Data<"/v1/admin/main-servers">>(["main-servers"], "/v1/admin/main-servers", 30_000)
  const settings = file.data && withTracker(file.data.settings, servers.data?.machines).filter(isTelling)
  const length = useCount("setup", settings?.length, 8)
  return (
    <Panel
      title="Set during setup"
      info="Change it in /etc/paperboat/paperboat.env on the server’s machine, then run pbh apply."
    >
      {file.isError && !file.data ? (
        <ErrorBlock what="what was set during setup" error={file.error} retry={() => file.refetch()} />
      ) : (
        // In line with Facts above, or as wide as the longest name; on a phone the value goes under.
        <dl className="grid grid-cols-1 border-t border-divider text-sm sm:grid-cols-[minmax(11rem,max-content)_minmax(0,1fr)] sm:gap-x-4">
          {!settings &&
            Array.from({ length }, (_, n) => (
              <div
                key={n}
                className="grid min-h-11 content-center border-b border-divider py-1.5 sm:col-span-2 sm:grid-cols-subgrid sm:items-center"
              >
                <TextSkeleton className="w-36" />
                <TextSkeleton className="w-48" />
              </div>
            ))}
          {settings?.map((setting) => (
            <div
              key={setting.name}
              className="grid min-h-11 content-center border-b border-divider py-1.5 sm:col-span-2 sm:grid-cols-subgrid sm:items-center"
            >
              <dt className="min-w-0 text-muted-foreground">
                <HoverTip
                  label={`${plainName(setting.name)}, ${setting.name}`}
                  className="max-sm:max-w-full"
                  content={<span className="whitespace-nowrap max-sm:truncate">{plainName(setting.name)}</span>}
                >
                  <span className="flex flex-col">
                    <span className="font-mono">{setting.name}</span>
                    <span>{reason(setting.name)}</span>
                  </span>
                </HoverTip>
              </dt>
              <dd className="min-w-0">
                <OneLine>{setting.secret ? "Set" : setting.value}</OneLine>
              </dd>
            </div>
          ))}
        </dl>
      )}
    </Panel>
  )
}
