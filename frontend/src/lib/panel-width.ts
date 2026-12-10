/** Right-panel width persistence, dynamic viewport limits, and workbench
 *  responsive helpers. Mirrors the lightweight storage model of sidebar-width.ts. */

export const PANEL_WIDTH_DEFAULT = 352
export const PANEL_WIDTH_MIN = 280
export const PANEL_WIDTH_MAX_CAP = 960
export const PANEL_WIDTH_MAX_RATIO = 0.65
export const PANEL_PREVIEW_AUTO_MIN = 540
export const PANEL_PREVIEW_AUTO_TARGET = 560

/** Viewports at or above this width host the non-blocking right-panel file
 *  workbench; narrower viewports fall back to the full-screen preview dialog. */
export const WORKBENCH_VIEWPORT_MIN = 768
export const WORKBENCH_VIEWPORT_QUERY = `(min-width: ${WORKBENCH_VIEWPORT_MIN}px)`

/** Auto-expand the split file tree when the panel is dragged wide enough, and
 *  auto-collapse it when dragged narrow so the preview stays readable. */
export const SPLIT_TREE_AUTO_EXPAND_WIDTH = 620
export const SPLIT_TREE_AUTO_COLLAPSE_WIDTH = 520

const PANEL_WIDTH_KEY = "zwai.panel.width"
const PANEL_WORKBENCH_WIDTH_KEY = "zwai.panel.workbenchWidth"

export function isWorkbenchViewport(viewportWidth: number): boolean {
  return Number.isFinite(viewportWidth) && viewportWidth >= WORKBENCH_VIEWPORT_MIN
}

export function panelMaxWidth(viewportWidth: number): number {
  if (!Number.isFinite(viewportWidth) || viewportWidth <= 0) return PANEL_WIDTH_MAX_CAP
  const scaled = Math.floor(viewportWidth * PANEL_WIDTH_MAX_RATIO)
  return Math.max(PANEL_WIDTH_MIN, Math.min(PANEL_WIDTH_MAX_CAP, scaled))
}

export function clampPanelWidth(px: number, viewportWidth?: number): number {
  const max = viewportWidth == null ? PANEL_WIDTH_MAX_CAP : panelMaxWidth(viewportWidth)
  return Math.min(max, Math.max(PANEL_WIDTH_MIN, Math.round(px)))
}

export function readPanelWidth(viewportWidth?: number): number {
  try {
    const raw = localStorage.getItem(PANEL_WIDTH_KEY)
    if (raw == null) return clampPanelWidth(PANEL_WIDTH_DEFAULT, viewportWidth)
    const n = Number(raw)
    if (!Number.isFinite(n) || n <= 0) return clampPanelWidth(PANEL_WIDTH_DEFAULT, viewportWidth)
    return clampPanelWidth(n, viewportWidth)
  } catch {
    return clampPanelWidth(PANEL_WIDTH_DEFAULT, viewportWidth)
  }
}

export function writePanelWidth(px: number, viewportWidth?: number): number {
  const width = clampPanelWidth(px, viewportWidth)
  try {
    localStorage.setItem(PANEL_WIDTH_KEY, String(width))
  } catch {
    // Storage failures must not block panel interaction.
  }
  return width
}

export function readWorkbenchPanelWidth(viewportWidth?: number): number | undefined {
  try {
    const raw = localStorage.getItem(PANEL_WORKBENCH_WIDTH_KEY)
    if (raw == null) return undefined
    const n = Number(raw)
    if (!Number.isFinite(n) || n <= 0) return undefined
    return clampPanelWidth(n, viewportWidth)
  } catch {
    return undefined
  }
}

export function writeWorkbenchPanelWidth(px: number, viewportWidth?: number): number {
  const width = clampPanelWidth(px, viewportWidth)
  try {
    localStorage.setItem(PANEL_WORKBENCH_WIDTH_KEY, String(width))
  } catch {
    // Storage failures must not block panel interaction.
  }
  return width
}

/** Resolve the effective panel width for compact vs file-workbench state. */
export function resolvePanelWidth(options: {
  inFileWorkbench: boolean
  compactWidth: number
  workbenchWidth?: number
  viewportWidth: number
}): number {
  const { inFileWorkbench, compactWidth, workbenchWidth, viewportWidth } = options
  if (!inFileWorkbench) return clampPanelWidth(compactWidth, viewportWidth)
  if (workbenchWidth != null) return clampPanelWidth(workbenchWidth, viewportWidth)
  const target = compactWidth < PANEL_PREVIEW_AUTO_MIN
    ? PANEL_PREVIEW_AUTO_TARGET
    : compactWidth
  return clampPanelWidth(target, viewportWidth)
}

/** Format a workspace relative path for insertion into the main composer. */
export function formatFileReference(path: string): string {
  const trimmed = path.trim()
  if (!trimmed) return ""
  return /\s/.test(trimmed) ? `@"${trimmed.replaceAll('"', '\\"')}"` : `@${trimmed}`
}

/** Append an @path reference to existing draft text with clean spacing. */
export function appendFileReference(draftText: string, path: string): string {
  const ref = formatFileReference(path)
  if (!ref) return draftText
  if (!draftText) return `${ref} `
  const separator = /\s$/.test(draftText) ? "" : " "
  return `${draftText}${separator}${ref} `
}
