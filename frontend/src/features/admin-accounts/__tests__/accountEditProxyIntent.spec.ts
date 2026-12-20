import { describe, expect, it, vi } from 'vitest'
import { ref } from 'vue'
import type { Account } from '@/types'
import {
  buildEditAccountUpdatePayload,
  type EditAccountUpdatePayloadContext,
} from '@/features/admin-accounts/presentation/accountEditUpdatePayload'

type Form = {
  name: string
  notes: string
  proxy_id?: number | null
  concurrency: number
  load_factor: number | null
  priority: number
  rate_multiplier: number
  group_ids: number[]
  expires_at: number | null
  status: Account['status']
}

function buildAccount(proxyID: number | null): Account {
  return {
    id: 1,
    name: 'fixture',
    notes: '',
    platform: 'deepseek',
    type: 'oauth',
    credentials: {},
    extra: {},
    proxy_id: proxyID,
    concurrency: 1,
    load_factor: null,
    priority: 1,
    rate_multiplier: 1,
    group_ids: [],
    expires_at: null,
    status: 'active',
  } as Account
}

function buildContext(form: Form, isSparkShadow = false): EditAccountUpdatePayloadContext {
  return {
    form,
    autoPauseOnExpired: ref(false),
    interceptWarmupRequests: ref(false),
    isSparkShadow: ref(isSparkShadow),
    upstreamRequestIdHeader: ref(''),
    applyTempUnschedConfig: () => true,
    notifications: { showError: vi.fn() },
    t: ((key: string) => key) as EditAccountUpdatePayloadContext['t'],
  } as unknown as EditAccountUpdatePayloadContext
}

function buildPayload(
  accountProxyID: number | null,
  formProxyID: number | null | undefined,
  isSparkShadow = false,
) {
  const form: Form = {
    name: 'fixture',
    notes: '',
    proxy_id: formProxyID,
    concurrency: 1,
    load_factor: null,
    priority: 1,
    rate_multiplier: 1,
    group_ids: [],
    expires_at: null,
    status: 'active',
  }
  if (formProxyID === undefined) delete form.proxy_id
  return buildEditAccountUpdatePayload(
    buildAccount(accountProxyID),
    buildContext(form, isSparkShadow),
  )
}

describe('buildEditAccountUpdatePayload proxy intent', () => {
  it('omits an unchanged proxy selection, including an unchanged empty value', () => {
    expect(buildPayload(7, 7)).not.toHaveProperty('proxy_id')
    expect(buildPayload(null, null)).not.toHaveProperty('proxy_id')
    expect(buildPayload(null, 0)).not.toHaveProperty('proxy_id')
  })

  it('sends the selected id when adding or replacing a proxy', () => {
    expect(buildPayload(null, 11)).toHaveProperty('proxy_id', 11)
    expect(buildPayload(7, 13)).toHaveProperty('proxy_id', 13)
  })

  it('sends zero when an existing proxy is explicitly cleared', () => {
    expect(buildPayload(7, null)).toHaveProperty('proxy_id', 0)
  })

  it('omits proxy updates when the form does not contain the field', () => {
    expect(buildPayload(7, undefined)).not.toHaveProperty('proxy_id')
  })

  it('omits proxy updates for Spark shadow accounts even if a stale form value exists', () => {
    expect(buildPayload(7, 23, true)).not.toHaveProperty('proxy_id')
  })
})
