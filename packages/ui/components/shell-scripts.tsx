"use client"

import { useShellHtml } from "@/lib/use-shell-state"

/**
 * Inside the static shell's `<tbody>`, after its placeholder rows: draws as many as the list had last time
 * (`useLastCount`), before anything is painted; a group drawn without rows copies its table's first one. In `list`, that hook's key, the script fills in `{workspace}`,
 * `{machine}`, `{q}`, `{page}` and `{path}` (last-count.ts), which the prerendered shell doesn't know.
 */
export function ShellRowCount({ list }: { list: string }) {
  if (!useShellHtml()) return null
  const script =
    `try{var p=new URLSearchParams(location.search),v={path:(document.cookie.match(/(?:^|; )pb-workspace=([a-z0-9-]+)/)||[,""])[1]+location.pathname,workspace:(document.cookie.match(/(?:^|; )pb-workspace=([a-z0-9-]+)/)||[,"personal"])[1],machine:p.get("machine")||(location.pathname.match(/^\\/machines\\/([^/]+)/)||[])[1]||"",q:p.get("q")||"",page:p.get("page")||1};` +
    `var n=localStorage.getItem(${JSON.stringify(`pb-rows:${list}`)}.replace(/\\{(\\w+)\\}/g,function(_,k){return v[k]}));` +
    `var s=document.currentScript,b=s.parentNode,r=b.rows;if(n!==null){n=Math.min(n,50);` +
    `var f=r[0]||b.parentNode.querySelector("tbody tr");while(r.length>n)r[r.length-1].remove();while(f&&r.length<n)b.insertBefore(f.cloneNode(true),s)}}catch(e){}`
  return <script dangerouslySetInnerHTML={{ __html: script }} />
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
