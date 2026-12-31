export interface PerformanceBounds {
  min: number | null
  max: number | null
}

export interface AccountPerformancePolicy {
  window_minutes: number
  min_samples: number
  enabled: boolean
  auto_disable: boolean
  tps: PerformanceBounds
  ttft_ms: PerformanceBounds
  cache_percent: PerformanceBounds
  quality_error_percent: PerformanceBounds
  http_error_percent: PerformanceBounds
  ws_disconnect_percent: PerformanceBounds
  scheduling_enabled: boolean
  tps_weight: number
  ttft_weight: number
  cache_weight: number
  quality_weight: number
  http_error_weight: number
  ws_disconnect_weight: number
  target_tps: number
  target_ttft_ms: number
}

export interface AccountInspectionPerformance {
  window_minutes: number
  avg_tps?: number | null
  avg_ttft_ms?: number | null
  avg_cache_hit_rate?: number | null
  tps_samples: number
  ttft_samples: number
  cache_samples: number
  quality_window?: { wrong: number; total: number } | null
  transport?: {
    http_responses: number
    http_errors: number
    ws_turns: number
    ws_disconnects: number
  } | null
}

export interface AccountInspectionSettings {
  performance?: AccountPerformancePolicy | null
  enabled: boolean
  interval_minutes: number
  auto_disable: boolean
  lookback_minutes: number
  min_requests: number
  ttft_threshold_ms: number
  success_rate_threshold: number
  oauth_quota_check_enabled: boolean
  api_key_quota_check_enabled: boolean
  api_key_min_cache_hit_rate: number
  api_key_max_rate_multiplier: number
  api_key_min_remaining_quota: number
}

export interface AccountInspectionSummary {
  inspected: number
  healthy: number
  flagged: number
  disabled: number
  enabled?: number
  already_disabled: number
  oauth_accounts: number
  api_key_accounts: number
  quota_usage_distribution?: AccountInspectionQuotaDistribution
}

export interface AccountInspectionQuotaBucket {
  key: '0_20' | '20_40' | '40_70' | '70_90' | '90_100' | 'over_100' | string
  min_percent: number
  max_percent?: number | null
  count: number
}

export interface AccountInspectionQuotaDistribution {
  average_used_percent?: number | null
  measured_accounts: number
  unknown_accounts: number
  buckets: AccountInspectionQuotaBucket[]
}

export interface AccountInspectionRun {
  run_id?: string
  status: 'idle' | 'running' | 'succeeded' | 'failed' | string
  trigger?: 'manual' | 'scheduled' | string
  started_at?: string | null
  completed_at?: string | null
  next_run_at?: string | null
  summary: AccountInspectionSummary
  error?: string
  results_truncated?: boolean
}

export type AccountInspectionAction = 'none' | 'reported' | 'disabled' | 'already_disabled' | 'enabled' | 'error' | string

export interface AccountInspectionHealth {
  successful_requests: number
  failed_requests: number
  avg_first_token_ms?: number | null
}

export interface AccountInspectionResult {
  performance?: AccountInspectionPerformance | null
  account_id: number
  name: string
  platform: string
  type: 'oauth' | 'apikey' | 'bedrock' | string
  status: 'healthy' | 'flagged' | 'unknown' | string
  schedulable: boolean
  action: AccountInspectionAction
  reasons: string[]
  total_requests: number
  successful_requests: number
  success_rate?: number | null
  avg_first_token_ms?: number | null
  health?: AccountInspectionHealth | null
  cache_hit_rate?: number | null
  cache_read_tokens?: number
  cache_creation_tokens?: number
  rate_multiplier?: number | null
  remaining_quota?: number | null
  remaining_quota_dimension?: string
  quota_unlimited?: boolean
  quota_used_percent?: number | null
  quota_usage_dimension?: string
  observed_at: string
}

export interface AccountInspectionPage {
  items: AccountInspectionResult[]
  total: number
  page: number
  page_size: number
  pages: number
}

export interface AccountInspectionOverview {
  settings: AccountInspectionSettings
  run: AccountInspectionRun
  results: AccountInspectionPage
}

export interface AccountInspectionQuery {
  page?: number
  page_size?: number
  status?: 'all' | 'flagged' | 'healthy' | 'disabled' | string
  type?: 'all' | 'oauth' | 'apikey' | 'bedrock' | string
  search?: string
}
