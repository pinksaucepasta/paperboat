import { Button } from "@/components/button"

/**
 * First in `<head>`: a script of the app that did not arrive leaves the page waiting for it for good, invisible (ServerData),
 * and React, which would say so, is not there. Once the page is known to wait, `StartError` shows instead.
 */
export const WatchStart = () => (
  <script
    dangerouslySetInnerHTML={{
      __html:
        `addEventListener("error",function(e){if(e.target.tagName!=="SCRIPT"||!/\\/_next\\/static\\//.test(e.target.src))return;` +
        `function show(){var n=document.querySelector("[data-start-error]");if(n&&document.querySelector("[data-waiting],[data-undrawn]")){n.role="alert";n.hidden=false}}` +
        `if(document.readyState==="loading")addEventListener("DOMContentLoaded",show);else show()},true)`,
    }}
  />
)

/** Hidden in every page's HTML. Try again is a link to this page: a button does nothing without the app's scripts. */
export const StartError = () => (
  <div
    hidden
    suppressHydrationWarning
    data-start-error
    className="fixed inset-0 z-50 flex flex-col items-center justify-center gap-3 bg-background px-4 text-center"
  >
    <h1 className="text-lg font-medium">This page couldn’t load</h1>
    <p className="max-w-md text-sm text-muted-foreground">Check your connection and try again.</p>
    <Button variant="outline" nativeButton={false} render={<a href="" />}>
      Try again
    </Button>
  </div>
)
