import type {
  AuthorizationGuardAccountDraft,
  AuthorizationGuardImportEntry,
  AuthorizationGuardImportRequest,
  AuthorizationGuardLoginMode,
  AuthorizationProfile,
} from './data/datasources/authorizationGuardQueries'
import { importAuthorizationGuard } from './data/datasources/authorizationGuardQueries'

export type {
  AuthorizationGuardAccountDraft,
  AuthorizationGuardImportEntry,
  AuthorizationGuardImportRequest,
  AuthorizationGuardImportResult,
  AuthorizationGuardLoginMode,
  AuthorizationProfile,
} from './data/datasources/authorizationGuardQueries'
export { importAuthorizationGuard }

const TOTP_SECRET_PATTERN = /^[A-Z2-7]{8,512}$/
const EMAIL_PATTERN = /^[^\s@:/\\,;|]+@[a-z0-9-]+(?:\.[a-z0-9-]+)+$/i
const FIELD_ALIASES: Record<string, string> = {
  email: 'email',
  email_address: 'email',
  user_email: 'email',
  username: 'email',
  account_email: 'email',
  password: 'password',
  passwd: 'password',
  pwd: 'password',
  account_password: 'password',
  mfa_secret: 'totp_secret',
  totp_secret: 'totp_secret',
  otp_secret: 'totp_secret',
  mfa_code: 'mfa_code',
  totp_code: 'mfa_code',
  otp_code: 'mfa_code',
  mfa: 'totp_secret',
  totp: 'totp_secret',
  '2fa': 'totp_secret',
  inbox_url: 'inbox_url',
  inboxurl: 'inbox_url',
  public_inbox_url: 'inbox_url',
  mail_url: 'inbox_url',
  mailapiurl: 'inbox_url',
  auth_mode: 'auth_mode',
  authmode: 'auth_mode',
  login_mode: 'auth_mode',
  account_id: 'expected_workspace_id',
  expected_workspace_id: 'expected_workspace_id',
  chatgpt_account_id: 'expected_workspace_id',
  workspace_id: 'expected_workspace_id',
  oauth_profile: 'oauth_profile',
  authorization_profile: 'oauth_profile',
  auth_profile: 'oauth_profile',
  name: 'name',
}

type ParseReason = 'format' | 'email' | 'password' | 'totp' | 'inbox_url' | 'auth_mode'

interface SourceFields {
  email?: unknown
  password?: unknown
  totp_secret?: unknown
  mfa_code?: unknown
  inbox_url?: unknown
  auth_mode?: unknown
  expected_workspace_id?: unknown
  oauth_profile?: unknown
  name?: unknown
}

interface ParsedFields {
  email: string
  password: string
  totp_secret: string
  auth_mode?: AuthorizationGuardLoginMode
  inbox_url?: string
  expected_workspace_id?: string
  oauth_profile?: AuthorizationProfile
  name?: string
}

function newBatchID(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6]! & 0x0f) | 0x40
  bytes[8] = (bytes[8]! & 0x3f) | 0x80
  const hex = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

function normalizeKey(value: string): string {
  return value.trim().replace(/([a-z])([A-Z])/g, '$1_$2').toLowerCase().replace(/[\s-]+/g, '_')
}

function normalizeTOTPSecret(value: string): string {
  let raw = value.trim()
  if (/^otpauth:\/\//i.test(raw)) {
    try {
      const url = new URL(raw)
      if (url.protocol !== 'otpauth:' || url.hostname.toLowerCase() !== 'totp') return ''
      raw = url.searchParams.get('secret') || ''
    } catch {
      return ''
    }
  }
  return raw.toUpperCase().replace(/[\s-]/g, '').replace(/=+$/g, '')
}

function isEmail(value: string): boolean {
  return EMAIL_PATTERN.test(value.trim())
}

function normalizeInboxURL(value: unknown): string | undefined {
  if (typeof value !== 'string' || !value.trim()) return undefined
  const raw = value.trim()
  try {
    const url = new URL(raw)
    if (
      (url.protocol !== 'http:' && url.protocol !== 'https:')
      || !url.hostname
      || url.username
      || url.password
      || url.hash
      || /[\\\s]/.test(raw)
      || [...raw].some(char => char.charCodeAt(0) < 32 || char.charCodeAt(0) === 127)
    ) return undefined
    return raw
  } catch {
    return undefined
  }
}

function normalizeLoginMode(value: unknown): AuthorizationGuardLoginMode | undefined {
  if (typeof value !== 'string') return undefined
  const normalized = value.trim().toLowerCase().replace(/[\s-]+/g, '_')
  if (['password_2fa', 'password2fa', 'password+2fa'].includes(normalized)) return 'password_2fa'
  if (['email_otp', 'emailotp', 'email_code', 'email'].includes(normalized)) return 'email_otp'
  if (normalized === 'password') return 'password'
  return undefined
}

function normalizeOAuthProfile(value: unknown): AuthorizationProfile | undefined {
  if (typeof value !== 'string') return undefined
  const normalized = value.trim().toLowerCase()
  return normalized === 'codex' || normalized === 'siwc' ? normalized : undefined
}

function sourceFromObject(value: Record<string, unknown>): SourceFields {
  const result: SourceFields = {}
  for (const key of ['credentials', 'login']) {
    if (value[key] && typeof value[key] === 'object' && !Array.isArray(value[key])) {
      Object.assign(result, sourceFromObject(value[key] as Record<string, unknown>))
    }
  }
  for (const [rawKey, fieldValue] of Object.entries(value)) {
    const field = FIELD_ALIASES[normalizeKey(rawKey)]
    if (field) result[field as keyof SourceFields] = fieldValue
  }
  return result
}

function flattenJSON(value: unknown): Record<string, unknown>[] {
  if (Array.isArray(value)) return value.flatMap(flattenJSON)
  if (!value || typeof value !== 'object') return []
  const object = value as Record<string, unknown>
  for (const key of ['accounts', 'entries']) {
    if (Array.isArray(object[key])) return flattenJSON(object[key])
  }
  if (object.data && typeof object.data === 'object') return flattenJSON(object.data)
  return [object]
}

function labeledFields(line: string): SourceFields | undefined {
  const labels = /(^|[\s|;,])((?:邮箱(?:地址|收件箱链接)?|e-?mail(?:\s+address)?|mail(?:\s+inbox)?|密码|pass(?:word)?|2fa(?:\s*(?:密钥|secret))?|mfa(?:\s+secret)?|totp(?:\s+secret)?|收件箱(?:链接)?|inbox(?:_url|\s+url)?|auth(?:_mode)?|login(?:_mode)?|workspace(?:_id)?|chatgpt_account_id|account_id|oauth_profile|authorization_profile))\s*[:：=]\s*/giu
  const matches = Array.from(line.matchAll(labels))
  if (!matches.length) return undefined
  const result: SourceFields = {}
  matches.forEach((match, index) => {
    const valueStart = match.index! + match[0].length
    const end = matches[index + 1]?.index ?? line.length
    const key = normalizeKey(match[2]!)
    const field = FIELD_ALIASES[key]
      || (key.includes('收件箱') ? 'inbox_url' : key.includes('邮箱') ? 'email' : key.includes('密码') ? 'password' : key.includes('2fa') || key.includes('mfa') || key.includes('totp') ? 'totp_secret' : undefined)
    if (field) result[field as keyof SourceFields] = line.slice(valueStart, end).trim()
  })
  return Object.keys(result).length ? result : undefined
}

// Strong separators take precedence over punctuation inside passwords or URLs.
const DELIMITERS = [/\t/, /----/, /-{3,4}/, /\|/, /::/, /[;；]/, /[,，]/, / {2,}/]

function splitColumns(line: string, pattern: RegExp): { fields: string[]; separators: string[] } | undefined {
  const delimiter = new RegExp(pattern.source, 'y')
  const csv = pattern.source === '[,，]'
  const fields: string[] = []
  const separators: string[] = []
  let field = ''
  let quoted = false
  for (let index = 0; index < line.length; index++) {
    const char = line[index]!
    if (quoted) {
      if (char === '"') {
        if (line[index + 1] === '"') { field += '"'; index++ }
        else quoted = false
      } else field += char
      continue
    }
    if (csv && char === '"' && !field.trim()) { quoted = true; continue }
    delimiter.lastIndex = index
    const separator = delimiter.exec(line)?.[0]
    if (separator) {
      fields.push(field)
      separators.push(separator)
      field = ''
      index += separator.length - 1
    } else field += char
  }
  if (quoted) return undefined
  fields.push(field)
  return { fields, separators }
}

function sourceFromColumns(line: string): SourceFields | undefined {
  for (const pattern of DELIMITERS) {
    const split = splitColumns(line, pattern)
    if (!split || split.fields.length < 2) continue
    const fields = split.fields.map((raw, index) => ({ raw, index }))
    const urls = fields.filter(field => /^https?:\/\//i.test(field.raw.trim()))
    if (urls.length > 1) return undefined
    const inbox = urls[0]
    const emails = fields.filter(field => field !== inbox && isEmail(field.raw))
    if (emails.length > 1) return undefined
    if (emails.length !== 1) continue
    const email = emails[0]!
    let material = fields.filter(field => field !== email && field !== inbox && field.raw.trim())

    // Space-separated exports may group the TOTP key into short blocks.
    if (pattern.source === ' {2,}' && material.length > 2) {
      const secret = material.slice(1).map(field => field.raw).join('')
      if (TOTP_SECRET_PATTERN.test(normalizeTOTPSecret(secret))) {
        material = [material[0]!, { raw: secret, index: material[1]!.index }]
      }
    }

    const factors = material.filter(field =>
      /^otpauth:\/\//i.test(field.raw.trim()) || (normalizeTOTPSecret(field.raw).length >= 16 && TOTP_SECRET_PATTERN.test(normalizeTOTPSecret(field.raw))) || /^\d{6}$/.test(field.raw.trim()),
    )
    let factor: typeof material[number] | undefined
    if (material.length > 1) {
      // The conventional layout remains email/password/2FA even when the
      // password also happens to be valid Base32.
      factor = email.index === 0 && material.length === 2 ? material[1] : factors[factors.length - 1]
    } else if (material[0] && (
      /^otpauth:\/\//i.test(material[0].raw.trim())
      || (factors.includes(material[0]) && (
        (inbox && inbox.index < material[0].index)
        || fields.some(field => !field.raw.trim())
      ))
    )) factor = material[0]

    const passwordFields = material.filter(field => field !== factor)
    if (material.length > 1 && !factor && !inbox) return undefined
    if (passwordFields.some((field, index) => index > 0 && field.index !== passwordFields[index - 1]!.index + 1)) return undefined
    const password = passwordFields.map((field, index) =>
      (index ? split.separators[passwordFields[index - 1]!.index] : '') + field.raw,
    ).join('')
    return { email: email.raw, password, totp_secret: factor?.raw, inbox_url: inbox?.raw }
  }
  return undefined
}

function parseSource(source: SourceFields): { value?: ParsedFields; reason?: ParseReason } {
  const email = typeof source.email === 'string' ? source.email.trim().toLowerCase() : ''
  if (!isEmail(email)) return { reason: 'email' }

  if (source.password != null && typeof source.password !== 'string') return { reason: 'password' }
  const password = source.password || ''
  if (source.totp_secret != null && typeof source.totp_secret !== 'string') return { reason: 'totp' }
  const rawTotp = typeof source.totp_secret === 'string' ? source.totp_secret : ''
  const totp = normalizeTOTPSecret(rawTotp)
  if (rawTotp && (!totp || /^\d{6}$/.test(rawTotp.trim()) || !TOTP_SECRET_PATTERN.test(totp))) return { reason: 'totp' }
  if (source.mfa_code != null && source.mfa_code !== '' && !totp) return { reason: 'totp' }

  if (source.inbox_url != null && typeof source.inbox_url !== 'string') return { reason: 'inbox_url' }
  const rawInbox = typeof source.inbox_url === 'string' ? source.inbox_url.trim() : ''
  const inbox = rawInbox ? normalizeInboxURL(rawInbox) : undefined
  if (rawInbox && !inbox) return { reason: 'inbox_url' }

  const explicitMode = source.auth_mode == null ? undefined : normalizeLoginMode(source.auth_mode)
  if (source.auth_mode != null && !explicitMode) return { reason: 'auth_mode' }
  const mode = explicitMode || (password ? (totp ? 'password_2fa' : 'password') : inbox ? 'email_otp' : undefined)
  if (!mode) return { reason: 'password' }
  if (mode === 'password' && !password) return { reason: 'password' }
  if (mode === 'password_2fa' && (!password || !totp)) return { reason: totp ? 'password' : 'totp' }
  if (mode === 'email_otp' && !inbox) return { reason: 'inbox_url' }

  const profile = source.oauth_profile == null ? undefined : normalizeOAuthProfile(source.oauth_profile)
  if (source.oauth_profile != null && !profile) return { reason: 'format' }
  const workspace = source.expected_workspace_id == null ? undefined : String(source.expected_workspace_id).trim() || undefined
  const name = source.name == null ? undefined : String(source.name).trim() || undefined
  return {
    value: {
      email,
      password,
      totp_secret: totp,
      ...(explicitMode ? { auth_mode: explicitMode } : {}),
      inbox_url: inbox,
      expected_workspace_id: workspace,
      oauth_profile: profile,
      name,
    },
  }
}

export interface ParsedAuthorizationGuardLine extends AuthorizationGuardImportEntry {
  line: number
}

export interface AuthorizationGuardParseResult {
  entries: ParsedAuthorizationGuardLine[]
  errors: Array<{ line: number; reason: ParseReason }>
}

function appendSource(result: AuthorizationGuardParseResult, source: SourceFields, line: number) {
  const parsed = parseSource(source)
  if (!parsed.value) {
    result.errors.push({ line, reason: parsed.reason || 'format' })
    return
  }
  const { email, password, totp_secret, auth_mode, inbox_url, expected_workspace_id, oauth_profile, name } = parsed.value
  result.entries.push({
    email,
    password,
    totp_secret,
    ...(auth_mode ? { auth_mode } : {}),
    ...(inbox_url ? { inbox_url } : {}),
    ...(expected_workspace_id ? { expected_workspace_id } : {}),
    ...(oauth_profile ? { oauth_profile } : {}),
    ...(name ? { name } : {}),
    line,
  })
}

function appendJSON(result: AuthorizationGuardParseResult, value: unknown, line: number) {
  const records = flattenJSON(value)
  if (!records.length) {
    result.errors.push({ line, reason: 'format' })
    return
  }
  records.forEach(record => appendSource(result, sourceFromObject(record), line))
}

function appendTextLine(result: AuthorizationGuardParseResult, line: string, lineNumber: number) {
  const source = labeledFields(line) || sourceFromColumns(line)
  if (!source) {
    result.errors.push({ line: lineNumber, reason: 'format' })
    return
  }
  appendSource(result, source, lineNumber)
}

export function parseAuthorizationGuardImportText(text: string): AuthorizationGuardParseResult {
  const result: AuthorizationGuardParseResult = { entries: [], errors: [] }
  const normalizedText = text.replace(/\r\n?/g, '\n')
  const trimmed = normalizedText.trim()
  if (!trimmed) return result

  if (/^[\[{]/.test(trimmed)) {
    try {
      appendJSON(result, JSON.parse(trimmed), 1)
      return result
    } catch {
      // Fall through to JSONL/text parsing so one malformed line still gets a line number.
    }
  }

  normalizedText.split('\n').forEach((line, index) => {
    if (!line.trim()) return
    const lineNumber = index + 1
    const candidate = line.trim()
    if (/^[\[{]/.test(candidate)) {
      try {
        appendJSON(result, JSON.parse(candidate), lineNumber)
        return
      } catch {
        // Treat malformed JSON as a regular line and return a format error below.
      }
    }
    appendTextLine(result, line, lineNumber)
  })
  return result
}

export function createAuthorizationGuardImportRequest(
  entries: AuthorizationGuardImportEntry[],
  options: AuthorizationGuardAccountDraft,
  clientRequestId = newBatchID(),
): AuthorizationGuardImportRequest {
  return { client_request_id: clientRequestId, entries, options }
}
