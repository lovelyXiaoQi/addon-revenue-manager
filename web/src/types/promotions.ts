import type { Platform, UnixSeconds } from './common'

export type PromotionAccount = { id: number; label: string }

export type PromotionWeek = {
  start_time: UnixSeconds
  permit: boolean
  reason: string
  recent_records: boolean | null
  used: number
  remaining: number | null
}

export type PromotionApplication = {
  application_id: string
  platform: Platform
  item_id: string
  item_name: string
  position_id: string
  position_name: string
  start_time: UnixSeconds
  apply_time: UnixSeconds
  status: string
}

export type PromotionItem = {
  item_id: string
  item_name: string
  status: string
  reject_reason: string
}

export type PromotionSnapshot = {
  account_id: number
  fetched_at: UnixSeconds
  agreement_required: boolean | null
  resource_position: boolean
  weekly_limit: number
  weeks: PromotionWeek[]
  applications: PromotionApplication[]
  items: PromotionItem[]
  preview: PromotionPreview
}

export type Participation = 'priority' | 'rotate' | 'off'
export type WeekScope = 'every' | 'selected' | 'range'
export type WeekText = { week: string; activity: string; update: string }
export type PromotionRule = {
  version: number
  weekly_cap: number
  lead_weeks: number
  weekday: number
  run_time: string
}

export type MaterialDraft = {
  mode: Participation
  feature: string
  activity: string
  update: string
  extra: string
  week_scope: WeekScope
  valid_from: string
  valid_until: string
  overrides: WeekText[]
  image_confirmed: boolean
}

type MaterialKey = {
  component_id: number
  item_id: string
  name: string
  version: number
  updated_at: number
}

export type Crop = { x: number; y: number; width: number; height: number }
export type BannerInfo = { sha256: string; format: 'png' | 'jpeg'; size: number; width: number; height: number }
export type Material = MaterialDraft & MaterialKey & { image?: BannerInfo; source_image?: BannerInfo; crop?: Crop }
export type MaterialSummary = MaterialKey & Pick<MaterialDraft, 'mode' | 'week_scope' | 'valid_from' | 'valid_until'> & {
  has_image: boolean
  image_sha256?: string
  base_ready: boolean
  ready_weeks: string[]
  weeks: string[]
  missing: string[]
}
export type MaterialSave = MaterialDraft & {
  crop?: Crop
  version: number
  item_id: string
  image_action: 'replace' | 'keep' | 'remove'
  image_version: number
}

export type PlanState = 'selected' | 'reserve' | 'applied' | 'skipped' | 'blocked'
export type PlanRow = {
  component_id: number
  item_id: string
  item_name: string
  version: number
  mode: Participation
  last_applied: UnixSeconds
  state: PlanState
  rank: number
  reasons: string[]
}

export type WeekPlan = {
  start_time: UnixSeconds
  run_at: UnixSeconds
  used: number
  capacity: number | null
  selected: number
  reserve: number
  blocked: string
  recent_records: boolean
  rows: PlanRow[]
}

export type PromotionPreview = {
  rule: PromotionRule
  this_start: UnixSeconds
  next_start: UnixSeconds
  plans: WeekPlan[]
}

export type ApplicationTarget = { component_id: number; version: number; start_time: UnixSeconds }
export type SlotTarget = ApplicationTarget & {
  execution_week: UnixSeconds
  slot_ordinal: number
  schedule_revision: number
  scheduled_at: UnixSeconds
  retry_operation_id?: string
}
export type ReviewTarget = ApplicationTarget | SlotTarget | { operation_id: string }

export type ApplicationReview = ApplicationTarget & {
  scheduled_at?: UnixSeconds
  account_id: number
  label: string
  item_id: string
  item_name: string
  feature: string
  activity: string
  update: string
  extra: string
  image_sha256: string
  weekly_cap: number
  used: number
  recent_tip: string
  repeat_tip: string
  expires_at: UnixSeconds
  ticket: string
}

export type ApplicationApproval = {
  ticket: string
  confirmed: boolean
  recent_acknowledged: boolean
  repeat_acknowledged: boolean
}

export type OperationState = 'checking' | 'uploading' | 'submitting' | 'verifying' | 'confirm' | 'unknown' | 'done' | 'failed' | 'cancelled'
export type PromotionOperation = ApplicationTarget & {
  automatic: boolean
  scheduled_at?: UnixSeconds
  id: string
  account_id: number
  item_id: string
  item_name: string
  state: OperationState
  reason: string
  attempt: number
  application_id: string
  receipt_conflict: boolean
  release_at: UnixSeconds
  expires_at: UnixSeconds
  created_at: UnixSeconds
  updated_at: UnixSeconds
  sent_at: UnixSeconds
}

export type OperationAction = 'check' | 'cancel' | 'resolve' | 'match'

export type PromotionGrant = { component_id: number; version: number }
export type ScheduleInput = {
  revision: number
  rule: PromotionRule
  end_time: string
  through: string
  materials: PromotionGrant[]
}

export type ScheduleSlot = PromotionGrant & {
  manual?: boolean
  retryable?: boolean
  sent_at?: UnixSeconds
  execution_week: UnixSeconds
  ordinal: number
  start_time: UnixSeconds
  run_at: UnixSeconds
  end_at: UnixSeconds
  state: OperationState | 'scheduled' | 'missed' | 'skipped'
  reason: string
  operation_id: string
  item_name: string
}

export type WeeklySchedule = ScheduleInput & {
  account_id: number
  enabled: boolean
  reason: string
  approved_at: UnixSeconds
  accept_recent: boolean
  accept_repeat: boolean
  slots: ScheduleSlot[]
}
export type ScheduleReview = {
  account_id: number
  label: string
  recent_tip: string
  repeat_tip: string
  expires_at: UnixSeconds
  slots: ScheduleSlot[]
  dates: { run_at: UnixSeconds; start_time: UnixSeconds; slots: number }[]
  ticket: string
}
export type ScheduleApproval = {
  ticket: string
  confirmed: boolean
  accept_recent: boolean
  accept_repeat: boolean
}
