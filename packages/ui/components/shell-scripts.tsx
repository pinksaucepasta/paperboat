"use client"

import { fillKey } from "@/lib/last-count"
import { useShellHtml } from "@/lib/use-shell-state"

/** An inline script that calls `then(n, s)` with the count kept under `key` (null when there is none) and its own element. */
export const withCount = (key: string, then: string) =>
  `try{(function(n,s){${then}})(localStorage.getItem("pb-rows:"+(${fillKey})(${JSON.stringify(key)})),document.currentScript)}catch(e){}`

/**
 * Inside the static shell's `<tbody>`, after its placeholder rows: draws as many as the list had last time
 * (`useLastCount`; `list` is that hook's key), before anything is painted. A group drawn without rows copies its table's
 * first one.
 */
export function ShellRowCount({ list }: { list: string }) {
  if (!useShellHtml()) return null
  const script = withCount(
    list,
    `if(n===null)return;var b=s.parentNode,r=b.rows,f=r[0]||b.parentNode.querySelector("tbody tr");n=Math.min(n,50);` +
      `while(r.length>n)r[r.length-1].remove();while(f&&r.length<n)b.insertBefore(f.cloneNode(true),s)`,
  )
  // A function's source differs between the server's build and the browser's.
  return <script suppressHydrationWarning dangerouslySetInnerHTML={{ __html: script }} />
}

/**
 * After the shell's forms of a tabbed list (siblings with `data-tab`, all but the first hidden): keeps the one `?tab=`
 * names, or the first, before anything is painted.
 */
export function ShellTab() {
  if (!useShellHtml()) return null
  const script =
    `try{var s=document.currentScript,f=[].filter.call(s.parentNode.children,function(e){return e.dataset.tab});` +
    `var t=new URLSearchParams(location.search).get("tab"),k=f.find(function(e){return e.dataset.tab===t})||f[0];` +
    `f.forEach(function(e){if(e!==k)e.remove()});k.hidden=false}catch(e){}`
  return <script dangerouslySetInnerHTML={{ __html: script }} />
}
