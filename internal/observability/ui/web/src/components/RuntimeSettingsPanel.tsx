import { useState, type FormEvent } from 'react'
import { Panel } from '@/components/Panel'
import { Button } from '@/components/ui/button'
import { useT } from '@/lib/i18n'
import { useRuntimeSettings, useSaveRuntimeSettings } from '@/lib/queries'
import type { RuntimeSettings } from '@/lib/types'

const fieldClass =
  'h-9 w-full rounded-(--radius-sm) border border-(--color-hairline-strong) bg-(--color-surface-inset) px-2.5 text-[13px] text-(--color-ink) focus-visible:outline-2 focus-visible:outline-offset-2 disabled:opacity-70'

const initialPolicy = { limit_percent: 0, resume_percent: 0, yield_after_seconds: 120 }
const cpuFields = [
  { key: 'limit_percent', label: 'limitUsage', note: 'limitUsageNote', max: 100, step: 'any' },
  { key: 'resume_percent', label: 'resumeUsage', note: 'resumeUsageNote', max: 100, step: 'any' },
  { key: 'yield_after_seconds', label: 'yieldAfter', note: 'yieldAfterNote', max: 4294967295, step: 1 },
] as const

function makeDraft(settings: RuntimeSettings) {
  const policy = settings.usage_policy ?? initialPolicy
  return {
    scheduler: settings.scheduler,
    override: settings.usage_policy !== null,
    limit_percent: String(policy.limit_percent),
    resume_percent: String(policy.resume_percent),
    yield_after_seconds: String(policy.yield_after_seconds),
  }
}

export function RuntimeSettingsPanel() {
  const t = useT()
  const query = useRuntimeSettings()
  const save = useSaveRuntimeSettings()
  const [draft, setDraft] = useState<ReturnType<typeof makeDraft> | null>(null)

  const settings = query.data
  const current = settings ? makeDraft(settings) : null
  const form = draft ?? current
  const dirty = form && current && (
    form.scheduler !== current.scheduler || form.override !== current.override ||
    (form.override && cpuFields.some(({ key }) => form[key] !== current[key]))
  )
  const invalidResume = Boolean(form?.override && Number(form.resume_percent) > 0 &&
    Number(form.resume_percent) >= Number(form.limit_percent))

  const edit = (patch: Partial<ReturnType<typeof makeDraft>>) => {
    if (!form) return
    save.reset()
    setDraft({ ...form, ...patch })
  }

  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!form || !dirty || invalidResume || save.isPending) return
    save.mutate({
      scheduler: form.scheduler,
      usage_policy: form.override ? {
        limit_percent: Number(form.limit_percent),
        resume_percent: Number(form.resume_percent),
        yield_after_seconds: Number(form.yield_after_seconds),
      } : null,
    }, { onSuccess: () => setDraft(null) })
  }

  return (
    <Panel title={t('settings.clusterTitle')} eyebrow={t('settings.clusterNote')} padded={false}>
      {query.isPending && <div role="status" className="px-4 py-5 text-[12px] text-(--color-ink-muted)">{t('common.loading')}</div>}
      {query.isError && !form && (
        <div className="flex items-center justify-between gap-3 px-4 py-3">
          <p role="alert" className="text-[12px] text-(--color-status-failed)">{t('settings.clusterLoadError')}</p>
          <Button variant="outline" onClick={() => void query.refetch()}>{t('settings.clusterRetry')}</Button>
        </div>
      )}
      {form && settings && (
        <form onSubmit={submit} className="divide-y divide-(--color-hairline)">
          <div className="grid gap-2 px-4 py-3 sm:grid-cols-[minmax(0,1fr)_minmax(200px,280px)] sm:items-center">
            <div>
              <label htmlFor="cluster-scheduler" className="text-[13px] font-medium">{t('settings.scheduler')}</label>
              <p id="cluster-scheduler-note" className="text-[12px] text-(--color-ink-muted)">{t('settings.schedulerNote')}</p>
            </div>
            <select
              id="cluster-scheduler"
              aria-describedby="cluster-scheduler-note"
              className={fieldClass}
              value={form.scheduler}
              disabled={save.isPending}
              onChange={(event) => edit({ scheduler: event.target.value })}
            >
              {settings.schedulers.map((scheduler) => <option key={scheduler} value={scheduler}>{scheduler}</option>)}
            </select>
          </div>
          <fieldset className="px-4 py-3" aria-labelledby="worker-policy-title" disabled={save.isPending}>
            <div id="worker-policy-title" className="text-[13px] font-medium">{t('settings.workerPolicy')}</div>
            <label className="mt-2 flex w-fit items-center gap-2 text-[13px]">
              <input
                type="checkbox"
                checked={form.override}
                aria-describedby="worker-policy-note"
                className="size-4 shrink-0"
                onChange={(event) => edit({ override: event.target.checked })}
              />
              {t('settings.workerOverride')}
            </label>
            <p id="worker-policy-note" className="mt-1 text-[12px] text-(--color-ink-muted)">{t('settings.workerPolicyNote')}</p>
            {form.override && (
              <div className="mt-3 grid gap-3 sm:grid-cols-3">
                {cpuFields.map(({ key, label, note, max, step }) => (
                  <div key={key} className="grid content-start gap-1">
                    <label htmlFor={`worker-${key}`} className="text-[12px] font-medium">{t(`settings.${label}`)}</label>
                    <input
                      id={`worker-${key}`}
                      aria-describedby={`worker-${key}-note${key === 'resume_percent' && invalidResume ? ' worker-resume-error' : ''}`}
                      aria-invalid={key === 'resume_percent' && invalidResume || undefined}
                      type="number"
                      className={fieldClass}
                      required
                      min={0}
                      max={max}
                      step={step}
                      value={form[key]}
                      onChange={(event) => edit({ [key]: event.target.value })}
                    />
                    <p id={`worker-${key}-note`} className="text-[12px] text-(--color-ink-muted)">{t(`settings.${note}`)}</p>
                  </div>
                ))}
              </div>
            )}
          </fieldset>
          <div className="flex flex-wrap items-center justify-between gap-2 px-4 py-3">
            <div className="text-[12px] text-(--color-ink-muted)">
              {invalidResume && <p id="worker-resume-error" role="alert" className="text-(--color-status-failed)">{t('settings.clusterInvalidResume')}</p>}
              {save.isError && <p role="alert" className="text-(--color-status-failed)">{t('settings.clusterSaveError', { error: save.error.message })}</p>}
              {save.isSuccess && <p role="status" className="text-(--color-status-success)">{t('settings.clusterSaved')}</p>}
              {!settings.persistent && <p>{t('settings.clusterVolatile')}</p>}
            </div>
            <Button className="ml-auto" type="submit" disabled={!dirty || invalidResume || save.isPending}>
              {save.isPending ? t('settings.clusterSaving') : t('settings.clusterSave')}
            </Button>
          </div>
        </form>
      )}
    </Panel>
  )
}
