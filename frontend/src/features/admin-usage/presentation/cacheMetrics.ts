import type { CacheBucket, CacheFilters } from '../data/datasources/adminUsageDatasource'
import type { CacheRoute, CacheTransport } from '../data/dtos/cacheDiagnostic'

export const cacheFilterKeys = [
  'cache_route', 'cache_input', 'cache_transport', 'cache_key_source', 'cache_conversation', 'cache_mode',
  'cache_upstream_model',
] as const satisfies readonly (keyof CacheFilters)[]

export function hasCacheFilters(filters: CacheFilters) {
  return cacheFilterKeys.some(key => !!filters[key])
}

export function cacheRouteLabels(t: (key: string) => string): Record<CacheRoute, string> {
  return {
    native_chat: t('usage.analysis.routes.native_chat'),
    native_responses: t('usage.analysis.routes.native_responses'),
    siwc_chat: t('usage.analysis.routes.siwc_chat'),
    siwc_responses: t('usage.analysis.routes.siwc_responses'),
  }
}

export function cacheHitRate(cacheRead: number, totalInput: number): number | null {
  return totalInput > 0 ? 100 * cacheRead / totalInput : null
}

export function formatCacheRate(rate: number | null): string {
  return rate === null ? '—' : `${rate.toFixed(2)}%`
}

export const routeColors: Record<CacheRoute, string> = {
  native_chat: '#3b82f6',
  native_responses: '#0d9488',
  siwc_chat: '#d97706',
  siwc_responses: '#8b5cf6',
}

function sum(rows: CacheBucket[]) {
  let requests = 0, input = 0, read = 0
  let historical = 0, missing = 0
  let dispatched = 0, identified = 0, firstTokenMs = 0, firstTokenSamples = 0
  for (const row of rows) {
    requests += row.requests
    historical += row.historical_requests
    missing += row.missing_requests
    input += row.total_input
    read += row.cache_read
    dispatched += row.dispatch_requests
    identified += row.identified_requests
    firstTokenMs += row.first_token_ms_sum
    firstTokenSamples += row.first_token_samples
  }
  // 命中率按 Token 加权，覆盖率按有观测能力的请求数计算，历史记录只参与前者。
  const reported = requests - historical
  const eligible = reported + missing
  return {
    requests, input, read, missed: input - read, rate: cacheHitRate(read, input),
    historical, reported, eligible, coverage: cacheHitRate(reported, eligible),
    dispatched, dispatchRate: cacheHitRate(dispatched, eligible),
    identified, identifiedRate: cacheHitRate(identified, eligible),
    firstTokenSamples, firstTokenMean: firstTokenSamples ? firstTokenMs / firstTokenSamples : null,
  }
}

// 先汇总 Token 再求比率；没有请求的时段保留空点，不填成 0%。
export function summarizeCache(buckets: CacheBucket[], granularity: 'hour' | 'day') {
  const totals = sum(buckets)
  function distribution(route: CacheRoute, rows: CacheBucket[], transport?: CacheTransport) {
    const stats = sum(rows)
    return { route, transport, id: route + ':' + (transport ?? ''), ...stats,
      share: stats.requests ? cacheHitRate(stats.missed, totals.missed) : null }
  }
  const transports: ReturnType<typeof distribution>[] = []
  const routes = (Object.keys(routeColors) as CacheRoute[]).flatMap(route => {
    const rows = buckets.filter(b => b.route === route)
    if (!rows.length) return []
    // 同一路径下再拆传输方式。旧记录的未知出口单列，不按账号配置补成 HTTP。
    for (const protocol of new Set(rows.map(row => row.transport))) {
      transports.push(distribution(route, rows.filter(row => row.transport === protocol), protocol))
    }
    return [distribution(route, rows)]
  })
  const byTime = new Map<number, CacheBucket[]>()
  let first = Infinity, last = -Infinity
  for (const bucket of buckets) {
    const time = Date.parse(bucket.time)
    first = Math.min(first, time)
    last = Math.max(last, time)
    const entries = byTime.get(time)
    if (entries) entries.push(bucket)
    else byTime.set(time, [bucket])
  }
  const periods = []
  // API 按浏览器时区分桶；按自然日而非固定 24 小时推进，跨夏令时不丢天。
  for (const cursor = new Date(first); cursor.getTime() <= last;) {
    const time = cursor.getTime()
    const rows = byTime.get(time) ?? []
    const siwc = rows.filter(b => b.route === 'siwc_chat' || b.route === 'siwc_responses')
    const rates = routes.map(({ route }) => sum(rows.filter(b => b.route === route)).rate)
    const stats = sum(rows)
    if (granularity === 'hour') cursor.setTime(time + 3_600_000)
    else cursor.setDate(cursor.getDate() + 1)
    periods.push({
      time, end: cursor.getTime(), requests: stats.requests, coverage: stats.coverage, rates: [stats.rate, ...rates],
      siwcRequests: sum(siwc).requests,
      siwcLong: siwc.reduce((total, row) => total + row.long_requests, 0),
    })
  }
  return { totals, routes, transports, periods }
}
