import type { DataGroup } from './types'
import { formatSize } from './utils'

/** The word the user types to confirm a reset; the server requires it too. */
export const RESET_CONFIRMATION = 'RESET'

type Translate = (key: string, vars?: Record<string, string | number>) => string

const n = (group: DataGroup, key: string) => group.stats?.[key] ?? 0

/** Whether a group holds anything a reset would delete. */
export function resettable(group: DataGroup): boolean {
  if (!group.available) return false
  switch (group.id) {
    case 'history':
      return n(group, 'builds') + n(group, 'tasks') + n(group, 'console_tasks') + n(group, 'total_tasks') > 0
    case 'learner':
      return n(group, 'outcomes') > 0
    case 'artifacts':
      return n(group, 'files') > 0
    case 'caches':
      return n(group, 'entries') > 0
  }
  return false
}

/** One line describing what a group currently holds. */
export function groupSummary(group: DataGroup, t: Translate): string {
  switch (group.id) {
    case 'history':
      return t('settings.summaryHistory', {
        builds: n(group, 'builds'),
        tasks: n(group, 'tasks'),
        console: n(group, 'console_tasks'),
        total: n(group, 'total_tasks'),
      })
    case 'learner': {
      const scheduler = group.note || 'leastloaded'
      if (!group.available) return t('settings.summaryLearnerNone', { scheduler })
      const line = t('settings.summaryLearner', { scheduler, n: n(group, 'outcomes') })
      return n(group, 'persisted') ? line : `${line} · ${t('settings.summaryNotPersisted')}`
    }
    case 'artifacts':
      if (!group.available) return t('settings.summaryArtifactsNone')
      return t('settings.summaryArtifacts', {
        builds: n(group, 'builds'),
        files: n(group, 'files'),
        size: formatSize(n(group, 'bytes')),
      })
    case 'caches':
      return t('settings.summaryCaches', { entries: n(group, 'entries'), size: formatSize(n(group, 'bytes')) })
  }
  return ''
}
