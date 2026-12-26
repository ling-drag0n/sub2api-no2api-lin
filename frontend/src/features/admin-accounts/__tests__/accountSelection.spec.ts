import { describe, expect, it, vi } from 'vitest'

import { accountMatchesFilters, fetchAllAccountIds } from '@/features/admin-accounts/presentation/composables/accountSelection'
import { mergeRuntimeFields } from '@/features/admin-accounts/presentation/accountListTransforms'
import { resolveCodexWindows } from '@/features/admin-accounts/presentation/codexWindowObservation'
import type { Account } from '@/types'

describe('fetchAllAccountIds', () => {
  it('loads all pages using the same lightweight filter snapshot', async () => {
    const fetchPage = vi.fn(async (page: number, pageSize: number) => {
      const start = (page - 1) * pageSize + 1
      const end = Math.min(page * pageSize, 2505)
      return {
        items: Array.from({ length: end - start + 1 }, (_, index) => ({ id: start + index })),
        total: 2505,
        pages: 3
      }
    })

    const filters = { platform: 'grok', status: 'active', search: 'example' }
    const ids = await fetchAllAccountIds(fetchPage, filters)

    expect(ids).toHaveLength(2505)
    expect(fetchPage).toHaveBeenCalledTimes(3)
    expect(fetchPage).toHaveBeenNthCalledWith(1, 1, 1000, {
      ...filters,
      lite: '1',
      include_scheduler_score: '0'
    })
  })

  it('rejects incomplete or duplicated results', async () => {
    const fetchPage = vi.fn().mockResolvedValue({
      items: [{ id: 1 }, { id: 1 }],
      total: 2,
      pages: 1
    })

    await expect(fetchAllAccountIds(fetchPage, {})).rejects.toThrow('incomplete')
  })

  it('propagates a later page failure', async () => {
    const fetchPage = vi.fn()
      .mockResolvedValueOnce({
        items: Array.from({ length: 1000 }, (_, index) => ({ id: index + 1 })),
        total: 1001,
        pages: 2
      })
      .mockRejectedValueOnce(new Error('page 2 failed'))

    await expect(fetchAllAccountIds(fetchPage, { group: '7' })).rejects.toThrow('page 2 failed')
  })
})

describe('accountMatchesFilters', () => {

  it('applies BPS enabled/disabled only to eligible OAuth accounts and honours explicit false', () => {
    const base = { id: 9, platform: 'openai', type: 'oauth', status: 'active', extra: { excel_bps_enabled: true } } as Account
    expect(accountMatchesFilters(base, { excel_bps: 'enabled' })).toBe(true)
    expect(accountMatchesFilters(base, { excel_bps: 'disabled' })).toBe(false)
    expect(accountMatchesFilters({ ...base, extra: { excel_bps_enabled: false, openai_excel_bps: true } } as Account, { excel_bps: 'disabled' })).toBe(true)
    expect(accountMatchesFilters({ ...base, type: 'apikey' } as Account, { excel_bps: 'disabled' })).toBe(false)
    expect(accountMatchesFilters({ ...base, parent_account_id: 10 } as Account, { excel_bps: 'enabled' })).toBe(false)
    expect(accountMatchesFilters({ ...base, credentials: { auth_mode: 'agentIdentity' } } as Account, { excel_bps: 'enabled' })).toBe(false)
  })
  const now = Date.parse('2026-08-27T00:00:00Z')
  const account = {
    id: 7,
    name: 'OpenAI primary',
    platform: 'openai',
    type: 'oauth',
    status: 'active',
    schedulable: true,
    group_ids: [3],
    extra: {
      codex_7d_used_percent: 100,
      codex_7d_reset_at: '2026-08-28T00:00:00Z',
      privacy_mode: 'training_off'
    }
  } as Account

  it('preserves quota, group, privacy, status, and search filtering', () => {
    expect(accountMatchesFilters(account, {
      platform: 'openai',
      type: 'oauth',
      status: 'active',
      oauth_quota: 'exhausted',
      group: '3',
      privacy_mode: 'training_off',
      search: 'primary'
    }, now)).toBe(true)
    expect(accountMatchesFilters(account, { group: 'ungrouped' }, now)).toBe(false)
    expect(accountMatchesFilters(account, { search: 'missing' }, now)).toBe(false)
  })

  const buckets = ['active', 'temp_unschedulable', 'rate_limited', 'unschedulable']
  const matches = (row: Account, at = now) => buckets.filter(status => accountMatchesFilters(row, { status }, at))

  it('counts overload as a temporary block without double-counting overlapping limits', () => {
    const future = new Date(now + 1000).toISOString()
    const cooling = { ...account, overload_until: future }
    const limited = { ...cooling, rate_limit_reset_at: future }
    const blocked = { ...limited, temp_unschedulable_until: future }
    expect(matches(cooling)).toEqual(['temp_unschedulable'])
    expect(matches(limited)).toEqual(['rate_limited'])
    expect(matches(blocked)).toEqual(['temp_unschedulable'])
    expect(matches(cooling, now + 1000)).toEqual(['active'])
    expect(matches({ ...cooling, schedulable: false }, now + 1000)).toEqual(['unschedulable'])
  })

  it('uses effective scheduling windows when editing a row with an ignored 429', () => {
    const future = new Date(now + 1000).toISOString()
    const limited = { ...account, rate_limit_reset_at: future }
    const ignored = { ...limited, rate_limit_ignored: true }
    const temporary = { ...ignored, temp_unschedulable_until: future, temp_unschedulable_ignored: true }
    expect(matches(ignored)).toEqual(['active'])
    expect(matches(temporary)).toEqual(['active'])
    expect(matches({ ...temporary, schedulable: false })).toEqual(['unschedulable'])
    expect(matches({ ...temporary, overload_until: future })).toEqual(['temp_unschedulable'])
    expect(matches({ ...ignored, temp_unschedulable_until: future, temp_unschedulable_reason: '{"status_code":401}' })).toEqual(['temp_unschedulable'])
    expect(matches(mergeRuntimeFields(temporary, limited))).toEqual(['rate_limited'])
    const restored = mergeRuntimeFields(temporary, { ...limited, temp_unschedulable_until: future })
    expect(matches(restored)).toEqual(['temp_unschedulable'])
  })

  it('does not invent a reset for a full window without a deadline', () => {
    const sample = {
      fetched_at: 10,
      rate_limits_by_limit_id: {
        codex: { primary: { used_percent: 100, window_duration_mins: 300, reset_after_seconds: 0 } }
      }
    }
    expect(resolveCodexWindows({ ...account, extra: {} }, sample).windows[0].resetsAt).toBeNull()
  })

  it('uses precise quota observation timestamps when merging a window', () => {
    const accountWithOldSample = {
      ...account,
      extra: {
        codex_5h_used_percent: 100,
        codex_5h_observed_at: '2026-12-10T12:00:00.200Z',
        codex_5h_reset_at: '2026-12-10T15:00:00Z',
      },
    }
    const quota = {
      fetched_at: Date.parse('2026-12-10T12:00:00Z') / 1000,
      observed_at: '2026-12-10T12:00:00.800Z',
      rate_limit: {
        primary_window: {
          used_percent: 10,
          window_duration_mins: 300,
          reset_after_seconds: 3600,
        },
      },
    }
    expect(resolveCodexWindows(accountWithOldSample, quota).windows[0].usedPercent).toBe(10)
    expect(resolveCodexWindows(accountWithOldSample, { ...quota, observed_at: undefined }).windows[0].usedPercent).toBe(10)
    expect(resolveCodexWindows(accountWithOldSample, { ...quota, observed_at: '2026-12-10T12:00:00.100Z' }).windows[0].usedPercent).toBe(100)
  })

  it('matches quota-paused rows without masking higher-priority states', () => {
    const future = new Date(now + 60_000).toISOString()
    const paused = { ...account, quota_pause: { windows: ['5h'] as ('5h' | '7d')[], until: future } }
    expect(accountMatchesFilters(paused, { status: 'quota_paused' }, now)).toBe(true)
    expect(accountMatchesFilters(paused, { status: 'active' }, now)).toBe(false)
    expect(accountMatchesFilters({ ...paused, schedulable: false }, { status: 'quota_paused' }, now)).toBe(false)
    expect(accountMatchesFilters({ ...paused, rate_limit_reset_at: future }, { status: 'quota_paused' }, now)).toBe(false)
    expect(accountMatchesFilters({ ...paused, quota_pause: { windows: ['5h'], until: new Date(now - 1).toISOString() } }, { status: 'quota_paused' }, now)).toBe(false)
  })

  it('stops treating an expired quota snapshot as exhausted', () => {
    expect(accountMatchesFilters(account, { oauth_quota: 'exhausted' }, Date.parse('2026-08-29T00:00:00Z'))).toBe(false)
    expect(accountMatchesFilters(account, { oauth_quota: 'has_quota' }, Date.parse('2026-08-29T00:00:00Z'))).toBe(true)
  })

  it('按窗口采用最新的观测，旧桶、旧别名及额外桶不能把已恢复的账号再次选为耗尽', () => {
    const row = { ...account, extra: {
      codex_5h_used_percent: 0, codex_5h_observed_at: new Date(now).toISOString(),
      codex_secondary_used_percent: 100, codex_7d_used_percent: 100,
      codex_7d_observed_at: new Date(now - 2000).toISOString(),
      codex_rate_limit_snapshot: {
        fetched_at: now / 1000 - 1, rate_limits_by_limit_id: {
          codex: {
            primary: { used_percent: 100, window_duration_mins: 300 },
            secondary: { used_percent: 28, window_duration_mins: 10080 },
          },
          codex_bengalfox: { primary: { used_percent: 100, window_duration_mins: 300 } },
        },
      },
    } }
    expect(accountMatchesFilters(row, { oauth_quota: 'has_quota' }, now)).toBe(true)
    for (const oauth_quota of ['5h_exhausted', '7d_exhausted', 'exhausted']) {
      expect(accountMatchesFilters(row, { oauth_quota }, now)).toBe(false)
    }
    const shadow = { ...account, parent_account_id: 1, extra: { codex_rate_limit_snapshot: row.extra.codex_rate_limit_snapshot } }
    expect(accountMatchesFilters(shadow, { oauth_quota: '5h_exhausted' }, now)).toBe(true)
    expect(accountMatchesFilters(shadow, { oauth_quota: '7d_exhausted' }, now)).toBe(false)
  })

  it('只收到辅助桶不意味着主账号有额度或已耗尽', () => {
    const row = { ...account, extra: { codex_rate_limit_snapshot: {
      fetched_at: 1,
      rate_limits_by_limit_id: { other: { primary: { used_percent: 100, window_duration_mins: 300 } } },
      rate_limit: { limit_id: 'other', primary_window: { used_percent: 100, limit_window_seconds: 18000 } },
    } } }
    for (const oauth_quota of ['has_quota', '5h_exhausted', 'exhausted']) {
      expect(accountMatchesFilters(row, { oauth_quota }, now)).toBe(false)
    }
  })

  it('matches OpenAI quota modes against the corresponding window', () => {
    const fiveHourFull = {
      ...account,
      id: 8,
      extra: {
        codex_5h_used_percent: 100,
        codex_5h_reset_at: '2026-08-28T00:00:00Z'
      }
    } as Account
    const hasQuota = {
      ...account,
      id: 9,
      extra: {
        codex_5h_used_percent: 40,
        codex_5h_reset_at: '2026-08-28T00:00:00Z',
        codex_reset_credit_snapshot: {
          available_count: 1,
          credits: [{ expires_at: '2026-08-30T00:00:00Z' }]
        }
      }
    } as Account
    const noReset = {
      ...account,
      id: 10,
      extra: { codex_7d_used_percent: 20 }
    } as Account

    expect(accountMatchesFilters(fiveHourFull, { oauth_quota: '5h_exhausted' }, now)).toBe(true)
    expect(accountMatchesFilters(fiveHourFull, { oauth_quota: '7d_exhausted' }, now)).toBe(false)
    expect(accountMatchesFilters({
      ...account,
      extra: {
        codex_secondary_used_percent: 100,
        codex_secondary_reset_after_seconds: 3600,
        codex_usage_updated_at: '2026-08-27T00:00:00Z'
      }
    } as Account, { oauth_quota: '5h_exhausted' }, now)).toBe(true)
    expect(accountMatchesFilters({
      ...account,
      extra: {
        codex_primary_used_percent: 100,
        codex_primary_window_minutes: 300,
        codex_primary_reset_after_seconds: 3600,
        codex_usage_updated_at: '2026-08-27T00:00:00Z'
      }
    } as Account, { oauth_quota: '5h_exhausted' }, now)).toBe(true)
    expect(accountMatchesFilters(hasQuota, { oauth_quota: 'has_quota' }, now)).toBe(true)
    expect(accountMatchesFilters(hasQuota, { oauth_quota: 'with_reset' }, now)).toBe(true)
    expect(accountMatchesFilters(noReset, { oauth_quota: 'with_reset' }, now)).toBe(false)
    expect(accountMatchesFilters({
      ...hasQuota,
      extra: { codex_5h_used_percent: 40, codex_5h_reset_at: '2026-08-28T00:00:00Z' }
    } as Account, { oauth_quota: 'with_reset' }, now)).toBe(false)
  })
})
