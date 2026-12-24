"use client"

import { OneLine } from "@/components/one-line"
import { ErrorBlock } from "@/components/error-block"
import { Facts, Panel } from "@/components/page"
import { Skeleton } from "@/components/ui/skeleton"
import { useApiQuery, type Data } from "@/lib/api"

/** The server machine's settings file (mail, storage, database, backups…), read only and without its secrets. */
export function SettingsFile() {
  const file = useApiQuery<Data<"/v1/admin/settings/file">>(["settings-file"], "/v1/admin/settings/file")
  return (
    <Panel title="Settings file" info="Change it in /etc/paperboat/paperboat.env on the server's machine, then run pbh apply.">
      {file.isError && !file.data ? (
        <ErrorBlock what="the settings file" error={file.error} retry={() => file.refetch()} />
      ) : !file.data ? (
        <Skeleton className="h-40 w-full" />
      ) : (
        <Facts
          single
          rows={file.data.settings.map((setting) => [
            setting.name,
            <OneLine key={setting.name} className="font-mono text-code">
              {setting.secret ? "Secret" : setting.value || "Not set"}
            </OneLine>,
          ])}
        />
      )}
    </Panel>
  )
}
