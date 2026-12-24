import type { Account } from '@/types'
import type { OpenAIAppServerRateLimitBucket, OpenAIAppServerRateLimitWindow, OpenAIQuotaUsage } from '../data/dtos/openAIQuotaDtos'
import type { RateLimitColor, RateLimitDisplayWindow } from './widgets/usageWindowDisplay'

export const quotaNumber = (value: unknown): number | null => {
  if (typeof value !== 'number' && (typeof value !== 'string' || !value.trim())) return null
  const parsed = typeof value === 'number' ? value : Number(value)
  return Number.isFinite(parsed) ? parsed : null
}

const timestamp = (value: unknown) => typeof value === 'string' ? Date.parse(value) || 0 : 0

const sparkID = 'codex_bengalfox'

// 与后端 BuildCodexSparkWindowExtraUpdates 一致：显式计量项优先，绝不借用母账号的主桶。
export function selectQuotaWindows(quota: OpenAIQuotaUsage, isShadow: boolean): OpenAIQuotaUsage {
  if (!isShadow) return quota
  const limit = quota.additional_rate_limits?.find(item => item.metered_feature === sparkID)?.rate_limit
  const bucket = (quota.rate_limits_by_limit_id ?? quota.rateLimitsByLimitId)?.[sparkID]
  return {
    ...quota,
    rate_limit: limit, rateLimit: undefined,
    rate_limits_by_limit_id: !limit && bucket != null ? { [sparkID]: bucket } : undefined,
    rateLimitsByLimitId: undefined,
  }
}

export const readPersistedQuotaSnapshot = (account: Account): OpenAIQuotaUsage | null => {
  const raw = account.extra?.codex_rate_limit_snapshot
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null

  const snapshot = raw as Record<string, unknown>
  const rateLimits = snapshot.rate_limits_by_limit_id ?? snapshot.rateLimitsByLimitId
  const rateLimit = snapshot.rate_limit ?? snapshot.rateLimit
  const hasBuckets = rateLimits && typeof rateLimits === 'object' && !Array.isArray(rateLimits) && Object.keys(rateLimits).length > 0
  const hasLegacyBucket = rateLimit && typeof rateLimit === 'object' && !Array.isArray(rateLimit)
  const additional = Array.isArray(snapshot.additional_rate_limits) ? snapshot.additional_rate_limits : undefined
  if (!hasBuckets && !hasLegacyBucket && !additional?.length) return null

  const fetchedAt = Number(snapshot.fetched_at ?? snapshot.fetchedAt ?? 0)
  const quota: OpenAIQuotaUsage = {
    // 持久化的是额度桶，不是积分查询结果。积分使用独立的 codex_credits_snapshot。
    fetched_at: Number.isFinite(fetchedAt) ? fetchedAt : 0,
    additional_rate_limits: additional,
    rate_limits_by_limit_id: hasBuckets
      ? rateLimits as OpenAIQuotaUsage['rate_limits_by_limit_id']
      : undefined,
    rate_limit: hasLegacyBucket ? rateLimit as OpenAIQuotaUsage['rate_limit'] : undefined
  }
  const selected = selectQuotaWindows(quota, account.parent_account_id != null)
  return selected.rate_limit || selected.rate_limits_by_limit_id ? selected : null
}

export const formatWindowDuration = (minutes: number): string => {
  if (minutes >= 1440 && minutes % 1440 === 0) return `${minutes / 1440}d`
  if (minutes >= 60 && minutes % 60 === 0) return `${minutes / 60}h`
  return `${minutes}m`
}

const formatRawValue = (value: unknown): string => {
  if (typeof value === 'string') return value
  if (typeof value === 'number' || typeof value === 'boolean') return String(value)
  if (value == null) return 'null'
  try {
    return JSON.stringify(value)
  } catch {
    return String(value)
  }
}

const formatRawBucketDetails = (key: string, bucket: OpenAIAppServerRateLimitBucket): string => {
  if (bucket.raw_value !== undefined) return formatRawValue(bucket.raw_value)
  const fields = bucket.raw_fields ?? Object.fromEntries(
    Object.entries(bucket).filter(([field]) => !field.startsWith('raw_'))
  )
  if (fields && Object.keys(fields).length > 0) {
    return Object.entries(fields)
      .map(([field, value]) => `${field}: ${formatRawValue(value)}`)
      .join(', ')
  }
  return `${key}: unparsed bucket`
}

const standardLabel = (minutes: number): '5h' | '7d' | null => {
  if (minutes >= 240 && minutes <= 360) return '5h'
  if (minutes >= 10000 && minutes <= 10160) return '7d'
  return null
}

// 上游用 reset_at == 采样时间表示 0% 且尚未开始新周期；它不是已过期的旧窗口。
function resetTime(used: number, reset: number, observed: number) {
  if (!reset || (used === 0 && Math.floor(reset / 1000) <= Math.floor(observed / 1000))) return null
  return new Date(reset).toJSON()
}

function activeWindows(quota: OpenAIQuotaUsage | null, isShadow: boolean) {
  const windows: RateLimitDisplayWindow[] = []
  if (!quota) return windows
  const colors: RateLimitColor[] = ['indigo', 'emerald', 'purple', 'amber']
  const buckets: Record<string, unknown> = quota.rate_limits_by_limit_id ?? quota.rateLimitsByLimitId ?? {}
  const entries = Object.entries(buckets).filter(([, value]) => value != null)
    .sort(([left], [right]) => left.localeCompare(right))

  const append = (key: string, raw: OpenAIAppServerRateLimitWindow, name: string, color: RateLimitColor) => {
    const usedPercent = quotaNumber(raw.used_percent ?? raw.usedPercent)
    const minutes = quotaNumber(raw.window_duration_mins ?? raw.windowDurationMins)
    const windowDurationMins = Math.round(minutes ?? (quotaNumber(raw.limit_window_seconds) ?? 0) / 60)
    if (usedPercent == null || windowDurationMins <= 0) return
    const relative = quotaNumber(raw.reset_after_seconds)
    const reset = quotaNumber(raw.reset_at ?? raw.resets_at ?? raw.resetsAt) ||
      (relative && quota.fetched_at ? quota.fetched_at + relative : 0)
    const resetsAt = resetTime(usedPercent, reset > 1e12 ? reset : reset * 1000, quota.fetched_at * 1000)
    const label = name ? `${name} ${formatWindowDuration(windowDurationMins)}` :
      standardLabel(windowDurationMins) ?? formatWindowDuration(windowDurationMins)
    if (label === '5h') color = 'indigo'
    if (label === '7d') color = 'emerald'
    windows.push({ key, label, usedPercent, windowDurationMins, resetsAt, color })
  }

  entries.forEach(([key, raw], index) => {
    const bucket = raw && typeof raw === 'object'
      ? raw as OpenAIAppServerRateLimitBucket : { raw_value: raw } as OpenAIAppServerRateLimitBucket
    const id = String(bucket.limit_id ?? bucket.limitId ?? key).trim() || key
    const name = String(bucket.limit_name ?? bucket.limitName ?? id).trim() || id
    const prefix = isShadow || key === 'codex' ? '' : name
    const before = windows.length
    // 早期响应会把唯一的窗口直接平铺在桶上。
    const primary = bucket.primary ?? (!bucket.secondary ? bucket : null)
    if (primary) append(`${key}-primary-0`, primary, prefix, colors[index % colors.length])
    if (bucket.secondary) {
      const offset = primary ? 1 : 0
      append(`${key}-secondary-${offset}`, bucket.secondary, prefix, colors[(index + offset) % colors.length])
    }
    if (windows.length === before) {
      windows.push({
        key: `${key}-raw`, label: name, usedPercent: 0, windowDurationMins: 0, resetsAt: null,
        color: colors[index % colors.length], rawDetails: formatRawBucketDetails(key, bucket),
      })
    }
  })

  // 与后端 codexMainWindowUpdates 一致：旧单桶可能是第一个辅助桶的镜像。
  const legacy = quota.rate_limit ?? quota.rateLimit
  const legacyIsMain = !entries.length || String(legacy?.limit_id ?? legacy?.limitId).toLowerCase() === 'codex'
  if (legacy && buckets.codex == null && legacyIsMain) {
    const primary = legacy.primary_window ?? legacy.primary
    const secondary = legacy.secondary_window ?? legacy.secondary
    if (primary) append('legacy-primary-0', primary, '', colors[0])
    if (secondary) append('legacy-secondary-1', secondary, '', colors[1])
  }
  return windows
}

// 同一账号的 5h 和 7d 可来自不同次响应。只与同一窗口的主动采样比较。
function codexWindowObservation(
  extra: Account['extra'],
  label: '5h' | '7d',
  active?: { observedAt: number; resetsAt: string | null },
) {
  if (!extra) return null
  let key: string = label
  let usedPercent = quotaNumber(extra[`codex_${key}_used_percent`])
  if (!active && usedPercent == null) {
    // 只有规范字段和桶都缺失时，才读取尚未规范化的旧响应头。
    for (const alias of ['primary', 'secondary']) {
      const duration = extra[`codex_${alias}_window_minutes`]
      const minutes = duration === undefined ? (alias === 'primary' ? 10080 : 300) : quotaNumber(duration)
      if (minutes == null || standardLabel(minutes) !== label) continue
      key = alias
      usedPercent = quotaNumber(extra[`codex_${key}_used_percent`])
      if (usedPercent != null) break
    }
  }
  if (usedPercent == null) return null

  const hasWindowTimes = extra.codex_5h_observed_at != null || extra.codex_7d_observed_at != null
  const observedAt = timestamp(hasWindowTimes ? extra[`codex_${label}_observed_at`] : extra.codex_usage_updated_at)
  let reset = timestamp(extra[`codex_${key}_reset_at`])
  if (active) {
    if (observedAt <= active.observedAt) return null
    // 旧数据只有共享时间：只有绝对重置点已跨窗，才能证明这一窗确实更新过。
    if (!hasWindowTimes) {
      const oldReset = timestamp(active.resetsAt)
      if (!oldReset || observedAt < oldReset || reset <= oldReset) return null
    }
  }
  if (!reset && observedAt) {
    const remaining = quotaNumber(extra[`codex_${key}_reset_after_seconds`])
    if (remaining) reset = observedAt + remaining * 1000
  }
  const resetsAt = resetTime(usedPercent, reset, observedAt)
  const windowDurationMins = quotaNumber(extra[`codex_${key}_window_minutes`]) ?? (label === '5h' ? 300 : 10080)
  return { usedPercent, resetsAt, windowDurationMins, observedAt }
}

// 不改动主动快照的 fetched_at，避免单窗更新后挡住另一窗的实时推送。
export function resolveCodexWindows(account: Account, quota = readPersistedQuotaSnapshot(account)) {
  const windows = activeWindows(quota, account.parent_account_id != null)
  const fetchedAt = (quota?.fetched_at ?? 0) * 1000
  let observedAt = windows.length ? fetchedAt : 0
  let passiveCount = 0
  for (const label of ['5h', '7d'] as const) {
    const index = windows.findIndex(window => window.label === label && window.rawDetails == null)
    const current = windows[index]
    const sample = codexWindowObservation(account.extra, label, current && {
      observedAt: fetchedAt, resetsAt: current.resetsAt,
    })
    if (!sample) continue
    const window: RateLimitDisplayWindow = {
      ...sample, label, key: current?.key ?? `codex-${label}`, color: label === '5h' ? 'indigo' : 'emerald',
    }
    if (current) windows[index] = window
    else windows.push(window)
    passiveCount++
    observedAt = Math.max(observedAt, sample.observedAt)
  }
  return { windows, observedAt, passiveCount }
}

// 仅决定是否要重新读取账号状态；是否暂停仍由后端按账号策略判断。
export function quotaBoundaryChanged(account: Account, previous: OpenAIQuotaUsage | undefined, next: OpenAIQuotaUsage) {
  const shadow = account.parent_account_id != null
  const before = resolveCodexWindows(account, previous && selectQuotaWindows(previous, shadow)).windows
  const after = resolveCodexWindows(account, selectQuotaWindows(next, shadow)).windows
  return after.some(window => {
    if (window.label !== '5h' && window.label !== '7d') return false
    const prior = before.find(item => item.label === window.label)
    const full = window.usedPercent >= 100
    return full !== ((prior?.usedPercent ?? 0) >= 100) ||
      (full && window.resetsAt !== prior?.resetsAt)
  })
}
