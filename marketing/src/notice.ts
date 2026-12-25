/**
 * The visitor's analytics choice, as PostHog documents it ("cookieless on reject"): until a visitor accepts,
 * analytics is cookieless (nothing stored on or read from the device, ePrivacy art. 5(3)); after Accept it keeps
 * a visitor id in the browser (analytics.ts). Reject is as easy as Accept, and the footer's "Privacy choices"
 * reopens the banner so a choice can be changed (GDPR Art. 7(3)). The choice is kept with a version and date.
 * Do Not Track and Global Privacy Control mean nothing is sent, nothing is stored and no banner is shown.
 * Kept free of DOM and framework code so it can be tested and reused.
 */
const KEY = "pb-consent"
/** Raise when what Accept means changes, so everyone is asked again. */
const VERSION = 1

export type Choice = "accepted" | "rejected"

/** This page's choice, for when storage is blocked. */
let pageChoice: Choice | null = null

/** The browser asks sites not to track (Do Not Track or Global Privacy Control). */
export function browserRefuses(nav: Navigator & { globalPrivacyControl?: boolean } = navigator): boolean {
  return nav.doNotTrack === "1" || nav.globalPrivacyControl === true
}

/** The stored choice, or null when the visitor has not chosen (or chose under an older version). */
export function choice(storage: Storage = localStorage): Choice | null {
  try {
    const stored = JSON.parse(storage.getItem(KEY) ?? "null") as { v?: number; choice?: string } | null
    return stored?.v === VERSION && (stored.choice === "accepted" || stored.choice === "rejected")
      ? stored.choice
      : pageChoice
  } catch {
    return pageChoice // Storage blocked or unreadable.
  }
}

/** Keeps the choice; rejecting also deletes the analytics ids an earlier Accept left. */
export function choose(value: Choice, storage: Storage = localStorage): void {
  pageChoice = value
  try {
    storage.setItem(KEY, JSON.stringify({ v: VERSION, choice: value, at: new Date().toISOString() }))
    if (value === "rejected") {
      storage.removeItem("pb-visitor")
      storage.removeItem("pb-session")
    }
  } catch {
    // Storage blocked: the choice lasts for this page (pageChoice).
  }
}
