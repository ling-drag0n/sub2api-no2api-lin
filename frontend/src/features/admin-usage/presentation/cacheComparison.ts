import type { AdminUsageLog } from '@/types'
import type { CacheDiagnostic, CacheTransport } from '../data/dtos/cacheDiagnostic'
import { cacheHitRate } from './cacheMetrics'

export type ObservedUsage = AdminUsageLog & { cache_diagnostic: CacheDiagnostic }

export const transportLabels: Record<CacheTransport, string> = {
  http_http: 'HTTP → HTTP',
  http_ws: 'HTTP → WS',
  ws_http: 'WS → HTTP',
  ws_ws: 'WS → WS',
}

export function transportLabel(transport?: CacheTransport) {
  return transport && transportLabels[transport]
}

// 老快照缺少 identified；没有匹配记录也不能反推是首轮。
export function noPreviousKey({ identified }: CacheDiagnostic) {
  if (identified == null) return 'usage.cacheDiagnostic.noPrevious'
  return identified ? 'usage.cacheDiagnostic.noMatch' : 'usage.cacheDiagnostic.noConversation'
}

function reportedRead(state: CacheDiagnostic['state'], read: number) {
  return state === 'hit' || state === 'zero' ? read : null
}

// 历史记录保留原始读量；已采集但上游未报告的读量不等于零。
export function observedCacheRead(log: AdminUsageLog): number | null {
  return log.cache_diagnostic
    ? reportedRead(log.cache_diagnostic.state, log.cache_read_tokens)
    : log.cache_read_tokens
}

// 与缓存分析 SQL 使用同一时钟和样本条件，不回退到上游首字。
export function cacheLocalFirstTokenMs(log: AdminUsageLog): number | null {
  const { local_first_token_ms: ms, local_duration_ms: duration } = log
  return ms != null && ms >= 0 && (duration == null || ms <= duration) ? ms : null
}

function turn(total: number, read: number | null) {
  if (read === null || total <= 0) return { total, read, rate: null, missed: null }
  return { total, read, rate: cacheHitRate(read, total), missed: total - read }
}

export function compareCache(row: ObservedUsage) {
  const { previous } = row.cache_diagnostic
  const total = row.input_tokens + row.cache_read_tokens + row.cache_creation_tokens
  const current = turn(total, observedCacheRead(row))
  const prior = previous && turn(previous.total_input, reportedRead(previous.state, previous.cache_read))
  const delta = prior?.missed != null && current.missed != null ? current.missed - prior.missed : null
  const dropped = current.rate != null && (current.rate === 0 || (prior?.rate != null && current.rate < prior.rate))
  return { current, prior, delta, dropped }
}
