import type {
  ArtifactsResponse,
  BuildDetail,
  BuildsResponse,
  WorkerUsageResponse,
  ConsoleOutput,
  DataGroupId,
  DataInfo,
  RuntimeSettings,
  RuntimeSettingsUpdate,
  Stats,
  TasksResponse,
  WorkersResponse,
} from './types'

/** A non-2xx API response; status lets callers tell "disabled" (503) from failure. */
export class ApiError extends Error {
  readonly status: number

  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

async function postJSON<T>(path: string, body: unknown): Promise<T> {
  const res = await fetch(path, {
    method: 'POST',
    headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
  if (!res.ok) {
    const text = await res.text().catch(() => '')
    throw new ApiError(res.status, text.trim() || `${res.status} ${res.statusText}`)
  }
  return (await res.json()) as T
}

async function getJSON<T>(path: string): Promise<T> {
  const res = await fetch(path, { headers: { Accept: 'application/json' } })
  if (!res.ok) {
    const body = await res.text().catch(() => '')
    throw new ApiError(res.status, `${res.status} ${res.statusText}${body ? `: ${body}` : ''}`)
  }
  return (await res.json()) as T
}

export const api = {
  stats: (): Promise<Stats> => getJSON<Stats>('/api/v1/stats'),
  workerJoin: () => getJSON<{ addresses: string[] }>('/api/v1/worker-join'),
  workers: (): Promise<WorkersResponse> => getJSON<WorkersResponse>('/api/v1/workers'),
  workerUsage: (): Promise<WorkerUsageResponse> => getJSON<WorkerUsageResponse>('/api/v1/workers/usage'),
  tasks: (limit?: number): Promise<TasksResponse> =>
    getJSON<TasksResponse>(`/api/v1/tasks${limit ? `?limit=${limit}` : ''}`),
  builds: (): Promise<BuildsResponse> => getJSON<BuildsResponse>('/api/v1/builds'),
  build: (id: string): Promise<BuildDetail> =>
    getJSON<BuildDetail>(`/api/v1/builds/${encodeURIComponent(id)}`),
  console: (taskId: string): Promise<ConsoleOutput> =>
    getJSON<ConsoleOutput>(`/api/v1/tasks/${encodeURIComponent(taskId)}/console`),
  artifacts: (buildId: string): Promise<ArtifactsResponse> =>
    getJSON<ArtifactsResponse>(`/api/v1/builds/${encodeURIComponent(buildId)}/artifacts`),
  runtimeSettings: () => getJSON<RuntimeSettings>('/api/v1/admin/runtime-settings'),
  setRuntimeSettings: (settings: RuntimeSettingsUpdate) =>
    postJSON<RuntimeSettings>('/api/v1/admin/runtime-settings', settings),
  dataInfo: (): Promise<DataInfo> => getJSON<DataInfo>('/api/v1/admin/data'),
  /** Deletes the named groups; the server requires confirm === "RESET". */
  resetData: (groups: DataGroupId[], confirm: string): Promise<{ groups: DataGroupId[] }> =>
    postJSON('/api/v1/admin/reset', { groups, confirm }),
}

/** Direct download URL for one stored artifact (served as an attachment). */
export function artifactURL(buildId: string, name: string): string {
  return `/api/v1/builds/${encodeURIComponent(buildId)}/artifacts/${encodeURIComponent(name)}`
}

export function wsURL(): string {
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
  return `${proto}//${window.location.host}/ws`
}
