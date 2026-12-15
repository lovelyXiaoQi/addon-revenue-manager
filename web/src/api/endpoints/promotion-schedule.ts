import { apiFetch, withReauth } from '@/api/http'
import { sampleForbidden, sampleRequireStepUp, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import { demoEnable, demoPause, demoReview, demoSchedule } from '@/fixtures/promotion-schedule'
import type { ScheduleApproval, ScheduleInput, ScheduleReview, WeeklySchedule } from '@/types/promotions'

const path = (account: number) => '/api/promotions/' + account + '/schedule'

function demo<T>(run: () => T, action: 'read' | 'review' | 'enable' | 'pause') {
  return sampleResponse(() => {
    const p = sampleViewer().permissions
    if (!p.has('promotions.view') || (action !== 'read' && !p.has('promotions.schedule'))) sampleForbidden()
    if ((action === 'review' || action === 'enable') && !p.hasAll('promotions.apply', 'promotions.materials.all')) sampleForbidden()
    if (action === 'enable') sampleRequireStepUp()
    return run()
  })
}

export function fetchSchedule(account: number, signal?: AbortSignal) {
  if (import.meta.env.DEV && !usesBackendAuth()) return demo(() => demoSchedule(account), 'read')
  return apiFetch<WeeklySchedule>(path(account), { signal })
}

export function reviewSchedule(account: number, input: ScheduleInput) {
  if (import.meta.env.DEV && !usesBackendAuth()) return demo(() => demoReview(account, input), 'review')
  return apiFetch<ScheduleReview>(path(account) + '/review', { method: 'POST', body: input })
}

export function enableSchedule(account: number, input: ScheduleApproval) {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => demo(() => demoEnable(account, input), 'enable'))
  return apiFetch<WeeklySchedule>(path(account), { method: 'PUT', body: input })
}

export function pauseSchedule(account: number, all: boolean) {
  if (import.meta.env.DEV && !usesBackendAuth()) return demo(() => demoPause(account, all), 'pause')
  if (all) return apiFetch<boolean>('/api/promotions/schedules/pause', { method: 'POST' })
  return apiFetch<WeeklySchedule>(path(account) + '/pause', { method: 'POST' })
}
