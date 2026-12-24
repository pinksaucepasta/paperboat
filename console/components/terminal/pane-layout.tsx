"use client"

import { Fragment, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react"
import { cn } from "@/lib/utils"
import { equalPair, paneIds, type Split, type Tree } from "@/lib/terminal/panes"
import type { Tab } from "@/components/terminal/pane-state"
import { ResizableHandle, ResizablePanel, ResizablePanelGroup, useGroupRef } from "@/components/resizable"

/**
 * The places a tab's panes are drawn in. Each pane's terminal lives in an element of its own, which a place here takes
 * in; so splitting, closing, resizing and showing one pane big move that element and never mount a terminal again.
 */

type Places = {
  element: (pane: string) => HTMLElement | undefined
  disabled: boolean
  onSizes: (path: number[], sizes: number[]) => void
}

const narrowQuery = "(max-width: 639px)"
const subscribe = (onChange: () => void) => {
  const media = window.matchMedia(narrowQuery)
  media.addEventListener("change", onChange)
  return () => media.removeEventListener("change", onChange)
}
/** A phone's width: no panes there. A tab that has several shows the one in use; the others keep running. */
export const useNarrow = () =>
  useSyncExternalStore(
    subscribe,
    () => window.matchMedia(narrowQuery).matches,
    () => false,
  )

export function PaneArea({
  tab,
  shown,
  narrow,
  element,
  onSizes,
  onDividerReleased,
}: {
  tab: Tab
  /** False under a tab that is not shown: its dividers must not answer the pointer. */
  shown: boolean
  narrow: boolean
  element: Places["element"]
  onSizes: Places["onSizes"]
  /** The pointer let go of a divider, which took the keyboard to be dragged and then drops it. */
  onDividerReleased: () => void
}) {
  // On a narrow screen every pane has the whole room, so none is told a size nobody sees it at.
  if (narrow)
    return paneIds(tab.tree).map((pane) => (
      <Place
        key={pane}
        element={element(pane)}
        className={cn("absolute inset-0", pane !== tab.pane && "invisible")}
        inert={pane !== tab.pane}
      />
    ))
  const zoomed = !!tab.zoomed
  return (
    <>
      {/* The others keep their places, and so their sizes, while one is shown big. */}
      <div
        className={cn("absolute inset-0", zoomed && "invisible")}
        inert={zoomed}
        onPointerUp={(event) =>
          (event.target as Element).matches('[data-slot="resizable-handle"]') && onDividerReleased()
        }
      >
        <Branch
          // A change of shape builds the splits anew from the tree's sizes.
          key={shape(tab.tree)}
          node={tab.tree}
          path={[]}
          element={(pane) => (zoomed && pane === tab.pane ? undefined : element(pane))}
          disabled={!shown || zoomed}
          onSizes={onSizes}
        />
      </div>
      {zoomed && <Place element={element(tab.pane)} className="absolute inset-0" />}
    </>
  )
}

const shape = (tree: Tree): string =>
  "pane" in tree ? tree.pane : `${tree.direction}(${tree.children.map(shape).join(" ")})`

function Branch({ node, path, ...places }: { node: Tree; path: number[] } & Places) {
  if ("pane" in node) return <Place element={places.element(node.pane)} className="relative size-full" />
  return <Splits node={node} path={path} {...places} />
}

const layoutOf = (sizes: number[]) => Object.fromEntries(sizes.map((size, index) => [String(index), size]))

function Splits({ node, path, ...places }: { node: Split; path: number[] } & Places) {
  const group = useGroupRef()
  const [initial] = useState(() => layoutOf(node.sizes))
  const even = (index: number) => {
    const sizes = equalPair(node.sizes, index)
    group.current?.setLayout(layoutOf(sizes))
    places.onSizes(path, sizes)
  }
  return (
    <ResizablePanelGroup
      groupRef={group}
      orientation={node.direction === "row" ? "horizontal" : "vertical"}
      defaultLayout={initial}
      disabled={places.disabled}
      onLayoutChanged={(layout, { isUserInteraction }) =>
        isUserInteraction && places.onSizes(path, Object.values(layout))
      }
    >
      {node.children.map((child, index) => (
        <Fragment key={index}>
          {/* Above the panes beside it, which would otherwise cover half of where it is pressed. */}
          {index > 0 && (
            <ResizableHandle
              aria-label="Resize panes"
              className="z-10"
              disableDoubleClick
              onDoubleClick={() => even(index - 1)}
            />
          )}
          <ResizablePanel id={String(index)} minSize={48}>
            <Branch node={child} path={[...path, index]} {...places} />
          </ResizablePanel>
        </Fragment>
      ))}
    </ResizablePanelGroup>
  )
}

function Place({ element, className, inert }: { element?: HTMLElement; className: string; inert?: boolean }) {
  const ref = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    if (!element || element.parentNode === ref.current) return
    ref.current!.appendChild(element)
    // An element that moved starts scrolled to the top; a terminal belongs at its end.
    const terminal = element.querySelector(".terminal-host")
    if (terminal) terminal.scrollTop = terminal.scrollHeight
  })
  return <div ref={ref} className={className} inert={inert} />
}
