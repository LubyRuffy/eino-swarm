import { create } from "zustand"

import type { FileLocation } from "@/lib/types"

export type WorkbenchFileTab = {
  id: string
  threadId: string
  path: string
  location?: FileLocation
  pinned: boolean
}

export type WorkbenchTreePreference = "auto" | "shown" | "hidden"

type OpenOptions = {
  location?: FileLocation
  pin?: boolean
  /** Keep the split tree visible when opening from the file tree so a real
   *  double-click's second click still lands on the clicked row. */
  keepTree?: boolean
}

type WorkbenchState = {
  threadId?: string
  tabs: WorkbenchFileTab[]
  activeTabId?: string
  showTree: boolean
  treePreference: WorkbenchTreePreference
  expanded: boolean
  syncThread: (threadId?: string) => void
  openFile: (threadId: string, path: string, options?: OpenOptions) => WorkbenchFileTab
  selectTab: (id: string) => void
  pinTab: (id: string) => void
  closeTab: (id: string) => void
  closeOtherTabs: (id: string) => void
  closeAll: () => void
  setShowTree: (shown: boolean, source: "user" | "auto") => void
  toggleTree: () => void
  setExpanded: (expanded: boolean) => void
}

function fileLocationRoot(location?: FileLocation): string {
  return location?.root || location?.projectRoot || ""
}

export function workbenchTabId(
  threadId: string,
  path: string,
  location?: FileLocation,
): string {
  return JSON.stringify([threadId, location?.scope ?? "task", fileLocationRoot(location), path])
}

export function sameFileLocation(a?: FileLocation, b?: FileLocation): boolean {
  return (a?.scope ?? "task") === (b?.scope ?? "task") && fileLocationRoot(a) === fileLocationRoot(b)
}

export function activeWorkbenchTab(
  state: Pick<WorkbenchState, "threadId" | "tabs" | "activeTabId">,
  threadId?: string,
): WorkbenchFileTab | undefined {
  if (!threadId || state.threadId !== threadId || state.tabs.length === 0) return undefined
  return state.tabs.find((tab) => tab.id === state.activeTabId) ?? state.tabs[0]
}

/** Close the active inline workbench tab on Escape unless an input or menu owns focus. */
export function dismissWorkbenchOnEscape(
  target: EventTarget | null,
  threadId?: string,
): boolean {
  const el = target instanceof Element ? target : null
  if (el?.closest("input, textarea, [contenteditable='true'], [role='menu'], [role='listbox']")) {
    return false
  }
  const state = useWorkspaceWorkbench.getState()
  const activeTab = activeWorkbenchTab(state, threadId)
  if (state.expanded || !activeTab) return false
  state.closeTab(activeTab.id)
  return true
}

const emptyReset = {
  tabs: [] as WorkbenchFileTab[],
  activeTabId: undefined as string | undefined,
  showTree: false,
  treePreference: "auto" as WorkbenchTreePreference,
  expanded: false,
}

export const useWorkspaceWorkbench = create<WorkbenchState>((set, get) => ({
  threadId: undefined,
  ...emptyReset,

  syncThread: (threadId) => {
    if (get().threadId === threadId) return
    set({ threadId, ...emptyReset })
  },

  openFile: (threadId, path, options) => {
    const pin = Boolean(options?.pin)
    const location = options?.location
    const id = workbenchTabId(threadId, path, location)
    let opened: WorkbenchFileTab = { id, threadId, path, location, pinned: pin }
    set((state) => {
      const sameThread = state.threadId === threadId
      const currentTabs = sameThread ? state.tabs : []
      const pref: WorkbenchTreePreference = sameThread ? state.treePreference : "auto"
      const revealTree = Boolean(options?.keepTree) && pref !== "hidden"
      const treeUpdate = revealTree
        ? { showTree: true }
        : sameThread
          ? {}
          : { showTree: false, treePreference: "auto" as WorkbenchTreePreference }
      const base = sameThread
        ? treeUpdate
        : { ...treeUpdate, treePreference: "auto" as WorkbenchTreePreference, expanded: false }
      const existingIndex = currentTabs.findIndex((tab) => tab.id === id)
      if (existingIndex >= 0) {
        const existing = currentTabs[existingIndex]
        const nextPinned = existing.pinned || pin
        opened = nextPinned === existing.pinned ? existing : { ...existing, pinned: true }
        const tabs = nextPinned === existing.pinned
          ? currentTabs
          : currentTabs.map((tab, i) => (i === existingIndex ? opened : tab))
        return { ...base, threadId, tabs, activeTabId: id }
      }
      if (!pin) {
        const previewIndex = currentTabs.findIndex((tab) => !tab.pinned)
        if (previewIndex >= 0) {
          const tabs = currentTabs.map((tab, i) => (i === previewIndex ? opened : tab))
          return { ...base, threadId, tabs, activeTabId: id }
        }
      }
      return {
        ...base,
        threadId,
        tabs: [...currentTabs, opened],
        activeTabId: id,
      }
    })
    return opened
  },

  selectTab: (id) => {
    set((state) => (
      state.tabs.some((tab) => tab.id === id) ? { activeTabId: id } : state
    ))
  },

  pinTab: (id) => {
    set((state) => {
      const target = state.tabs.find((tab) => tab.id === id)
      if (!target || target.pinned) return state
      return {
        tabs: state.tabs.map((tab) => (tab.id === id ? { ...tab, pinned: true } : tab)),
      }
    })
  },

  closeTab: (id) => {
    set((state) => {
      const index = state.tabs.findIndex((tab) => tab.id === id)
      if (index < 0) return state
      const tabs = state.tabs.filter((tab) => tab.id !== id)
      if (tabs.length === 0) {
        return { tabs: [], activeTabId: undefined, expanded: false }
      }
      const activeTabId = state.activeTabId === id
        ? tabs[Math.min(index, tabs.length - 1)].id
        : state.activeTabId
      return { tabs, activeTabId }
    })
  },

  closeOtherTabs: (id) => {
    set((state) => {
      const kept = state.tabs.find((tab) => tab.id === id)
      if (!kept) return state
      return { tabs: [kept], activeTabId: kept.id }
    })
  },

  closeAll: () => {
    set({ tabs: [], activeTabId: undefined, expanded: false })
  },

  setShowTree: (shown, source) => {
    set((state) => {
      if (source === "user") {
        return {
          showTree: shown,
          treePreference: shown ? "shown" : "hidden",
        }
      }
      if (shown) {
        if (state.treePreference !== "auto" || state.showTree) return state
        return { showTree: true }
      }
      if (!state.showTree && state.treePreference === "auto") return state
      return { showTree: false, treePreference: "auto" }
    })
  },

  toggleTree: () => {
    const current = get().showTree
    get().setShowTree(!current, "user")
  },

  setExpanded: (expanded) => {
    set((state) => {
      const next = expanded && state.tabs.length > 0
      return state.expanded === next ? state : { expanded: next }
    })
  },
}))
