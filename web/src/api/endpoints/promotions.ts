import { apiFetch, withReauth } from '@/api/http'
import { sampleForbidden, sampleRequireStepUp, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import { exampleAccounts, exampleBanner, exampleLibrary, exampleMaterial, examplePromotions, exampleOperations, exampleReview, exampleSubmit, exampleAction, saveExampleMaterial, saveExampleRule } from '@/fixtures/promotions'
import type { ApplicationApproval, ApplicationReview, Material, MaterialSave, MaterialSummary, OperationAction, PromotionAccount, PromotionOperation, PromotionRule, PromotionSnapshot, ReviewTarget } from '@/types/promotions'

function sample<T>(read: () => T, scope: 'view' | 'edit' | 'accounts' | 'all' | 'apply' = 'view') {
  return sampleResponse(() => {
    const p = sampleViewer().permissions
    const canEdit = p.scope('promotions.materials') !== 'none'
    if (scope === 'apply' && !p.hasAll('promotions.view', 'promotions.apply')) sampleForbidden()
    if ((scope === 'view' && !p.has('promotions.view')) || (scope === 'edit' && !canEdit)
      || (scope === 'all' && !p.has('promotions.materials.all')) || (scope === 'accounts' && !canEdit && !p.has('promotions.view'))) sampleForbidden()
    return read()
  })
}

export function fetchPromotionAccounts(signal?: AbortSignal) {
  if (import.meta.env.DEV && !usesBackendAuth()) return sample(() => exampleAccounts, 'accounts')
  return apiFetch<PromotionAccount[]>('/api/promotions/accounts', { signal })
}

export function fetchPromotions(id: number, signal?: AbortSignal, recent = false) {
  if (import.meta.env.DEV && !usesBackendAuth()) return sample(() => examplePromotions(id))
  return apiFetch<PromotionSnapshot>('/api/promotions/' + id, { signal, query: { prefer_recent: recent } })
}

const materials = (id: number) => '/api/promotions/' + id + '/materials'

export function fetchMaterials(id: number, signal?: AbortSignal) {
  if (import.meta.env.DEV && !usesBackendAuth()) return sample(() => exampleLibrary(id), 'edit')
  return apiFetch<MaterialSummary[]>(materials(id), { signal })
}

export function fetchMaterial(id: number, component: number, version = 0, signal?: AbortSignal) {
  if (import.meta.env.DEV && !usesBackendAuth()) return sample(() => exampleMaterial(id, component, version), 'edit')
  return apiFetch<Material>(materials(id) + '/' + component, { query: { version }, signal })
}

/**
 * 素材的宣传图：成图，original 时是裁剪用的源图（没有源图时也是成图）。sha256 是给出的那张图的 SHA-256，地址带上前 12 位（v）
 * 就能长期缓存；换了图地址就变。
 */
export function bannerUrl(id: number, component: number, version: number, sha256: string, original = false) {
  if (import.meta.env.DEV && !usesBackendAuth()) return exampleBanner(id, component, version, original)
  return materials(id) + '/' + component + '/image?version=' + version + '&v=' + sha256.slice(0, 12) + (original ? '&original=true' : '')
}

export function saveMaterial(id: number, component: number, input: MaterialSave, image?: { file: File; url: string; width: number; height: number }) {
  if (import.meta.env.DEV && !usesBackendAuth()) return sample(() => saveExampleMaterial(id, component, input, image), 'edit')
  const form = new FormData()
  form.append('material', JSON.stringify(input))
  if (image) form.append('image', image.file)
  return apiFetch<Material>(materials(id) + '/' + component, { method: 'PUT', form })
}

export function savePromotionRule(id: number, input: PromotionRule) {
  if (import.meta.env.DEV && !usesBackendAuth()) return sample(() => saveExampleRule(id, input), 'all')
  return apiFetch<PromotionRule>('/api/promotions/' + id + '/rule', { method: 'PUT', body: input })
}

const operations = (account: number) => '/api/promotions/' + account + '/applications'

export function fetchPromotionOperations(account: number, signal?: AbortSignal) {
  if (import.meta.env.DEV && !usesBackendAuth()) return sample(() => exampleOperations(account), 'apply')
  return apiFetch<PromotionOperation[]>(operations(account), { signal })
}

export function fetchApplicationReview(account: number, target: ReviewTarget, signal?: AbortSignal) {
  if (import.meta.env.DEV && !usesBackendAuth()) return sample(() => exampleReview(account, target), 'apply')
  if ('operation_id' in target) return apiFetch<ApplicationReview>(operations(account) + '/' + target.operation_id + '/review', { signal })
  return apiFetch<ApplicationReview>(operations(account) + '/review', { query: target, signal })
}

/** 核对单里那一版的成图（核对单只给它的 SHA-256，图另取、长期缓存）。 */
export function applicationImage(review: ApplicationReview) {
  if (import.meta.env.DEV && !usesBackendAuth()) return exampleBanner(review.account_id, review.component_id, review.version)
  return operations(review.account_id) + '/image?component_id=' + review.component_id + '&version=' + review.version + '&v=' + review.image_sha256.slice(0, 12)
}

export function submitPromotion(account: number, input: ApplicationApproval) {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sample(() => {
    sampleRequireStepUp()
    return exampleSubmit(account, input)
  }, 'apply'))
  return apiFetch<PromotionOperation>(operations(account), { method: 'POST', body: input })
}

export function promotionAction(account: number, id: string, action: OperationAction, receipt = '') {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sample(() => {
    if (action !== 'check') sampleRequireStepUp()
    return exampleAction(account, id, action)
  }, 'apply'))
  return apiFetch<PromotionOperation>(operations(account) + '/' + id + '/' + (action === 'match' ? 'resolve' : action), {
    method: 'POST', body: action === 'match' ? { confirmed_not_applied: false, application_id: receipt }
      : action === 'resolve' ? { confirmed_not_applied: true } : undefined,
  })
}
