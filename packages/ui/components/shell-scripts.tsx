"use client"

import { fillKey } from "@/lib/last-count"
import { useHydrated } from "@/lib/use-hydrated"
import { useShellHtml } from "@/lib/use-shell-state"

/** An inline script that runs `then` with `n`, the count kept under `key` (null when there is none), `s`, its own element, and `k`, `fillKey`. */
export const withCount = (key: string, then: string) =>
  `try{(function(s,k){var n=localStorage.getItem("pb-rows:"+k(${JSON.stringify(key)}));${then}})(document.currentScript,${fillKey})}catch(e){}`

/**
 * Inside a `<tbody>` of server-made HTML, after its placeholder rows: draws as many as the list had last time
 * (`useLastCount`; `list` is that hook's key), before anything is painted. A second line in `data-line` stays on the rows
 * that had one: that attribute is the key of a bit per row, for 30 rows. The static shell is never hydrated, so its rows
 * are removed or copied (a group drawn without rows copies its table's first one). A page's own HTML is hydrated, so
 * there rows can only be hidden.
 */
export function ShellRowCount({ list }: { list: string }) {
  const shell = useShellHtml()
  if (useHydrated()) return null
  const drop = shell ? "l.remove()" : "l.hidden=true"
  const script = withCount(
    list,
    `var b=s.parentNode,r=b.rows,f=r[0]||b.parentNode.querySelector("tbody tr");` +
      (shell
        ? `if(n!==null){n=Math.min(n,50);while(r.length>n)r[r.length-1].remove();while(f&&r.length<n)b.insertBefore(f.cloneNode(true),s)}`
        : // shortcut: a list longer than its default grows when the page is hydrated, not before
          `if(n!==null)[].forEach.call(r,function(w,i){w.hidden=i>=n});`) +
      `[].forEach.call(r,function(w,i){w.querySelectorAll("[data-line]").forEach(function(l){` +
      `var m=localStorage.getItem("pb-rows:"+k(l.dataset.line));if(m!==null&&(i>29||!(m>>i&1)))${drop}})})`,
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
