import { describe, expect, it } from 'vitest'
import { buildPageState } from './buildView'

const settled = { buildLoading: false, hasBuild: false, artifactsLoading: false, artifactCount: 0 }

describe('buildPageState', () => {
  it('shows the full page whenever the build record exists', () => {
    expect(buildPageState({ ...settled, hasBuild: true })).toBe('full')
    expect(buildPageState({ ...settled, hasBuild: true, artifactsLoading: true })).toBe('full')
  })

  it('keeps artifacts reachable when the build has no task records', () => {
    expect(buildPageState({ ...settled, artifactCount: 2 })).toBe('artifactsOnly')
  })

  it('reports not found only when neither a build nor artifacts exist', () => {
    expect(buildPageState(settled)).toBe('notFound')
  })

  it('waits for both queries before declaring a missing build', () => {
    expect(buildPageState({ ...settled, buildLoading: true })).toBe('loading')
    expect(buildPageState({ ...settled, artifactsLoading: true })).toBe('loading')
  })
})
