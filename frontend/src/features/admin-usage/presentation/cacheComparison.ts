import type { AdminUsageLog } from '@/types'
import type { CacheDiagnostic, CacheTransport } from '../data/dtos/cacheDiagnostic'
import { cacheHitRate } from './cacheMetrics'

export type ObservedUsage = AdminUsageLog & { cache_diagnostic: CacheDiagnostic }

const transportLabels: Record<CacheTransport, string> = {
  http_http: 'HTTP → HTTP',
  http_ws: 'HTTP → WS',
  ws_http: 'WS → HTTP',
  ws_ws: 'WS → WS',
}

export function transportLabel(transport?: CacheTransport) {
  return transport && transportLabels[transport]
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
