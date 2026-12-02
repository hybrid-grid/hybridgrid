import { createFileRoute } from '@tanstack/react-router'
import { Archive, Brain, Database, HardDrive, History, TriangleAlert } from 'lucide-react'
import { useEffect, useState, type ComponentType } from 'react'
import { Segmented } from '@/components/FilterControls'
import { PageHeader } from '@/components/PageHeader'
import { Panel } from '@/components/Panel'
import { RuntimeSettingsPanel } from '@/components/RuntimeSettingsPanel'
import { Button } from '@/components/ui/button'
import { Dialog, DialogBody, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { useT } from '@/lib/i18n'
import { useDataInfo, useResetData } from '@/lib/queries'
import { groupSummary, RESET_CONFIRMATION, resettable } from '@/lib/settings'
import type { DataGroup, DataGroupId } from '@/lib/types'
import { cn, formatSize } from '@/lib/utils'
import { useSettingsStore } from '@/store/useSettingsStore'

export const Route = createFileRoute('/settings')({
  component: SettingsPage,
})

const GROUP_ICON: Record<DataGroupId, ComponentType<{ className?: string }>> = {
  history: History,
  learner: Brain,
  artifacts: Archive,
  caches: HardDrive,
}

function SettingsPage() {
  const t = useT()
  return (
    <div className="flex flex-col gap-4">
      <PageHeader eyebrow={t('settings.eyebrow')} title={t('settings.title')} />
      <RuntimeSettingsPanel />
      <AppearancePanel />
      <DataPanel />
    </div>
  )
}

function AppearancePanel() {
  const t = useT()
  const theme = useSettingsStore((state) => state.theme)
  const setTheme = useSettingsStore((state) => state.setTheme)
  const lang = useSettingsStore((state) => state.lang)
  const setLang = useSettingsStore((state) => state.setLang)
  return (
    <Panel title={t('settings.appearanceTitle')} eyebrow={t('settings.appearanceNote')} padded={false}>
      <div className="divide-y divide-(--color-hairline)">
        <SettingRow label={t('settings.theme')}>
          <Segmented
            label={t('settings.theme')}
            value={theme}
            onChange={setTheme}
            options={[
              { value: 'light', label: t('settings.themeLight') },
              { value: 'dark', label: t('settings.themeDark') },
            ]}
          />
        </SettingRow>
        <SettingRow label={t('settings.language')}>
          <Segmented
            label={t('settings.language')}
            value={lang}
            onChange={setLang}
            options={[
              { value: 'en', label: 'English' },
              { value: 'vi', label: 'Tiếng Việt' },
            ]}
          />
        </SettingRow>
      </div>
    </Panel>
  )
}

function SettingRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 px-4 py-3">
      <span className="text-[13px] font-medium text-(--color-ink)">{label}</span>
      {children}
    </div>
  )
}

function DataPanel() {
  const t = useT()
  const { data, isLoading, error } = useDataInfo()
  const [pending, setPending] = useState<DataGroupId[] | null>(null)
  const [done, setDone] = useState<DataGroupId[] | null>(null)

  useEffect(() => {
    if (!done) return
    const id = setTimeout(() => setDone(null), 6000)
    return () => clearTimeout(id)
  }, [done])

  const groups = data?.groups ?? []
  const allResettable = groups.filter(resettable).map((g) => g.id)

  return (
    <Panel
      title={t('settings.dataTitle')}
      eyebrow={t('settings.dataNote')}
      padded={false}
      action={<DatabaseBadge path={data?.database_path} bytes={data?.database_bytes} />}
    >
      {done && (
        <div role="status" className="border-b border-(--color-hairline) bg-(--color-surface-inset) px-4 py-2 text-[12px] text-(--color-status-success)">
          {t('settings.resetDone', { groups: done.map((g) => t(`settings.${g}Title`)).join(', ') })}
        </div>
      )}
      {isLoading && <div className="px-4 py-8 text-center text-[12px] text-(--color-ink-muted)">{t('common.loading')}</div>}
      {error && <div className="px-4 py-8 text-center text-[12px] text-(--color-status-failed)">{t('settings.loadError')}</div>}

      <div className="grid grid-cols-1 gap-px bg-(--color-hairline) md:grid-cols-2">
        {groups.map((g) => (
          <GroupCard key={g.id} group={g} onReset={() => setPending([g.id])} />
        ))}
      </div>

      {groups.length > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-3 border-t border-(--color-hairline) px-4 py-3">
          <div className="min-w-0">
            <div className="flex items-center gap-1.5 text-[13px] font-medium text-(--color-status-failed)">
              <TriangleAlert className="h-3.5 w-3.5" />
              {t('settings.resetAllTitle')}
            </div>
            <div className="text-[12px] text-(--color-ink-muted)">{t('settings.resetAllNote')}</div>
          </div>
          <Button variant="danger" size="md" disabled={allResettable.length === 0} onClick={() => setPending(allResettable)}>
            {t('settings.resetAll')}
          </Button>
        </div>
      )}

      <ResetDialog
        groups={pending}
        onClose={() => setPending(null)}
        onDone={(groups) => {
          setPending(null)
          setDone(groups)
        }}
      />
    </Panel>
  )
}

function DatabaseBadge({ path, bytes }: { path?: string; bytes?: number }) {
  const t = useT()
  if (path === undefined) return null
  return (
    <span
      className="flex max-w-[320px] items-center gap-1.5 truncate font-mono text-[11px] text-(--color-ink-faint)"
      title={path || undefined}
    >
      <Database className="h-3 w-3 shrink-0" />
      {path ? `coord.db · ${formatSize(bytes ?? 0)}` : t('settings.noDatabase')}
    </span>
  )
}

function GroupCard({ group, onReset }: { group: DataGroup; onReset: () => void }) {
  const t = useT()
  const Icon = GROUP_ICON[group.id] ?? Database
  const summary = groupSummary(group, t)
  return (
    <div className={cn('flex flex-col gap-2 bg-(--color-surface) px-4 py-3.5', !group.available && 'opacity-70')}>
      <div className="flex items-start justify-between gap-3">
        <div className="flex min-w-0 items-center gap-2">
          <Icon className="h-4 w-4 shrink-0 text-(--color-ink-muted)" />
          <span className="text-[13px] font-semibold text-(--color-ink)">{t(`settings.${group.id}Title`)}</span>
        </div>
        <Button variant="danger" size="sm" disabled={!resettable(group)} onClick={onReset}>
          {t('settings.reset')}
        </Button>
      </div>
      <p className="text-[12px] leading-relaxed text-(--color-ink-muted)">{t(`settings.${group.id}Description`)}</p>
      <div className="font-tabular text-[12px] text-(--color-ink-secondary)">{summary}</div>
    </div>
  )
}

function ResetDialog({
  groups,
  onClose,
  onDone,
}: {
  groups: DataGroupId[] | null
  onClose: () => void
  onDone: (groups: DataGroupId[]) => void
}) {
  const t = useT()
  const [typed, setTyped] = useState('')
  const reset = useResetData()
  const open = groups !== null

  useEffect(() => {
    if (open) {
      setTyped('')
      reset.reset()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- reset only when the dialog opens
  }, [open])

  const confirmed = typed === RESET_CONFIRMATION
  const submit = () => {
    if (!groups || !confirmed) return
    reset.mutate({ groups, confirm: typed }, { onSuccess: (res) => onDone(res.groups) })
  }

  return (
    <Dialog open={open} onOpenChange={(next) => !next && !reset.isPending && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{t('settings.confirmTitle')}</DialogTitle>
          <DialogDescription>{t('settings.confirmNote')}</DialogDescription>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-3">
          <ul className="flex flex-col gap-1.5">
            {(groups ?? []).map((g) => (
              <li key={g} className="rounded-(--radius-sm) border border-(--color-hairline) px-3 py-2">
                <div className="text-[13px] font-medium text-(--color-ink)">{t(`settings.${g}Title`)}</div>
                <div className="text-[12px] text-(--color-ink-muted)">{t(`settings.${g}Consequence`)}</div>
              </li>
            ))}
          </ul>
          <label className="flex flex-col gap-1.5 text-[12px] text-(--color-ink-secondary)">
            {t('settings.typeToConfirm', { word: RESET_CONFIRMATION })}
            <input
              autoFocus
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
              onKeyDown={(e) => e.key === 'Enter' && submit()}
              placeholder={RESET_CONFIRMATION}
              aria-label={t('settings.typeToConfirm', { word: RESET_CONFIRMATION })}
              className="h-8 rounded-(--radius-sm) border border-(--color-hairline-strong) bg-(--color-surface-inset) px-2.5 font-mono text-[13px] text-(--color-ink) outline-none focus:border-(--color-status-failed)"
            />
          </label>
          {reset.error && (
            <div role="alert" className="text-[12px] text-(--color-status-failed)">
              {t('settings.resetFailed', { error: reset.error.message })}
            </div>
          )}
          <div className="flex justify-end gap-2 pt-1">
            <Button variant="outline" size="md" onClick={onClose} disabled={reset.isPending}>
              {t('settings.cancel')}
            </Button>
            <Button variant="dangerSolid" size="md" onClick={submit} disabled={!confirmed || reset.isPending}>
              {reset.isPending ? t('settings.deleting') : t('settings.confirmDelete')}
            </Button>
          </div>
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}
