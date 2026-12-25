"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useApiQuery } from "@/lib/api"
import {
  preferencesQuery,
  setTransferMode,
  transferModes,
  transferModesLive,
  type TransferMode,
} from "@/lib/transfer-mode"
import { Section } from "@/components/section"
import { ErrorMessage } from "@/components/error-reference"
import { Label } from "@/components/label"
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group"

/** Settings → File transfers: Automatic or Unlimited, for this account on every machine. */
export function TransferModeSection() {
  const queryClient = useQueryClient()
  const preferences = useApiQuery(preferencesQuery)
  const change = useMutation({
    mutationFn: setTransferMode,
    onSuccess: (next) => queryClient.setQueryData(preferencesQuery.queryKey, next),
  })
  if (!transferModesLive.preference) return null
  const current = (change.isPending ? change.variables : undefined) ?? preferences.data?.file_transfer_mode
  return (
    <Section title="File transfers">
      {/* While the preference loads, the same choices show with neither selected. */}
      <RadioGroup
        aria-label="File transfers"
        className="flex flex-col gap-2 py-3 text-sm"
        value={current ?? null}
        onValueChange={(mode) => mode && change.mutate(mode)}
        disabled={change.isPending || preferences.isPending}
      >
        {(Object.keys(transferModes) as TransferMode[]).map((mode) => (
          <Label key={mode} className="flex cursor-pointer items-start gap-3">
            <RadioGroupItem value={mode} className="mt-0.5" />
            <span className="flex flex-col">
              <span className="font-medium">{transferModes[mode].label}</span>
              <span className="text-muted-foreground">{transferModes[mode].detail}</span>
            </span>
          </Label>
        ))}
        {change.isError && (
          <p className="text-destructive">
            <ErrorMessage error={change.error} />
          </p>
        )}
      </RadioGroup>
    </Section>
  )
}
