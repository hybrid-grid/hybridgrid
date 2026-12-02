import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useRealtimeStore } from '@/store/useRealtimeStore'
import { useUsageStore } from '@/store/useUsageStore'
import { ApiError, api } from './api'
import type { DataGroupId, RuntimeSettingsUpdate } from './types'

export const queryKeys = {
  stats: ['stats'] as const,
  workers: ['workers'] as const,
  tasks: (limit?: number) => ['tasks', limit ?? null] as const,
  builds: ['builds'] as const,
  build: (id: string) => ['builds', id] as const,
  console: (taskId: string) => ['console', taskId] as const,
  // Under ['builds', id] so the live socket's ['builds'] invalidation refreshes it.
  artifacts: (buildId: string) => ['builds', buildId, 'artifacts'] as const,
  dataInfo: ['admin', 'data'] as const,
  runtimeSettings: ['admin', 'runtime-settings'] as const,
}

export function useRuntimeSettings() {
  return useQuery({
    queryKey: queryKeys.runtimeSettings,
    queryFn: api.runtimeSettings,
  })
}

export function useSaveRuntimeSettings() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (settings: RuntimeSettingsUpdate) => api.setRuntimeSettings(settings),
    onSuccess: (settings) => {
      queryClient.setQueryData(queryKeys.runtimeSettings, settings)
      void queryClient.invalidateQueries({ queryKey: queryKeys.dataInfo })
      void queryClient.invalidateQueries({ queryKey: queryKeys.stats })
    },
  })
}

export function useDataInfo() {
  return useQuery({
    queryKey: queryKeys.dataInfo,
    queryFn: api.dataInfo,
    refetchInterval: 10000,
  })
}

/**
 * Forgets everything the dashboard shows after stored data was deleted,
 * here or in another tab (the "data_reset" socket frame): cached queries,
 * the live event log, trend samples and usage charts.
 */
export function useForgetDashboardData() {
  const queryClient = useQueryClient()
  return () => {
    useRealtimeStore.getState().resetData()
    useUsageStore.getState().reset()
    void queryClient.invalidateQueries()
  }
}

export function useResetData() {
  const forget = useForgetDashboardData()
  return useMutation({
    mutationFn: ({ groups, confirm }: { groups: DataGroupId[]; confirm: string }) => api.resetData(groups, confirm),
    onSuccess: forget,
  })
}

export function useStats() {
  return useQuery({
    queryKey: queryKeys.stats,
    queryFn: api.stats,
    refetchInterval: 8000,
  })
}

export function useWorkers() {
  return useQuery({
    queryKey: queryKeys.workers,
    queryFn: api.workers,
    refetchInterval: 5000,
  })
}

export function useTasks(limit?: number) {
  return useQuery({
    queryKey: queryKeys.tasks(limit),
    queryFn: () => api.tasks(limit),
    refetchInterval: 6000,
  })
}

export function useBuilds() {
  return useQuery({
    queryKey: queryKeys.builds,
    queryFn: api.builds,
    refetchInterval: 6000,
  })
}

export function useBuildDetail(id: string | undefined) {
  return useQuery({
    queryKey: queryKeys.build(id ?? ''),
    queryFn: () => api.build(id as string),
    enabled: Boolean(id),
    refetchInterval: 5000,
  })
}

export function useArtifacts(buildId: string | undefined) {
  return useQuery({
    queryKey: queryKeys.artifacts(buildId ?? ''),
    queryFn: () => api.artifacts(buildId as string),
    enabled: Boolean(buildId),
    refetchInterval: 15_000,
    // 503 means the coordinator runs without an artifact store: not worth retrying.
    retry: (count, error) => !(error instanceof ApiError && error.status === 503) && count < 2,
  })
}

export function useConsole(taskId: string | undefined) {
  return useQuery({
    queryKey: queryKeys.console(taskId ?? ''),
    queryFn: () => api.console(taskId as string),
    enabled: Boolean(taskId),
    refetchInterval: 4000,
  })
}

/**
 * Deep task window for the Tasks, Failures, Cache and worker pages. The
 * coordinator retains up to 20k tasks; 2k keeps the payload reasonable
 * while covering many builds. Polled slower than the overview window.
 */
export const TASK_HISTORY_LIMIT = 2000

export function useTaskHistory() {
  return useQuery({
    queryKey: queryKeys.tasks(TASK_HISTORY_LIMIT),
    queryFn: () => api.tasks(TASK_HISTORY_LIMIT),
    refetchInterval: 10_000,
  })
}
