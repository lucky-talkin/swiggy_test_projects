// Customer session handling backed by session-service.
//
// Access tokens are short-lived JWTs identical to the ones user-auth issues,
// so every backend service accepts them unchanged. Refresh tokens are
// single-use and rotated by session-service; the frontend stores the newest
// pair after every issue/refresh and silently refreshes on HTTP 401.

const TOKEN_KEY = 'crave:access-token'
const REFRESH_KEY = 'crave:refresh-token'
const SESSION_BASE = '/session-api'

export interface SessionUser {
  user_id: string
  role: string
  restaurant_id?: string
  driver_id?: string
}
export interface Session {
  access_token: string
  refresh_token: string
  expires_in: number
  refresh_expires_in: number
  user: SessionUser
}

export function getAccessToken(): string {
  return localStorage.getItem(TOKEN_KEY) || ''
}
export function getRefreshToken(): string {
  return localStorage.getItem(REFRESH_KEY) || ''
}

function storeSession(session: Session): void {
  localStorage.setItem(TOKEN_KEY, session.access_token)
  localStorage.setItem(REFRESH_KEY, session.refresh_token)
}

export function clearSession(): void {
  localStorage.removeItem(TOKEN_KEY)
  localStorage.removeItem(REFRESH_KEY)
}

// refreshInFlight dedupes concurrent refreshes: many RTK queries can hit 401
// at once after the access token expires, but only one refresh request should
// be sent (refresh tokens are single-use server-side).
let refreshInFlight: Promise<string> | null = null

/**
 * Authenticate a customer via session-service and store the token pair.
 * Falls back to the direct user-auth login endpoint when session-service is
 * not running (e.g. trimmed demo stacks), so the app keeps working either way.
 */
export async function startCustomerSession(email: string, password: string): Promise<SessionUser> {
  const response = await fetch(`${SESSION_BASE}/v1/session/issue`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ email, password, portal: 'customer' })
  })
  if (response.ok) {
    const session = (await response.json()) as Session
    if (session.user?.role !== 'CUSTOMER') throw new Error('Customer account required')
    storeSession(session)
    return session.user
  }
  if (response.status !== 404 && response.status !== 502 && response.status !== 503) {
    const data = await response.json().catch(() => ({}))
    throw new Error(data.message || data.error || `Sign-in failed (HTTP ${response.status})`)
  }
  // Fallback: session-service unavailable, use user-auth directly.
  const fallback = await fetch('/auth-api/v1/auth/login', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ email, password, portal: 'customer' })
  })
  const data = await fallback.json().catch(() => ({}))
  if (!fallback.ok || !data.access_token) {
    throw new Error(data.error || `Sign-in failed (HTTP ${fallback.status})`)
  }
  if (data.user?.role !== 'CUSTOMER') throw new Error('Customer account required')
  localStorage.setItem(TOKEN_KEY, data.access_token)
  localStorage.removeItem(REFRESH_KEY)
  return data.user as SessionUser
}

/**
 * Exchange the stored refresh token for a new access token. Concurrent calls
 * share one in-flight request. Returns the new access token or '' when the
 * session is no longer valid (caller should sign the user out).
 */
export function refreshAccessToken(): Promise<string> {
  if (refreshInFlight) return refreshInFlight
  const refreshToken = getRefreshToken()
  if (!refreshToken) return Promise.resolve('')
  refreshInFlight = (async () => {
    try {
      const response = await fetch(`${SESSION_BASE}/v1/session/refresh`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ refresh_token: refreshToken })
      })
      if (!response.ok) {
        clearSession()
        return ''
      }
      const session = (await response.json()) as Session
      storeSession(session)
      return session.access_token
    } catch {
      return ''
    } finally {
      refreshInFlight = null
    }
  })()
  return refreshInFlight
}

/**
 * Sign the user out: best-effort revocation of the refresh token server-side,
 * then local cleanup. Never throws — a failed revoke must not block sign-out.
 */
export async function endCustomerSession(): Promise<void> {
  const refreshToken = getRefreshToken()
  clearSession()
  if (!refreshToken) return
  try {
    await fetch(`${SESSION_BASE}/v1/session/revoke`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ refresh_token: refreshToken })
    })
  } catch {
    // best effort only
  }
}