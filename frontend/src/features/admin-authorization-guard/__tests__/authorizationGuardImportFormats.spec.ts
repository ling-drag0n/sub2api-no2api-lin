import { describe, expect, it } from 'vitest'
import { parseAuthorizationGuardImportText } from '../authorizationGuardImport'

const EMAIL = 'login@example.com'
const SECRET = 'JBSWY3DPEHPK3PXP'
const INBOX = 'https://mail.example.test/inbox?token=fixture'

describe('sub-convert reusable account formats', () => {
  it.each([
    [`${EMAIL}----password----${SECRET}`, 'password', SECRET, undefined],
    [`${EMAIL}----password----${INBOX}----${SECRET}`, 'password', SECRET, INBOX],
    [`${EMAIL}----password----${SECRET}----${INBOX}`, 'password', SECRET, INBOX],
    [`${INBOX}|${SECRET}|password|${EMAIL}`, 'password', SECRET, INBOX],
    [`${INBOX}|password|${EMAIL}`, 'password', '', INBOX],
    [`${INBOX},${EMAIL}`, '', '', INBOX],
    [`${EMAIL}----http://mail.example.test/inbox`, '', '', 'http://mail.example.test/inbox'],
    [`${EMAIL}----${INBOX}----${SECRET}`, '', SECRET, INBOX],
    [`${INBOX}|${SECRET}|${EMAIL}`, '', SECRET, INBOX],
    [`${EMAIL}::password::${SECRET}`, 'password', SECRET, undefined],
    [`${EMAIL};password;${SECRET}`, 'password', SECRET, undefined],
    [`${EMAIL}----ABCDEFGHIJKLMNOP----${INBOX}`, 'ABCDEFGHIJKLMNOP', '', INBOX],
    [`${EMAIL}----ABCDEFGHIJKLMNOP----${SECRET}`, 'ABCDEFGHIJKLMNOP', SECRET, undefined],
    [`${EMAIL}----123456`, '123456', '', undefined],
    [`${EMAIL}----pa'ss----${SECRET}`, "pa'ss", SECRET, undefined],
    [`${EMAIL}----pa::ss----${SECRET}`, 'pa::ss', SECRET, undefined],
    [`${EMAIL}----"password"----${SECRET}----${INBOX}`, '"password"', SECRET, INBOX],
    [`${EMAIL}----"password----${SECRET}----${INBOX}`, '"password', SECRET, INBOX],
    [`${EMAIL},"pa""ss",${SECRET}`, 'pa"ss', SECRET, undefined],
    [`${EMAIL},"pa|ss",${SECRET}`, 'pa|ss', SECRET, undefined],
    [`${EMAIL}|part-one|part-two|${INBOX}|${SECRET}`, 'part-one|part-two', SECRET, INBOX],
    [`${EMAIL}----password--------${SECRET}`, 'password', SECRET, undefined],
    [`${EMAIL}  password  JBSW  Y3DP  EHPK  3PXP`, 'password', SECRET, undefined],
  ])('preserves reusable fields: %s', (text, password, secret, inbox) => {
    const result = parseAuthorizationGuardImportText(text!)
    expect(result.errors).toEqual([])
    expect(result.entries).toHaveLength(1)
    expect(result.entries[0]).toMatchObject({ email: EMAIL, password, totp_secret: secret })
    expect(result.entries[0].inbox_url).toBe(inbox)
  })

  it('keeps an email address inside an inbox URL separate from the login identity', () => {
    const inbox = 'https://mail.example.test/inbox/forward@example.com'
    const parsed = parseAuthorizationGuardImportText(`${inbox}|password|${EMAIL}`)
    expect(parsed.errors).toEqual([])
    expect(parsed.entries[0]).toMatchObject({ email: EMAIL, password: 'password', inbox_url: inbox })
  })

  it('does not split a triple hyphen that belongs to the email address', () => {
    const parsed = parseAuthorizationGuardImportText(`user---tag@example.com----password----${SECRET}`)
    expect(parsed.errors).toEqual([])
    expect(parsed.entries[0]).toMatchObject({ email: 'user---tag@example.com', password: 'password', totp_secret: SECRET })
  })

  it.each([
    `${EMAIL}----password----123456`,
    `${EMAIL}--------${SECRET}`,
    `${EMAIL}----password----NOT_A_TOTP!`,
    `${EMAIL}----password----ftp://mail.example.test/inbox`,
    `${EMAIL}----password----otpauth://hotp/example?secret=${SECRET}`,
    `${EMAIL}----other@example.net----${SECRET}`,
  ])('reports invalid material without joining it into the password: %s', text => {
    const parsed = parseAuthorizationGuardImportText(text)
    expect(parsed.entries).toEqual([])
    expect(parsed.errors).toHaveLength(1)
    expect(parsed.errors[0].line).toBe(1)
  })

  it('accepts sub-convert camelCase field aliases', () => {
    const parsed = parseAuthorizationGuardImportText(JSON.stringify({
      emailAddress: 'camel@example.com',
      accountPassword: 'password',
      mfaSecret: SECRET,
      inboxUrl: INBOX,
      authMode: 'password2fa',
      accountId: 'workspace-camel',
      oauthProfile: 'codex',
    }))
    expect(parsed.errors).toEqual([])
    expect(parsed.entries[0]).toMatchObject({
      email: 'camel@example.com', password: 'password', totp_secret: SECRET,
      inbox_url: INBOX, auth_mode: 'password_2fa', expected_workspace_id: 'workspace-camel',
      oauth_profile: 'codex',
    })
    expect(parseAuthorizationGuardImportText(JSON.stringify({ email: EMAIL, password: 'password', '2FA': SECRET })).entries[0])
      .toMatchObject({ totp_secret: SECRET })
  })

  it('supports blank optional fields in a structured form and does not convert password numbers', () => {
    const parsed = parseAuthorizationGuardImportText(JSON.stringify({ email: EMAIL, password: ' p|a----ss ', totp_secret: '', inbox_url: '' }))
    expect(parsed.errors).toEqual([])
    expect(parsed.entries[0]).toMatchObject({ password: ' p|a----ss ', totp_secret: '' })
    expect(parseAuthorizationGuardImportText(JSON.stringify({ email: EMAIL, password: 123456 })).errors).toHaveLength(1)
    expect(parseAuthorizationGuardImportText(JSON.stringify({ email: EMAIL, password: 'password', mfa_secret: 123456 })).errors).toHaveLength(1)
    expect(parseAuthorizationGuardImportText(JSON.stringify({ email: EMAIL, password: 'password', mfa_code: 123456 })).errors).toHaveLength(1)
    expect(parseAuthorizationGuardImportText(JSON.stringify({ email: EMAIL, password: 'password', inbox_url: 123456 })).errors).toHaveLength(1)
  })
})
