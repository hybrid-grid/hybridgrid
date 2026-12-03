import { useMutation, useQuery, useQueryClient, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ArrowUpRight, Boxes, Power } from 'lucide-react'
import { useEffect, useState, type FormEvent } from 'react'
import { createRoot } from 'react-dom/client'
import { BrandMark } from '@/components/BrandMark'
import { PageHeader } from '@/components/PageHeader'
import { Panel } from '@/components/Panel'
import { LanguageToggle, ThemeToggle } from '@/components/SettingsToggles'
import { StatusBadge, StatusDot } from '@/components/StatusBadge'
import { ResourceUsage } from '@/components/WorkerUsage'
import { Button } from '@/components/ui/button'
import { useApplyTheme } from '@/hooks/useApplyTheme'
import { useT } from '@/lib/i18n'
import type { TaskInfo, UsageSample, WorkerInfo } from '@/lib/types'
import { formatDuration } from '@/lib/utils'
import '@/index.css'

type Role = 'worker' | 'coordinator'

interface Settings {
  role: Role
  coordinator: string
  token: string
  cluster_token: string
  worker_id: string
  enabled: boolean
  resource_consent: boolean
  web_console: string
  cluster_port: number
  coordinator_port: number
  ops_port: number
  dashboard_port: number
}

interface DesktopStatus {
  state: string
  message: string
  connected: boolean
  registered: boolean
  workers: WorkerInfo[] | null
  tasks: TaskInfo[] | null
  samples: UsageSample[] | null
}

const queryClient = new QueryClient()
const settingsKey = ['desktop', 'settings'] as const
const statusKey = ['desktop', 'status'] as const
const fieldClass =
  'h-9 w-full rounded-(--radius-sm) border border-(--color-hairline-strong) bg-(--color-surface-inset) px-2.5 text-[13px] text-(--color-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--color-focus-ring) disabled:opacity-70'
const subtitle = 'text-[12px] leading-relaxed text-(--color-ink-muted)'
const rowClass = 'flex min-w-0 items-center justify-between gap-3 px-4 py-2.5 text-[13px]'

async function getJSON<T>(path: string, signal: AbortSignal): Promise<T> {
  const response = await fetch(path, { signal })
  if (!response.ok) throw new Error(response.statusText)
  return response.json() as Promise<T>
}

function Desktop() {
  useApplyTheme()
  const t = useT()
  const settings = useQuery({
    queryKey: settingsKey,
    queryFn: ({ signal }) => getJSON<Settings>('/api/settings', signal),
    retry: 1,
  })
  const status = useQuery({
    queryKey: statusKey,
    queryFn: ({ signal }) => getJSON<DesktopStatus>('/api/status', signal),
    refetchInterval: 3000,
    retry: 1,
  })
  const cfg = settings.data
  const title = t(cfg ? (cfg.role === 'worker' ? 'desktop.workerRole' : 'desktop.coordinatorRole') : 'desktop.title')
  useEffect(() => {
    document.title = `Hybrid-Grid · ${title}`
  }, [title])
  const active = status.data?.state === 'Running in background'
  const state = status.isError ? 'unavailable'
    : active ? 'running'
    : cfg?.enabled ? 'starting' : 'stopped'

  return (
    <div className="min-h-screen bg-(--color-canvas) text-(--color-ink)">
      <header className="border-b border-(--color-hairline) bg-(--color-canvas)">
        <div className="mx-auto flex h-12 max-w-[1120px] items-center gap-2 px-4 md:px-8">
          <BrandMark />
          <span className="ml-0.5 text-[14px] font-semibold tracking-[-0.01em]">Hybrid-Grid</span>
          <div className="flex-1" />
          <span className="mr-1 inline-flex shrink-0 items-center gap-1.5 rounded-full border border-(--color-hairline) px-2 py-0.5 font-mono text-[11px] text-(--color-ink-muted)" role="status">
            <StatusDot tone={active ? 'success' : state === 'unavailable' ? 'failed' : 'queued'} />
            {t(`desktop.${state}`)}
          </span>
          <LanguageToggle />
          <ThemeToggle />
        </div>
      </header>
      <main className="mx-auto flex max-w-[1120px] flex-col gap-4 px-4 py-5 md:px-8 md:py-6">
        <PageHeader eyebrow={t('desktop.eyebrow')} title={title} />
        {settings.isPending && <Panel>{t('common.loading')}</Panel>}
        {settings.isError && (
          <Panel>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <p role="alert" className={subtitle}>{t('desktop.settingsError')}</p>
              <Button onClick={() => void settings.refetch()}>{t('settings.clusterRetry')}</Button>
            </div>
          </Panel>
        )}
        {cfg && (
          <div className="grid items-start gap-4 lg:grid-cols-[minmax(340px,0.85fr)_minmax(0,1.15fr)]">
            <ServicePanel key={`${cfg.role}:${cfg.enabled}`} config={cfg} />
            <Activity config={cfg} status={status.data} error={status.isError} />
          </div>
        )}
      </main>
    </div>
  )
}

function ServicePanel({ config }: { config: Settings }) {
  const t = useT()
  const cache = useQueryClient()
  const [consent, setConsent] = useState(config.resource_consent)
  const worker = config.role === 'worker'
  const save = useMutation({
    mutationFn: async (body: URLSearchParams) => {
      const response = await fetch('/service', { method: 'POST', body })
      if (!response.ok) throw new Error(t('desktop.saveError'))
      const result = (await response.json()) as { error?: string }
      if (result.error) throw new Error(result.error)
    },
    onSuccess: async () => {
      await Promise.all([
        cache.invalidateQueries({ queryKey: settingsKey }),
        cache.invalidateQueries({ queryKey: statusKey }),
      ])
    },
  })

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (save.isPending) return
    const submitter = (event.nativeEvent as SubmitEvent).submitter
    const action = submitter instanceof HTMLButtonElement ? submitter.value : 'start'
    const body = new URLSearchParams()
    for (const [name, value] of new FormData(event.currentTarget)) {
      if (typeof value === 'string') body.set(name, value)
    }
    body.set('action', action)
    save.mutate(body)
  }

  return (
    <Panel title={t('desktop.serviceTitle')} eyebrow={t('desktop.serviceNote')} padded={false}>
      <form onSubmit={submit}>
        <fieldset disabled={save.isPending} className="divide-y divide-(--color-hairline)">
          {worker && (
            <div className="grid gap-3 px-4 py-3">
              <details className="text-[13px]">
                <summary className="cursor-pointer font-medium">{t('desktop.advanced')}</summary>
                <div className="mt-3 grid gap-3">
                  <Field label={t('desktop.address')} name="coordinator" defaultValue={config.coordinator} required />
                  <p className={subtitle}>{t('desktop.addressNote')}</p>
                  <Field label={t('desktop.token')} name="token" defaultValue={config.token} required secret />
                </div>
              </details>
              <p className={subtitle}>{t('desktop.cpuPolicyNote')}</p>
            </div>
          )}
          {worker ? (
            <label className="flex items-start gap-2.5 bg-(--color-surface-inset) px-4 py-3 text-[13px]">
              <input name="consent" className="mt-0.5 size-4 shrink-0 accent-(--color-signal)" type="checkbox" required
                checked={consent} onChange={(event) => setConsent(event.target.checked)} />
              <span>{t('desktop.consent')}</span>
            </label>
          ) : (
            <div className="grid gap-2 px-4 py-3">
              <p className={subtitle}>{t('desktop.coordinatorNote', { port: config.cluster_port })}</p>
              <details className="text-[13px]">
                <summary className="cursor-pointer font-medium">{t('desktop.advanced')}</summary>
                <div className="mt-3 grid gap-3">
                  <Field type="number" label={t('desktop.grpcPort')} name="coordinator_port" defaultValue={config.coordinator_port} required />
                  <Field type="number" label={t('desktop.opsPort')} name="ops_port" defaultValue={config.ops_port} required />
                  <Field type="number" label={t('desktop.dashboardPort')} name="dashboard_port" defaultValue={config.dashboard_port} required />
                  <Field label={t('desktop.token')} name="cluster_token" defaultValue={config.cluster_token} required secret />
                  <p className={subtitle}>{t('desktop.tokenNote')}</p>
                </div>
              </details>
            </div>
          )}
          <div className="flex flex-wrap items-center gap-2 px-4 py-3">
            <Button type="submit" name="action" value="start" variant="primary" disabled={worker && !consent}>
              <Power className="size-3.5" aria-hidden />
              {save.isPending ? t('settings.clusterSaving') : t(config.enabled ? 'desktop.apply' : 'desktop.enable')}
            </Button>
            {config.enabled && <Button type="submit" name="action" value="stop" variant="outline" formNoValidate>{t('desktop.disable')}</Button>}
            {save.isError && <p role="alert" className="basis-full text-[12px] text-(--color-status-failed)">{save.error.message}</p>}
          </div>
        </fieldset>
      </form>
    </Panel>
  )
}

function Field({ name, label, defaultValue, required, secret, type = 'text' }: {
  name: string
  label: string
  defaultValue: string | number
  required?: boolean
  secret?: boolean
  type?: 'text' | 'number'
}) {
  return (
    <div className="grid gap-1.5">
      <label htmlFor={`desktop-${name}`} className="text-[13px] font-medium">{label}</label>
      <input id={`desktop-${name}`} className={`${fieldClass} font-mono`} name={name}
        type={secret ? 'password' : type} autoComplete="off" spellCheck={false} defaultValue={defaultValue} required={required}
        min={type === 'number' ? 1 : undefined} max={type === 'number' ? 65535 : undefined} step={type === 'number' ? 1 : undefined} />
    </div>
  )
}

function Activity({ config, status, error }: { config: Settings; status?: DesktopStatus; error: boolean }) {
  const t = useT()
  const worker = config.role === 'worker'
  const caption = error ? t('desktop.unavailable') : status?.message ||
    (!config.enabled ? t('desktop.stopped') : status?.connected
      ? t(worker && !status.registered ? 'desktop.registering' : 'desktop.connected')
      : t('desktop.connecting'))
  if (worker) {
    const tasks = status?.tasks ?? []
    return (
      <div className="flex min-w-0 flex-col gap-4">
        <Panel title={t('desktop.usage')} eyebrow={caption}>
          <ResourceUsage samples={status?.samples ?? []} />
        </Panel>
        <Panel title={t('desktop.tasks')} padded={false}>
          {tasks.length === 0 ? <p className={`${subtitle} px-4 py-3`}>{t('desktop.noTasks')}</p> : (
            <ul className="divide-y divide-(--color-hairline)">
              {tasks.map((task) => (
                <li key={task.id} className={rowClass}>
                  <span className="min-w-0 truncate font-mono" title={task.id}>{task.source_file || task.id}</span>
                  <span className="flex shrink-0 items-center gap-2">
                    <StatusBadge status={task.status} exitCode={task.exit_code} />
                    {task.duration_ms !== undefined && <span className="font-mono text-[11px] text-(--color-ink-muted)">{formatDuration(task.duration_ms)}</span>}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </Panel>
      </div>
    )
  }

  const workers = status?.workers ?? []
  return (
    <Panel title={t('desktop.workers')} eyebrow={caption} padded={false}
      action={config.enabled && (
        <Button asChild size="sm" variant="outline">
          <a href={config.web_console} target="_blank" rel="noreferrer">
            {t('desktop.console')} <ArrowUpRight className="size-3.5" aria-hidden />
          </a>
        </Button>
      )}>
      {workers.length === 0 ? <p className={`${subtitle} px-4 py-3`}>{t('desktop.noWorkers')}</p> : (
        <ul className="divide-y divide-(--color-hairline)">
          {workers.map((machine) => (
            <li key={machine.id} className={rowClass}>
              <span className="flex min-w-0 items-center gap-2">
                <Boxes className="size-4 shrink-0 text-(--color-ink-muted)" aria-hidden />
                <span className="truncate font-mono" title={machine.id}>{machine.id}</span>
              </span>
              <span className={`flex shrink-0 items-center gap-1.5 ${subtitle}`}>
                <StatusDot tone={machine.healthy ? 'success' : 'queued'} />
                {t(machine.healthy ? 'desktop.healthy' : 'desktop.offline')}
              </span>
            </li>
          ))}
        </ul>
      )}
      {config.enabled && (
        <details className="border-t border-(--color-hairline) px-4 py-3 text-[13px]">
          <summary className="cursor-pointer font-medium">{t('desktop.showToken')}</summary>
          <input className={`mt-2 ${fieldClass} font-mono`} aria-label={t('desktop.token')} readOnly value={config.cluster_token} />
        </details>
      )}
    </Panel>
  )
}

createRoot(document.getElementById('root')!).render(
  <QueryClientProvider client={queryClient}><Desktop /></QueryClientProvider>,
)
