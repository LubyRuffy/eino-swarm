import {
  File as FileIcon,
  FileCode,
  FileImage,
  FileJson,
  FileText,
  Maximize2,
  MoreHorizontal,
  PanelLeft,
  Pin,
  X,
} from "lucide-react"
import { useEffect, useRef, type ReactNode } from "react"

import { FilePreviewPane } from "@/components/app/file-preview"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { fileKind, type FileKind } from "@/lib/file-tree"
import type { FileLocation } from "@/lib/types"
import { useT } from "@/lib/use-t"
import { cn } from "@/lib/utils"
import {
  activeWorkbenchTab,
  useWorkspaceWorkbench,
  type WorkbenchFileTab,
} from "@/store/workspace-workbench"

const kindClass: Record<FileKind, string> = {
  folder: "text-file-folder",
  code: "text-file-code",
  doc: "text-file-doc",
  config: "text-file-config",
  image: "text-file-image",
  file: "text-muted-foreground",
}

export type FileWorkbenchProps = {
  threadId?: string
  /** True when the viewport is wide enough to render inline preview tabs. */
  enabled: boolean
  canReveal: boolean
  onRevealFile: (path: string, location?: FileLocation) => void
  onCiteFile?: (path: string, location?: FileLocation) => void
  /** Persistent FilesTab instance so folder expansion, filter and keyboard
   *  focus survive entering and leaving preview mode. */
  tree: ReactNode
}

export function FileWorkbench({
  threadId,
  enabled,
  canReveal,
  onRevealFile,
  onCiteFile,
  tree,
}: FileWorkbenchProps) {
  const t = useT()
  const workbenchThreadId = useWorkspaceWorkbench((s) => s.threadId)
  const tabs = useWorkspaceWorkbench((s) => s.tabs)
  const activeTabId = useWorkspaceWorkbench((s) => s.activeTabId)
  const showTree = useWorkspaceWorkbench((s) => s.showTree)
  const expanded = useWorkspaceWorkbench((s) => s.expanded)
  const selectTab = useWorkspaceWorkbench((s) => s.selectTab)
  const pinTab = useWorkspaceWorkbench((s) => s.pinTab)
  const closeTab = useWorkspaceWorkbench((s) => s.closeTab)
  const closeOtherTabs = useWorkspaceWorkbench((s) => s.closeOtherTabs)
  const closeAll = useWorkspaceWorkbench((s) => s.closeAll)
  const toggleTree = useWorkspaceWorkbench((s) => s.toggleTree)
  const setExpanded = useWorkspaceWorkbench((s) => s.setExpanded)

  const threadTabs = threadId && workbenchThreadId === threadId ? tabs : []
  const activeTab = activeWorkbenchTab(
    { threadId: workbenchThreadId, tabs: threadTabs, activeTabId },
    threadId,
  )
  const hasWorkbench = enabled && Boolean(activeTab)

  return (
    <Tabs
      value={activeTab ? encodeURIComponent(activeTab.id) : ""}
      onValueChange={(value) => selectTab(decodeURIComponent(value))}
      data-testid={hasWorkbench ? "file-workbench" : undefined}
      className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden"
      onKeyDown={(e) => {
        if (!hasWorkbench || !activeTab) return
        if ((e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey && e.key.toLowerCase() === "w") {
          e.preventDefault()
          e.stopPropagation()
          closeTab(activeTab.id)
        }
      }}
    >
      {hasWorkbench && activeTab ? (
        <WorkbenchTabStrip
          tabs={threadTabs}
          activeTabId={activeTab.id}
          showTree={showTree}
          onToggleTree={toggleTree}
          onPinTab={pinTab}
          onCloseTab={closeTab}
          onCloseOtherTabs={closeOtherTabs}
          onCloseAll={closeAll}
        />
      ) : null}

      <div className="flex min-h-0 min-w-0 flex-1 overflow-hidden">
        <div
          data-testid={hasWorkbench && showTree ? "workbench-tree-pane" : undefined}
          className={cn(
            hasWorkbench
              ? showTree
                ? "flex min-h-0 w-[196px] shrink-0 flex-col overflow-hidden border-r border-border bg-card/50"
                : "hidden"
              : "flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden",
          )}
        >
          {tree}
        </div>

        {hasWorkbench && threadTabs.map((tab) => (
          <TabsContent
            key={tab.id}
            value={encodeURIComponent(tab.id)}
            data-testid={tab.id === activeTab?.id ? "file-workbench-pane" : undefined}
            className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-card"
          >
            {tab.id === activeTab?.id && (expanded ? (
              <div className="flex flex-1 flex-col items-center justify-center gap-3 px-6 text-center">
                <Maximize2 className="size-6 text-muted-foreground" aria-hidden />
                <p className="text-xs text-muted-foreground">{t("files.expandedHint")}</p>
                <Button
                  type="button"
                  size="sm"
                  variant="secondary"
                  onClick={() => setExpanded(false)}
                >
                  {t("files.returnToWorkbench")}
                </Button>
              </div>
            ) : (
              <FilePreviewPane
                threadId={tab.threadId}
                path={tab.path}
                location={tab.location}
                canReveal={canReveal}
                onReveal={(path) => onRevealFile(path, tab.location)}
                onExpand={() => setExpanded(true)}
                onCite={onCiteFile}
                onClose={() => closeTab(tab.id)}
                showPathBar
                testId="file-preview"
              />
            ))}
          </TabsContent>
        ))}
      </div>
    </Tabs>
  )
}

function WorkbenchTabStrip({
  tabs,
  activeTabId,
  showTree,
  onToggleTree,
  onPinTab,
  onCloseTab,
  onCloseOtherTabs,
  onCloseAll,
}: {
  tabs: readonly WorkbenchFileTab[]
  activeTabId: string
  showTree: boolean
  onToggleTree: () => void
  onPinTab: (id: string) => void
  onCloseTab: (id: string) => void
  onCloseOtherTabs: (id: string) => void
  onCloseAll: () => void
}) {
  const t = useT()
  const scrollerRef = useRef<HTMLDivElement>(null)
  const activeElRef = useRef<HTMLDivElement | null>(null)

  useEffect(() => {
    const el = activeElRef.current
    if (!el || typeof el.scrollIntoView !== "function") return
    try {
      el.scrollIntoView({ block: "nearest", inline: "nearest" })
    } catch {
      // jsdom or older engines may reject options.
    }
  }, [activeTabId, tabs.length])

  return (
    <div className="flex h-9 shrink-0 items-stretch border-b border-border bg-muted/25">
      <Button
        type="button"
        variant={showTree ? "secondary" : "ghost"}
        size="sm"
        data-testid="workbench-toggle-tree"
        aria-pressed={showTree}
        aria-label={t("files.toggleTree")}
        title={t("files.toggleTree")}
        className="h-auto shrink-0 gap-1 rounded-none border-r border-border px-2.5 text-xs shadow-none"
        onClick={onToggleTree}
      >
        <PanelLeft className="size-3.5" aria-hidden />
        <span>{t("files.treeButton")}</span>
      </Button>

      <TabsList
        ref={scrollerRef}
        aria-label={t("files.openTabs")}
        data-testid="workbench-tabs"
        className="thin-scrollbar flex h-full min-w-0 flex-1 items-stretch justify-start overflow-x-auto overflow-y-hidden rounded-none bg-transparent p-0 text-inherit"
        onWheel={(e) => {
          const el = scrollerRef.current
          if (!el || el.scrollWidth <= el.clientWidth) return
          if (Math.abs(e.deltaY) > Math.abs(e.deltaX)) {
            el.scrollLeft += e.deltaY
            e.preventDefault()
          }
        }}
      >
        {tabs.map((tab) => {
          const active = tab.id === activeTabId
          const name = fileBasename(tab.path)
          return (
            <div
              key={tab.id}
              ref={active ? activeElRef : undefined}
              role="presentation"
              data-testid="workbench-tab"
              data-path={tab.path}
              data-pinned={String(tab.pinned)}
              data-active={String(active)}
              className={cn(
                "group relative flex shrink-0 items-center border-r border-border/60 transition-colors",
                active
                  ? "bg-card text-foreground after:pointer-events-none after:absolute after:inset-x-0 after:bottom-0 after:border-b-2 after:border-primary after:content-['']"
                  : "text-muted-foreground hover:bg-accent/50 hover:text-foreground",
              )}
              onMouseDown={(e) => {
                if (e.button === 1) {
                  e.preventDefault()
                  onCloseTab(tab.id)
                }
              }}
            >
              <TabsTrigger
                value={encodeURIComponent(tab.id)}
                title={tab.path}
                className="flex h-full max-w-[168px] cursor-pointer justify-start rounded-none border-0 bg-transparent py-0 pl-2.5 pr-1 font-normal text-inherit focus-visible:ring-inset data-[state=active]:bg-transparent data-[state=active]:text-inherit data-[state=active]:shadow-none data-[state=active]:after:bg-transparent data-[state=inactive]:hover:text-inherit"
                onDoubleClick={() => onPinTab(tab.id)}
              >
                <TabGlyph path={tab.path} />
                <span className={cn("truncate", !tab.pinned && "italic")}>
                  {name}
                </span>
              </TabsTrigger>
              <div className="flex shrink-0 items-center gap-0.5 pr-1">
                {!tab.pinned ? (
                  <button
                    type="button"
                    data-testid="workbench-tab-pin"
                    aria-label={t("files.pinTab", { name })}
                    title={t("files.pinTab", { name })}
                    className={cn(
                      "flex size-5 cursor-pointer items-center justify-center rounded-sm text-muted-foreground transition-opacity hover:bg-accent hover:text-foreground focus-visible:opacity-100 focus-visible:outline-hidden focus-visible:ring-2 focus-visible:ring-ring",
                      active ? "opacity-80" : "opacity-0 group-hover:opacity-100",
                    )}
                    onClick={(e) => {
                      e.stopPropagation()
                      onPinTab(tab.id)
                    }}
                  >
                    <Pin className="size-3" aria-hidden />
                  </button>
                ) : null}
                <button
                  type="button"
                  data-testid="workbench-tab-close"
                  aria-label={t("files.closeTab", { name })}
                  title={t("files.closeTab", { name })}
                  className={cn(
                    "flex size-5 cursor-pointer items-center justify-center rounded-sm text-muted-foreground transition-opacity hover:bg-accent hover:text-foreground focus-visible:opacity-100 focus-visible:outline-hidden focus-visible:ring-2 focus-visible:ring-ring",
                    active ? "opacity-80" : "opacity-0 group-hover:opacity-100",
                  )}
                  onClick={(e) => {
                    e.stopPropagation()
                    onCloseTab(tab.id)
                  }}
                >
                  <X className="size-3" aria-hidden />
                </button>
              </div>
            </div>
          )
        })}
      </TabsList>

      {tabs.length > 1 ? (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              data-testid="workbench-tab-menu"
              aria-label={t("files.tabActions")}
              title={t("files.tabActions")}
              className="h-auto w-8 shrink-0 rounded-none border-l border-border shadow-none"
            >
              <MoreHorizontal className="size-3.5" aria-hidden />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuItem onSelect={() => onCloseOtherTabs(activeTabId)}>
              {t("files.closeOtherTabs")}
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={onCloseAll}>
              {t("files.closeAllTabs")}
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      ) : null}
    </div>
  )
}

function TabGlyph({ path }: { path: string }) {
  const kind = fileKind({ name: fileBasename(path), dir: false })
  const className = cn("size-3.5 shrink-0", kindClass[kind])
  if (kind === "code") return <FileCode className={className} aria-hidden />
  if (kind === "doc") return <FileText className={className} aria-hidden />
  if (kind === "config") return <FileJson className={className} aria-hidden />
  if (kind === "image") return <FileImage className={className} aria-hidden />
  return <FileIcon className={className} aria-hidden />
}

function fileBasename(path: string): string {
  const slash = path.lastIndexOf("/")
  return slash < 0 ? path : path.slice(slash + 1)
}
