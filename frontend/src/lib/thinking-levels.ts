/** Levels the thinking picker may offer for the selected model. Catalog
 *  metadata that forbids Thinking off removes `none`; an unknown capability
 *  keeps the server's full list so a model that never advertised still works. */
export function thinkingLevelsForModel(
  levels: string[],
  supportsThinkingOff?: boolean | null,
): string[] {
  if (supportsThinkingOff !== false) return levels
  return levels.filter((level) => level !== "none")
}

/** True when the conversation's saved level is still offered for this model. */
export function thinkingLevelAllowed(
  level: string,
  levels: string[],
  supportsThinkingOff?: boolean | null,
): boolean {
  const trimmed = level.trim()
  if (!trimmed) return true
  return thinkingLevelsForModel(levels, supportsThinkingOff).includes(trimmed)
}
