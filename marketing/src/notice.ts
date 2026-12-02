/**
 * The analytics notice. Analytics is cookieless (analytics.ts): nothing is stored on or read from the visitor's
 * device for it, so no consent is needed (ePrivacy Directive art. 5(3)), and the notice only informs. The one
 * thing kept in the browser is that the notice was dismissed, which is strictly necessary for not showing it on
 * every page. Do Not Track and Global Privacy Control mean nothing is sent and no notice is shown.
 * Kept free of DOM and framework code so the console can use it, and so a real choice (Accept/Reject, stored with
 * a version and date) can be added here when tracking that needs consent arrives.
 */
const KEY = "pb-notice"
/** Raise when the notice says something new, so everyone sees it again. */
const VERSION = "1"

/** The browser asks sites not to track (Do Not Track or Global Privacy Control). */
export function browserRefuses(nav: Navigator & { globalPrivacyControl?: boolean } = navigator): boolean {
  return nav.doNotTrack === "1" || nav.globalPrivacyControl === true
}

export function noticeDismissed(storage: Storage = localStorage): boolean {
  try {
    return storage.getItem(KEY) === VERSION
  } catch {
    return false // Storage blocked: show it, dismissal lasts for this page.
  }
}

export function dismissNotice(storage: Storage = localStorage): void {
  try {
    storage.setItem(KEY, VERSION)
  } catch {
    // Storage blocked: nothing to remember it with.
  }
}
