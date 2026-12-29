"use client"

import { OneLine } from "@/components/one-line"
import { ErrorBlock } from "@/components/error-block"
import { Panel } from "@/components/page"
import { Skeleton } from "@/components/ui/skeleton"
import { useApiQuery, type Data } from "@/lib/api"

/** The server machine's settings file (mail, storage, database, backups…), read only and without its secrets. */
export function SettingsFile() {
  const file = useApiQuery<Data<"/v1/admin/settings/file">>(["settings-file"], "/v1/admin/settings/file")
  return (
    <Panel
      title="Settings file"
      info="Change it in /etc/paperboat/paperboat.env on the server’s machine, then run pbh apply."
    >
      {file.isError && !file.data ? (
        <ErrorBlock what="the settings file" error={file.error} retry={() => file.refetch()} />
      ) : !file.data ? (
        <Skeleton className="h-40 w-full" />
      ) : (
        // The names are long variable names: their column is as wide as the longest; on a phone the value goes under.
        <dl className="grid border-t border-divider text-sm sm:grid-cols-[max-content_minmax(0,1fr)] sm:gap-x-6">
          {file.data.settings.map((setting) => (
            <div
              key={setting.name}
              className="grid min-h-11 content-center border-b border-divider py-1.5 sm:col-span-2 sm:grid-cols-subgrid sm:items-center"
            >
              <dt className="truncate font-mono text-code text-muted-foreground">{setting.name}</dt>
              <dd className="min-w-0">
                <OneLine className="font-mono text-code">
                  {setting.secret ? "Secret" : setting.value || "Not set"}
                </OneLine>
              </dd>
            </div>
          ))}
        </dl>
      )}
    </Panel>
  )
}
