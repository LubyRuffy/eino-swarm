import { describe, expect, it } from "vitest"
import { thinkingLevelAllowed, thinkingLevelsForModel } from "./thinking-levels"

describe("thinkingLevelsForModel", () => {
  const all = ["none", "low", "medium", "high"]

  it("keeps Thinking off when the catalog did not say", () => {
    expect(thinkingLevelsForModel(all)).toEqual(all)
    expect(thinkingLevelsForModel(all, undefined)).toEqual(all)
    expect(thinkingLevelsForModel(all, null)).toEqual(all)
    expect(thinkingLevelsForModel(all, true)).toEqual(all)
  })

  it("hides Thinking off when the catalog forbids it", () => {
    expect(thinkingLevelsForModel(all, false)).toEqual(["low", "medium", "high"])
  })
})

describe("thinkingLevelAllowed", () => {
  const all = ["none", "low", "medium", "high"]

  it("allows the empty default and every offered level", () => {
    expect(thinkingLevelAllowed("", all, false)).toBe(true)
    expect(thinkingLevelAllowed("low", all, false)).toBe(true)
    expect(thinkingLevelAllowed("none", all, false)).toBe(false)
    expect(thinkingLevelAllowed("none", all, true)).toBe(true)
  })
})
