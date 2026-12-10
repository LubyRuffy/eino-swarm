import { afterEach, describe, expect, it } from "vitest"

import {
  activeWorkbenchTab,
  dismissWorkbenchOnEscape,
  sameFileLocation,
  useWorkspaceWorkbench,
  workbenchTabId,
} from "./workspace-workbench"

afterEach(() => {
  useWorkspaceWorkbench.getState().syncThread(undefined)
})

describe("workspace workbench store", () => {
  it("reuses a single unpinned preview tab on single click and keeps pinned tabs", () => {
    const store = useWorkspaceWorkbench.getState()
    const first = store.openFile("th_1", "a.md")
    expect(first.pinned).toBe(false)
    expect(useWorkspaceWorkbench.getState().tabs).toHaveLength(1)

    const second = store.openFile("th_1", "b.md")
    expect(second.pinned).toBe(false)
    expect(useWorkspaceWorkbench.getState().tabs.map((t) => t.path)).toEqual(["b.md"])

    store.pinTab(second.id)
    expect(useWorkspaceWorkbench.getState().tabs[0].pinned).toBe(true)

    const third = store.openFile("th_1", "c.md")
    expect(useWorkspaceWorkbench.getState().tabs.map((t) => [t.path, t.pinned])).toEqual([
      ["b.md", true],
      ["c.md", false],
    ])
    expect(useWorkspaceWorkbench.getState().activeTabId).toBe(third.id)

    // Opening an already-open preview tab with pin=true upgrades it in place.
    store.openFile("th_1", "c.md", { pin: true })
    expect(useWorkspaceWorkbench.getState().tabs.map((t) => [t.path, t.pinned])).toEqual([
      ["b.md", true],
      ["c.md", true],
    ])
  })

  it("distinguishes identical paths across task and project scopes", () => {
    const store = useWorkspaceWorkbench.getState()
    const taskTab = store.openFile("th_1", "report.md", {
      location: { scope: "task", root: "task-root" },
      pin: true,
    })
    const projectTab = store.openFile("th_1", "report.md", {
      location: { scope: "project", root: "proj-root" },
      pin: true,
    })
    expect(taskTab.id).not.toBe(projectTab.id)
    expect(workbenchTabId("th_1", "report.md", { scope: "task" })).not.toBe(
      workbenchTabId("th_1", "report.md", { scope: "project" }),
    )
    expect(sameFileLocation({ scope: "task", root: "r1" }, { scope: "task", root: "r1" })).toBe(true)
    expect(sameFileLocation({ scope: "task", root: "r1" }, { scope: "project", root: "r1" })).toBe(false)
    expect(useWorkspaceWorkbench.getState().tabs).toHaveLength(2)
  })

  it("distinguishes same-named project files from listings without a root token", () => {
    const store = useWorkspaceWorkbench.getState()
    const oldLocation = { scope: "project" as const, projectRoot: "/old-workspace" }
    const newLocation = { scope: "project" as const, projectRoot: "/new-workspace" }
    const first = store.openFile("th_1", "report.md", { location: oldLocation, pin: true })
    const second = store.openFile("th_1", "report.md", { location: newLocation })

    expect(second.id).not.toBe(first.id)
    expect(useWorkspaceWorkbench.getState().tabs).toEqual([first, second])
    expect(sameFileLocation(first.location, second.location)).toBe(false)
  })

  it("activates a neighbor when closing the active tab and resets expanded when empty", () => {
    const store = useWorkspaceWorkbench.getState()
    const a = store.openFile("th_1", "a.md", { pin: true })
    const b = store.openFile("th_1", "b.md", { pin: true })
    const c = store.openFile("th_1", "c.md", { pin: true })
    store.setExpanded(true)
    expect(useWorkspaceWorkbench.getState().expanded).toBe(true)

    store.selectTab(b.id)
    store.closeTab(b.id)
    expect(useWorkspaceWorkbench.getState().activeTabId).toBe(c.id)

    store.closeOtherTabs(a.id)
    expect(useWorkspaceWorkbench.getState().tabs.map((t) => t.path)).toEqual(["a.md"])
    expect(useWorkspaceWorkbench.getState().activeTabId).toBe(a.id)

    store.closeTab(a.id)
    expect(useWorkspaceWorkbench.getState().tabs).toHaveLength(0)
    expect(useWorkspaceWorkbench.getState().activeTabId).toBeUndefined()
    expect(useWorkspaceWorkbench.getState().expanded).toBe(false)
  })

  it("clears tabs and fullscreen state when switching threads", () => {
    const store = useWorkspaceWorkbench.getState()
    store.openFile("th_1", "a.md", { pin: true })
    store.setExpanded(true)
    expect(activeWorkbenchTab(useWorkspaceWorkbench.getState(), "th_1")?.path).toBe("a.md")
    expect(activeWorkbenchTab(useWorkspaceWorkbench.getState(), "th_2")).toBeUndefined()

    store.syncThread("th_2")
    expect(useWorkspaceWorkbench.getState().tabs).toHaveLength(0)
    expect(useWorkspaceWorkbench.getState().expanded).toBe(false)
  })

  it("respects manual tree hide over auto-expand and resets on auto-collapse", () => {
    const store = useWorkspaceWorkbench.getState()
    store.openFile("th_1", "a.md")
    store.setShowTree(true, "auto")
    expect(useWorkspaceWorkbench.getState().showTree).toBe(true)

    store.toggleTree()
    expect(useWorkspaceWorkbench.getState().showTree).toBe(false)
    expect(useWorkspaceWorkbench.getState().treePreference).toBe("hidden")

    store.setShowTree(true, "auto")
    expect(useWorkspaceWorkbench.getState().showTree).toBe(false)

    store.setShowTree(false, "auto")
    expect(useWorkspaceWorkbench.getState().treePreference).toBe("auto")
    store.setShowTree(true, "auto")
    expect(useWorkspaceWorkbench.getState().showTree).toBe(true)
  })

  it("dismisses inline workbench on Escape except when an input owns focus", () => {
    const store = useWorkspaceWorkbench.getState()
    store.openFile("th_1", "a.md")

    const input = document.createElement("textarea")
    expect(dismissWorkbenchOnEscape(input, "th_1")).toBe(false)
    expect(useWorkspaceWorkbench.getState().tabs).toHaveLength(1)

    const button = document.createElement("button")
    expect(dismissWorkbenchOnEscape(button, "th_1")).toBe(true)
    expect(useWorkspaceWorkbench.getState().tabs).toHaveLength(0)
  })
})
