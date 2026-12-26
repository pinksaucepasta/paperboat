"use client"

import { CaretDownIcon } from "@phosphor-icons/react"
import { resolveTerminalTheme, terminalThemes } from "@/lib/terminal/themes"
import { useTerminalTheme } from "@/lib/terminal/use-terminal-theme"
import { ErrorMessage } from "@/components/error-reference"
import { Section, SettingRow } from "@/components/section"
import { TerminalThemeItems, TerminalThemeSwatch } from "@/components/terminal/terminal-theme-menu"
import { Button } from "@/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from "@/components/dropdown-menu"
import { TextButton } from "@/components/text-button"

const nameOf = (id: string) => terminalThemes.find((theme) => theme.id === id)?.name ?? "Automatic"

/** Account: the terminal theme of every browser and phone that has none of its own. */
export function TerminalThemeSection() {
  const { appearance, choice, account, signedIn, choose, save } = useTerminalTheme()
  const current = save.isPending ? save.variables : account
  return (
    <Section title="Terminal">
      <SettingRow
        label="Theme"
        htmlFor="terminal-theme"
        stack
        description={
          choice === null ? (
            "For all your terminals. A theme picked in a terminal stays in that browser or the Paperboat app."
          ) : (
            <>
              This browser uses {nameOf(choice)}.{" "}
              <TextButton
                className="underline underline-offset-2 hover:text-foreground hover:underline"
                onClick={() => choose(null)}
              >
                Use account default
              </TextButton>
            </>
          )
        }
      >
        <DropdownMenu>
          <DropdownMenuTrigger
            render={
              <Button
                id="terminal-theme"
                variant="outline"
                disabled={!signedIn || save.isPending}
                className="w-full justify-start gap-2.5 sm:w-48"
              />
            }
          >
            <TerminalThemeSwatch theme={resolveTerminalTheme(current, appearance)} />
            {nameOf(current)}
            <CaretDownIcon className="ml-auto" />
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="max-h-[min(32rem,var(--available-height))] w-60">
            <TerminalThemeItems value={current} appearance={appearance} onChange={(id) => save.mutate(id)} />
          </DropdownMenuContent>
        </DropdownMenu>
      </SettingRow>
      {save.isError && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={save.error} />
        </p>
      )}
    </Section>
  )
}
