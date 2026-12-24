"use client"

import { PaletteIcon } from "@phosphor-icons/react"
import { automaticTheme, resolveTerminalTheme, terminalThemes, type TerminalTheme } from "@/lib/terminal/themes"
import { useTerminalTheme } from "@/lib/terminal/use-terminal-theme"
import { errorToast } from "@/components/error-reference"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

/** A theme's look in miniature: its background with red, green, yellow and blue on it. */
export function TerminalThemeSwatch({ theme }: { theme: TerminalTheme }) {
  return (
    <span
      className="flex h-4 w-7 shrink-0 items-center justify-center gap-px rounded-[3px] ring-1 ring-foreground/10"
      style={{ background: theme.background }}
      aria-hidden
    >
      {[1, 2, 3, 4].map((index) => (
        <span key={index} className="size-1 rounded-full" style={{ background: theme.ansi[index] }} />
      ))}
    </span>
  )
}

/** Automatic, then the dark and the light themes, as the radio items of a theme menu. */
export function TerminalThemeItems({ value, appearance, onChange }: { value: string; appearance: "dark" | "light"; onChange: (id: string) => void }) {
  const automatic = resolveTerminalTheme(null, appearance)
  return (
    // A theme this console does not have shows as Automatic, so Automatic is the one marked.
    <DropdownMenuRadioGroup value={terminalThemes.some(({ id }) => id === value) ? value : automaticTheme} onValueChange={onChange}>
      <DropdownMenuRadioItem value={automaticTheme} className="gap-2.5">
        <TerminalThemeSwatch theme={automatic} />
        Automatic
      </DropdownMenuRadioItem>
      {(["dark", "light"] as const).map((group) => (
        <DropdownMenuGroup key={group}>
          <DropdownMenuSeparator />
          <DropdownMenuLabel>{group === "dark" ? "Dark" : "Light"}</DropdownMenuLabel>
          {terminalThemes
            .filter((theme) => theme.appearance === group)
            .map((theme) => (
              <DropdownMenuRadioItem key={theme.id} value={theme.id} className="gap-2.5">
                <TerminalThemeSwatch theme={theme} />
                {theme.name}
              </DropdownMenuRadioItem>
            ))}
        </DropdownMenuGroup>
      ))}
    </DropdownMenuRadioGroup>
  )
}

/** What a theme menu holds. A pick is for this browser; "Use everywhere" makes it the account's default. */
export function TerminalThemeChoices() {
  const { appearance, choice, account, signedIn, choose, save } = useTerminalTheme()
  // The account's default is this browser's theme from then on, so a later change of it shows here too.
  const useEverywhere = () => {
    if (choice === null) return
    // The promise, not mutate's own callbacks: the menu closes with the click, and those end with it.
    save.mutateAsync(choice).then(
      () => choose(null),
      (error) => errorToast("The theme could not be saved", error),
    )
  }
  return (
    <>
      <div className="min-h-0 overflow-y-auto">
        <TerminalThemeItems value={choice ?? account} appearance={appearance} onChange={choose} />
      </div>
      {/* Always there and below the list, so a pick moves nothing under the pointer. */}
      {signedIn && (
        <DropdownMenuGroup>
          <DropdownMenuSeparator />
          <DropdownMenuLabel>{choice === null ? "Account default" : "This browser only"}</DropdownMenuLabel>
          <DropdownMenuItem disabled={choice === null || save.isPending} onClick={useEverywhere}>
            Use everywhere
          </DropdownMenuItem>
          <DropdownMenuItem disabled={choice === null} onClick={() => choose(null)}>
            Use account default
          </DropdownMenuItem>
        </DropdownMenuGroup>
      )}
    </>
  )
}

/** The menu's own height is bounded, so its list scrolls and the choices under it stay in view. */
export const themeMenuClass = "flex max-h-[min(32rem,var(--available-height))] w-60 flex-col overflow-hidden"

/** A terminal's theme menu, behind its button. */
export function TerminalThemeMenu({ size = "icon-sm" }: { size?: "icon-sm" | "icon" }) {
  return (
    <DropdownMenu>
      <Tooltip>
        <TooltipTrigger
          render={
            <DropdownMenuTrigger
              render={
                <Button
                  size={size}
                  variant="ghost"
                  aria-label="Theme"
                  className="text-muted-foreground hover:text-foreground"
                />
              }
            />
          }
        >
          <PaletteIcon />
        </TooltipTrigger>
        <TooltipContent side="bottom">Theme</TooltipContent>
      </Tooltip>
      <DropdownMenuContent align="end" className={themeMenuClass}>
        <TerminalThemeChoices />
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
