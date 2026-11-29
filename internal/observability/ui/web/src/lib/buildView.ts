/** What the build page can show for a build ID. */
export type BuildPageState = 'loading' | 'full' | 'artifactsOnly' | 'notFound'

interface BuildPageInputs {
  /** The build record query is still in flight. */
  buildLoading: boolean
  /** The coordinator has a build record (task events) for this ID. */
  hasBuild: boolean
  /** The artifacts query is still in flight. */
  artifactsLoading: boolean
  /** Number of artifacts stored under this ID. */
  artifactCount: number
}

/**
 * Decides which view the build page renders. A build with no task records
 * (e.g. artifacts uploaded for an ID the coordinator never saw tasks for)
 * still shows its artifacts instead of a bare "not found".
 */
export function buildPageState({ buildLoading, hasBuild, artifactsLoading, artifactCount }: BuildPageInputs): BuildPageState {
  if (hasBuild) return 'full'
  if (buildLoading || artifactsLoading) return 'loading'
  return artifactCount > 0 ? 'artifactsOnly' : 'notFound'
}
