import type {
  AuthorizationGuardAccountDraft,
  AuthorizationGuardImportEntry,
  AuthorizationGuardImportRequest,
  AuthorizationGuardImportResult,
  AuthorizationProfile,
} from './data/datasources/authorizationGuardQueries'
import { importAuthorizationGuard } from './data/datasources/authorizationGuardQueries'

export type { AuthorizationGuardAccountDraft, AuthorizationGuardImportEntry, AuthorizationGuardImportRequest, AuthorizationGuardImportResult, AuthorizationProfile }
export { importAuthorizationGuard }

const TOTP_SECRET_PATTERN = /^[A-Z2-7]+=*$/

function newBatchID(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6]! & 0x0f) | 0x40
  bytes[8] = (bytes[8]! & 0x3f) | 0x80
  const hex = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

function normalizeTOTPSecret(value: string): string {
  return value.toUpperCase().replace(/[\s-]/g, '').replace(/=+$/g, '')
}

export interface ParsedAuthorizationGuardLine extends AuthorizationGuardImportEntry {
  line: number
}

export interface AuthorizationGuardParseResult {
  entries: ParsedAuthorizationGuardLine[]
  errors: Array<{ line: number; reason: 'format' | 'email' | 'password' | 'totp' }>
}

function parseColumns(line: string): string[] {
  if (line.includes('\t')) return line.split('\t')
  const parts = line.split('----')
  return parts.length >= 3 ? [parts[0], parts[1], parts.slice(2).join('----')] : parts
}

/**
 * Parse one or more `email<TAB>password<TAB>TOTP` or
 * `email----password----TOTP` lines. Password is intentionally not trimmed.
 */
export function parseAuthorizationGuardImportText(text: string): AuthorizationGuardParseResult {
  const entries: ParsedAuthorizationGuardLine[] = []
  const errors: AuthorizationGuardParseResult['errors'] = []
  const lines = text.replace(/\r\n?/g, '\n').split('\n')
  lines.forEach((line, index) => {
    if (!line.trim()) return
    const lineNumber = index + 1
    const columns = parseColumns(line)
    if (columns.length < 3) {
      errors.push({ line: lineNumber, reason: 'format' })
      return
    }
    const email = columns[0].trim().toLowerCase()
    const password = columns[1]
    const totpSecret = normalizeTOTPSecret(columns[2])
    if (!email || !email.includes('@')) {
      errors.push({ line: lineNumber, reason: 'email' })
      return
    }
    if (!password) {
      errors.push({ line: lineNumber, reason: 'password' })
      return
    }
    // A six-digit temporary code is not a reusable TOTP secret.
    if (/^\d{6}$/.test(columns[2].trim()) || totpSecret.length < 16 || !TOTP_SECRET_PATTERN.test(totpSecret)) {
      errors.push({ line: lineNumber, reason: 'totp' })
      return
    }
    entries.push({ line: lineNumber, email, password, totp_secret: totpSecret })
  })
  return { entries, errors }
}

export function createAuthorizationGuardImportRequest(
  entries: AuthorizationGuardImportEntry[],
  options: AuthorizationGuardAccountDraft,
  clientRequestId = newBatchID(),
): AuthorizationGuardImportRequest {
  return { client_request_id: clientRequestId, entries, options }
}
