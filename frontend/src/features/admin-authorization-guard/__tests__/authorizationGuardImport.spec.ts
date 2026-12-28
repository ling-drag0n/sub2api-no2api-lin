import { describe, expect, it } from 'vitest'
import { parseAuthorizationGuardImportText } from '../authorizationGuardImport'

const SECRET = 'JBSWY3DPEHPK3PXP'
const INBOX = 'https://mail.example.test/inbox?folder=primary'

describe('parseAuthorizationGuardImportText', () => {
  it('keeps the legacy tab and ---- formats', () => {
    const result = parseAuthorizationGuardImportText(
      `User@Example.com\t password \t${SECRET}\nother@example.com----password----${SECRET}`,
    )
    expect(result.errors).toEqual([])
    expect(result.entries).toMatchObject([
      { email: 'user@example.com', password: ' password ', totp_secret: SECRET },
      { email: 'other@example.com', password: 'password', totp_secret: SECRET },
    ])
    expect(result.entries[0]).not.toHaveProperty('auth_mode')
  })

  it('recognizes reordered fields, inbox URLs, and common delimiters', () => {
    const result = parseAuthorizationGuardImportText(
      `${INBOX}|${SECRET}|password|user@example.com\nuser2@example.com::password::${INBOX}::${SECRET}`,
    )
    expect(result.errors).toEqual([])
    expect(result.entries).toMatchObject([
      { email: 'user@example.com', password: 'password', totp_secret: SECRET, inbox_url: INBOX },
      { email: 'user2@example.com', password: 'password', totp_secret: SECRET, inbox_url: INBOX },
    ])
  })

  it('extracts otpauth secrets and labeled Chinese fields', () => {
    const result = parseAuthorizationGuardImportText(
      `邮箱：User@Example.com 密码：password 2FA密钥：otpauth://totp/OpenAI?secret=${SECRET}&issuer=OpenAI 邮箱收件箱链接：${INBOX}`,
    )
    expect(result.errors).toEqual([])
    expect(result.entries[0]).toMatchObject({
      email: 'user@example.com',
      password: 'password',
      totp_secret: SECRET,
      inbox_url: INBOX,
    })
  })

  it('reads JSON objects, arrays, containers, JSONL, aliases, and nested credentials', () => {
    const json = JSON.stringify({ accounts: [
      { email_address: 'one@example.com', passwd: 'password', mfa_secret: SECRET, account_id: 'workspace-1', oauth_profile: 'siwc', name: 'One' },
      { credentials: { email: 'two@example.com', password: 'password', totp_secret: SECRET }, inbox_url: INBOX },
    ] })
    const result = parseAuthorizationGuardImportText(`${json}\n{"data":{"email":"three@example.com","password":"password","totp_secret":"${SECRET}","auth_mode":"password_2fa"}}`)
    expect(result.errors).toEqual([])
    expect(result.entries).toMatchObject([
      { email: 'one@example.com', expected_workspace_id: 'workspace-1', oauth_profile: 'siwc', name: 'One' },
      { email: 'two@example.com', inbox_url: INBOX },
      { email: 'three@example.com', auth_mode: 'password_2fa' },
    ])
    expect(result.entries[0]).not.toHaveProperty('account_id')
  })

  it('derives email OTP only when an inbox URL is present and rejects temporary codes', () => {
    expect(parseAuthorizationGuardImportText(`user@example.com----${INBOX}`).entries[0]).toMatchObject({
      password: '',
      totp_secret: '',
      inbox_url: INBOX,
    })
    expect(parseAuthorizationGuardImportText(`user@example.com----password`).entries[0]).toMatchObject({
      password: 'password',
      totp_secret: '',
    })
    expect(parseAuthorizationGuardImportText(`user@example.com----password----123456`).errors).toEqual([{ line: 1, reason: 'totp' }])
  })

  it('does not reject a password that happens to look like Base32', () => {
    const result = parseAuthorizationGuardImportText(`user@example.com----JBSWY3DP`)
    expect(result.errors).toEqual([])
    expect(result.entries[0]).toMatchObject({ password: 'JBSWY3DP', totp_secret: '' })
  })

  it('enforces explicit modes and rejects invalid inbox URLs and numeric passwords', () => {
    expect(parseAuthorizationGuardImportText(JSON.stringify({ email: 'user@example.com', authMode: 'password2fa', password: 'password', mfaSecret: SECRET })).entries[0])
      .toMatchObject({ auth_mode: 'password_2fa', totp_secret: SECRET })
    expect(parseAuthorizationGuardImportText(JSON.stringify({ email: 'user@example.com', auth_mode: 'password_2fa', password: 'password' })).errors)
      .toEqual([{ line: 1, reason: 'totp' }])
    expect(parseAuthorizationGuardImportText(JSON.stringify({ email: 'user@example.com', auth_mode: 'unsupported_mode', password: 'password', mfa_secret: SECRET })).errors)
      .toEqual([{ line: 1, reason: 'auth_mode' }])
    expect(parseAuthorizationGuardImportText(JSON.stringify({ email: 'user@example.com', auth_mode: 'password_mfa', password: 'password', mfa_secret: SECRET })).errors)
      .toEqual([{ line: 1, reason: 'auth_mode' }])
    expect(parseAuthorizationGuardImportText(JSON.stringify({ email: 'user@example.com', password: 123456, totp_secret: SECRET })).errors)
      .toEqual([{ line: 1, reason: 'password' }])
    expect(parseAuthorizationGuardImportText(JSON.stringify({ email: 'user@example.com', password: 'password', inbox_url: 'ftp://mail.example.test/inbox' })).errors)
      .toEqual([{ line: 1, reason: 'inbox_url' }])
  })

  it('preserves URL commas and semicolons in a quoted CSV field', () => {
    const result = parseAuthorizationGuardImportText(`user@example.com,password,"https://mail.example.test/inbox?a=1,b=2",${SECRET}`)
    expect(result.errors).toEqual([])
    expect(result.entries[0]).toMatchObject({ inbox_url: 'https://mail.example.test/inbox?a=1,b=2', totp_secret: SECRET })
  })
})
