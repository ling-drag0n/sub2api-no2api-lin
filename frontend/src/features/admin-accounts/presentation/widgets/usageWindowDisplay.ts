export type RateLimitColor = 'indigo' | 'emerald' | 'purple' | 'amber'

export interface RateLimitDisplayWindow {
  key: string
  label: string
  usedPercent: number
  windowDurationMins: number
  resetsAt: string | null
  color: RateLimitColor
  rawDetails?: string
}

/**
 * Keep the normal 5h/7d windows at the top of the usage cell. Unknown and
 * provider-specific buckets remain available to the details section.
 */
export function selectMainRateLimitWindows(
  windows: RateLimitDisplayWindow[],
): RateLimitDisplayWindow[] {
  const parsed = windows.filter(window => window.rawDetails == null)
  const standard = parsed.filter(window => window.label === '5h' || window.label === '7d')
  return (standard.length ? standard : parsed)
    .sort((left, right) => left.windowDurationMins - right.windowDurationMins)
    .slice(0, 2)
}
