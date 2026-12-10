import { useCallback, useEffect, useRef, useState, type ReactNode } from "react"

import { FilePreviewDialog } from "@/components/app/file-preview"
import {
  WorkspaceFileOpenProvider,
  type OpenWorkspaceFile,
  type OpenWorkspaceFileOptions,
} from "@/components/app/workspace-file-open"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { api } from "@/lib/api"
import {
  isWorkbenchViewport,
  WORKBENCH_VIEWPORT_QUERY,
} from "@/lib/panel-width"
import type { FileLocation } from "@/lib/types"
import { useMediaQuery } from "@/lib/use-media-query"
import { useT } from "@/lib/use-t"
import { chooseWorkspaceFile } from "@/lib/workspace-file-ref"
import { useApp } from "@/store/app"
import {
  activeWorkbenchTab,
  useWorkspaceWorkbench,
} from "@/store/workspace-workbench"

type Preview = {
  threadId: string
  path: string
  location?: FileLocation
  pin?: boolean
  choices?: string[]
}

function taskPreviewLocation(): FileLocation | undefined {
  const { fileScope, fileView } = useApp.getState()
  if (fileScope === "task" && fileView?.root) return { scope: "task", root: fileView.root }
  return undefined
}

/** One preview entry point for the file tree and for paths named in the conversation.
 *  When `workbench` is enabled on wide viewports (>= 768px), files open inside the
 *  non-blocking right-panel workbench; narrow viewports and full-screen expansion
 *  render the existing WidePreviewDialog modal. */
export function WorkspaceFilePreview({
  workbench = false,
  onOpenWorkbench,
  onCiteFile,
  children,
}: {
  workbench?: boolean
  onOpenWorkbench?: () => void
  onCiteFile?: (path: string, location?: FileLocation) => void
  children: ReactNode
}) {
  const threadId = useApp((s) => s.activeId)
  const canReveal = useApp((s) => Boolean(s.meta?.capabilities?.reveal))
  const wideEnough = useMediaQuery(
    WORKBENCH_VIEWPORT_QUERY,
    () => (typeof window === "undefined" ? true : isWorkbenchViewport(window.innerWidth)),
  )
  const workbenchThreadId = useWorkspaceWorkbench((s) => s.threadId)
  const workbenchTabs = useWorkspaceWorkbench((s) => s.tabs)
  const workbenchActiveTabId = useWorkspaceWorkbench((s) => s.activeTabId)
  const workbenchExpanded = useWorkspaceWorkbench((s) => s.expanded)

  const [preview, setPreview] = useState<Preview>()
  const returnFocus = useRef<HTMLElement | null>(null)
  const keepReturnFocus = useRef(false)
  const ticket = useRef(0)
  const openWorkbenchRef = useRef(onOpenWorkbench)
  openWorkbenchRef.current = onOpenWorkbench
  const wideEnoughRef = useRef(wideEnough)
  wideEnoughRef.current = wideEnough

  useEffect(() => {
    ticket.current += 1
    setPreview(undefined)
    if (workbench) useWorkspaceWorkbench.getState().syncThread(threadId)
  }, [threadId, workbench])

  // Restore focus to the opener (e.g. file-tree) once closing the last workbench
  // tab commits the render that makes the tree visible again.
  const prevWorkbench = useRef({ threadId, count: 0 })
  const currentTabCount = workbench && threadId && workbenchThreadId === threadId ? workbenchTabs.length : 0
  useEffect(() => {
    const prev = prevWorkbench.current
    prevWorkbench.current = { threadId, count: currentTabCount }
    if (!workbench) return
    if (prev.threadId === threadId && prev.count > 0 && currentTabCount === 0) {
      const target = returnFocus.current
      returnFocus.current = null
      if (target?.isConnected) target.focus()
    }
  }, [workbench, threadId, currentTabCount])

  const commitOpen = useCallback(
    (id: string, resolved: string, location?: FileLocation, pin?: boolean, keepTree?: boolean) => {
      if (workbench) {
        useWorkspaceWorkbench.getState().openFile(id, resolved, { location, pin, keepTree })
        if (wideEnoughRef.current) openWorkbenchRef.current?.()
        return
      }
      setPreview({ threadId: id, path: resolved, location })
    },
    [workbench],
  )

  const open = useCallback<OpenWorkspaceFile>(async (path, options) => {
    const id = useApp.getState().activeId
    if (!id || !path) return
    const mine = ++ticket.current
    keepReturnFocus.current = false
    if (options?.returnFocus) returnFocus.current = options.returnFocus
    else if (!workbench) returnFocus.current = null
    const location = previewLocation(options)
    let resolved = path
    if (!options?.listed && !useApp.getState().files.some((file) => !file.dir && file.path === path)) {
      try {
        const found = await api.searchFiles(id, path, location)
        if (mine !== ticket.current || useApp.getState().activeId !== id) return
        const match = chooseWorkspaceFile(path, found.files)
        if (match.status === "many") {
          setPreview({ threadId: id, path, location, pin: options?.pin, choices: match.paths })
          return
        }
        resolved = match.path
      } catch {
        if (mine !== ticket.current || useApp.getState().activeId !== id) return
      }
    }
    if (mine !== ticket.current || useApp.getState().activeId !== id) return
    commitOpen(id, resolved, location, options?.pin, Boolean(options?.listed))
  }, [workbench, commitOpen])

  const shown = preview && preview.threadId === threadId ? preview : undefined
  const activeTab = workbench
    ? activeWorkbenchTab(
        { threadId: workbenchThreadId, tabs: workbenchTabs, activeTabId: workbenchActiveTabId },
        threadId,
      )
    : undefined
  const showWorkbenchModal = Boolean(workbench && activeTab && (workbenchExpanded || !wideEnough))

  const restoreFocus = () => {
    const target = returnFocus.current
    returnFocus.current = null
    if (target?.isConnected) target.focus()
  }

  return (
    <WorkspaceFileOpenProvider open={threadId ? open : null}>
      {children}
      {shown?.choices ? (
        <WorkspaceFileChoices
          name={shown.path}
          paths={shown.choices}
          onChoose={(path) => {
            keepReturnFocus.current = true
            setPreview(undefined)
            commitOpen(shown.threadId, path, shown.location, shown.pin)
          }}
          onClose={() => setPreview(undefined)}
          onReturnFocus={() => {
            if (keepReturnFocus.current) {
              keepReturnFocus.current = false
              return
            }
            restoreFocus()
          }}
        />
      ) : null}
      {!workbench && shown && !shown.choices ? (
        <FilePreviewDialog
          key={`${shown.threadId}/${shown.path}`}
          threadId={shown.threadId}
          path={shown.path}
          location={shown.location}
          canReveal={canReveal}
          onReveal={(path) => {
            void api.reveal(shown.threadId, path, shown.location).catch(() => undefined)
          }}
          onCite={onCiteFile}
          onClose={() => setPreview(undefined)}
          onReturnFocus={restoreFocus}
        />
      ) : null}
      {showWorkbenchModal && activeTab ? (
        <FilePreviewDialog
          key={activeTab.id}
          threadId={activeTab.threadId}
          path={activeTab.path}
          location={activeTab.location}
          canReveal={canReveal}
          onReveal={(path) => {
            void api.reveal(activeTab.threadId, path, activeTab.location).catch(() => undefined)
          }}
          onCite={onCiteFile}
          onClose={() => {
            const store = useWorkspaceWorkbench.getState()
            if (store.expanded) {
              store.setExpanded(false)
            } else {
              store.closeTab(activeTab.id)
            }
          }}
          onReturnFocus={() => {
            const store = useWorkspaceWorkbench.getState()
            if (store.tabs.length === 0) restoreFocus()
          }}
        />
      ) : null}
    </WorkspaceFileOpenProvider>
  )
}

function previewLocation(options: OpenWorkspaceFileOptions | undefined): FileLocation | undefined {
  if (options?.listed) return options.location
  return taskPreviewLocation()
}

function WorkspaceFileChoices({ name, paths, onChoose, onClose, onReturnFocus }: {
  name: string
  paths: readonly string[]
  onChoose: (path: string) => void
  onClose: () => void
  onReturnFocus: () => void
}) {
  const t = useT()
  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose() }}>
      <DialogContent
        data-testid="workspace-file-choices"
        className="flex max-h-[70dvh] w-[calc(100%-2rem)] max-w-lg flex-col gap-0 overflow-hidden p-0"
        onCloseAutoFocus={(event) => { event.preventDefault(); onReturnFocus() }}
      >
        <header className="border-b px-5 py-4 pr-12">
          <DialogTitle className="break-all leading-5">{name}</DialogTitle>
          <DialogDescription className="mt-1">{t("files.chooseMatch")}</DialogDescription>
        </header>
        <ul className="thin-scrollbar min-h-0 flex-1 overflow-auto p-2">
          {paths.map((path) => (
            <li key={path}>
              <Button
                variant="ghost"
                className="h-auto w-full justify-start whitespace-normal break-all px-3 py-2 text-left"
                aria-label={t("files.openPreview", { path })}
                onClick={() => onChoose(path)}
              >
                {path}
              </Button>
            </li>
          ))}
        </ul>
      </DialogContent>
    </Dialog>
  )
}
