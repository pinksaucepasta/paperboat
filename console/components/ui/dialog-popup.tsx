"use client"

import * as React from "react"
import { Dialog as DialogPrimitive } from "@base-ui/react/dialog"

/**
 * The popup of every dialog and sheet; closing it puts the focus back where it was. Base UI notes that place after
 * React has already focused an `autoFocus` field, so it would remember the field, which goes away with the dialog.
 */
export function DialogPopup(props: Omit<DialogPrimitive.Popup.Props, "ref">) {
  const popup = React.useRef<HTMLDivElement>(null)
  // Rendered when the dialog opens, before anything in it can take the focus.
  const [opener] = React.useState(() => document.activeElement)
  return (
    <DialogPrimitive.Popup
      ref={popup}
      finalFocus={() => {
        const focused = document.activeElement
        // Something else took the focus while the dialog closed, such as the next dialog.
        if (focused && focused !== document.body && popup.current && !popup.current.contains(focused)) return false
        // `true`: Base UI's choice, for an opener that is gone, such as a menu's item.
        return opener instanceof HTMLElement && opener !== document.body && opener.isConnected ? opener : true
      }}
      {...props}
    />
  )
}
