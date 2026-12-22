import { describe, expect, it } from 'vitest'
import { canAccessAdminPage, type AdminAccess } from '../adminPermissions'

function staff(permissions: string[]): AdminAccess {
  return {
    isAdmin: false,
    canAccessAdmin: true,
    hasPermission: (permission) => permissions.includes(permission),
  }
}

describe('authorization guard admin page permission', () => {
  it('keeps external authorization settings and credentials restricted to administrators', () => {
    expect(canAccessAdminPage(staff(['accounts.manage']), '/admin/account-authorization-guard')).toBe(false)
    expect(canAccessAdminPage(staff(['settings.manage']), '/admin/account-authorization-guard')).toBe(false)
    expect(canAccessAdminPage({ ...staff([]), hasPermission: () => true }, '/admin/account-authorization-guard')).toBe(false)
    expect(canAccessAdminPage({ ...staff([]), isAdmin: true }, '/admin/account-authorization-guard/')).toBe(true)
    expect(canAccessAdminPage(staff(['accounts.manage']), '/admin/accounts')).toBe(true)
  })
})
