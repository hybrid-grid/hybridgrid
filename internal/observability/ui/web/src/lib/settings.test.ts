import { describe, expect, it } from 'vitest'
import { groupSummary, resettable } from './settings'
import type { DataGroup } from './types'

const t = (key: string, vars?: Record<string, string | number>) => `${key}${vars ? JSON.stringify(vars) : ''}`

describe('resettable', () => {
  it('is false for groups the coordinator does not keep', () => {
    expect(resettable({ id: 'artifacts', available: false, stats: { files: 3 } })).toBe(false)
  })
  it('is false for empty groups and true once they hold data', () => {
    expect(resettable({ id: 'history', available: true, stats: {} })).toBe(false)
    expect(resettable({ id: 'history', available: true, stats: { total_tasks: 4 } })).toBe(true)
    expect(resettable({ id: 'learner', available: true, stats: { outcomes: 0 } })).toBe(false)
    expect(resettable({ id: 'learner', available: true, stats: { outcomes: 12 } })).toBe(true)
    expect(resettable({ id: 'caches', available: true, stats: { entries: 1 } })).toBe(true)
  })
})

describe('groupSummary', () => {
  it('describes each group from its stats', () => {
    const group = (g: DataGroup) => groupSummary(g, t)
    expect(group({ id: 'history', available: true, stats: { builds: 2, tasks: 40, console_tasks: 30, total_tasks: 99 } })).toBe(
      'settings.summaryHistory{"builds":2,"tasks":40,"console":30,"total":99}',
    )
    expect(group({ id: 'learner', available: false, stats: {}, note: '' })).toBe('settings.summaryLearnerNone{"scheduler":"leastloaded"}')
    expect(group({ id: 'learner', available: true, stats: { outcomes: 5 }, note: 'ewma' })).toContain('settings.summaryNotPersisted')
    expect(group({ id: 'learner', available: true, stats: { outcomes: 5, persisted: 1 }, note: 'ewma' })).not.toContain('NotPersisted')
    expect(group({ id: 'artifacts', available: true, stats: { builds: 1, files: 2, bytes: 2048 } })).toContain('"size":"2.0 KiB"')
  })
})
