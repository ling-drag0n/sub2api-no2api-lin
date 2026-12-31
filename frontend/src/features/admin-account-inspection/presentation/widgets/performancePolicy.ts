import type { AccountPerformancePolicy, PerformanceBounds } from '../../data/dtos/accountInspectionDtos'

export const performanceMetrics = [
  { key: 'tps', weight: 'tps_weight' },
  { key: 'ttft_ms', weight: 'ttft_weight' },
  { key: 'cache_percent', weight: 'cache_weight' },
  { key: 'quality_error_percent', weight: 'quality_weight' },
  { key: 'http_error_percent', weight: 'http_error_weight' },
  { key: 'ws_disconnect_percent', weight: 'ws_disconnect_weight' },
] as const

export type MetricKey = (typeof performanceMetrics)[number]['key']

// 旧快照可能完全没有策略；边界留空表示不检查，0 是有效阈值。
export function performanceDraft(saved?: Partial<AccountPerformancePolicy> | null): AccountPerformancePolicy {
  const bounds = (value?: PerformanceBounds) => ({ min: value?.min ?? null, max: value?.max ?? null })
  return {
    enabled: false,
    auto_disable: false,
    window_minutes: 60,
    min_samples: 5,
    scheduling_enabled: false,
    tps_weight: 0,
    ttft_weight: 0,
    cache_weight: 0,
    quality_weight: 0,
    http_error_weight: 0,
    ws_disconnect_weight: 0,
    target_tps: 30,
    target_ttft_ms: 10_000,
    ...saved,
    tps: bounds(saved?.tps),
    ttft_ms: bounds(saved?.ttft_ms),
    cache_percent: bounds(saved?.cache_percent),
    quality_error_percent: bounds(saved?.quality_error_percent),
    http_error_percent: bounds(saved?.http_error_percent),
    ws_disconnect_percent: bounds(saved?.ws_disconnect_percent),
  }
}

export function performanceError(policy: AccountPerformancePolicy) {
  if (!Number.isInteger(policy.window_minutes) || policy.window_minutes < 1 || policy.window_minutes > 1440) return 'window'
  if (!Number.isInteger(policy.min_samples) || policy.min_samples < 1 || policy.min_samples > 10_000) return 'samples'
  if ([policy.target_tps, policy.target_ttft_ms].some(value => !Number.isFinite(value) || value <= 0)) return 'targets'
  let hasThreshold = false
  let hasWeight = false
  for (const { key, weight } of performanceMetrics) {
    const { min, max } = policy[key]
    const limit = key.endsWith('_percent') ? 100 : Infinity
    if ([min, max].some(value => value !== null && (!Number.isFinite(value) || value < 0 || value > limit))) return 'bounds'
    if (min !== null && max !== null && min > max) return 'order'
    if (!Number.isFinite(policy[weight]) || policy[weight] < 0 || policy[weight] > 100) return 'weights'
    hasThreshold ||= min !== null || max !== null
    hasWeight ||= policy[weight] > 0
  }
  if (policy.enabled && !hasThreshold) return 'missingThreshold'
  if (policy.scheduling_enabled && !hasWeight) return 'missingWeight'
  return null
}
