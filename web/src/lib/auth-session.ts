import type { QueryClient } from '@tanstack/react-query'
import axios from 'axios'

import { publishAuthSessionEvent } from '@/lib/auth-session-sync'
import { hasSessionHint } from '@/lib/session-hint'
import {
  type AuthBootstrapState,
  type AuthBundle,
  type AuthUser,
  type LoginSession,
  useAuthStore,
} from '@/stores/auth-store'

export type RefreshOutcome =
  | { kind: 'authenticated'; bundle: AuthBundle }
  | { kind: 'anonymous' }
  | { kind: 'transient_error'; error: unknown }

const authClient = axios.create({
  baseURL: '',
  withCredentials: true,
  headers: {
    'Cache-Control': 'no-cache, no-store',
  },
})

let refreshPromise: Promise<RefreshOutcome> | null = null

function isRecord(v: unknown): v is Record<string, unknown> {
  return Boolean(v) && typeof v === 'object'
}

export function isAuthUser(v: unknown): v is AuthUser {
  if (!isRecord(v)) return false
  return (
    typeof v.id === 'string' &&
    v.id.length > 0 &&
    typeof v.username === 'string' &&
    typeof v.role === 'number'
  )
}

export function isLoginSession(v: unknown): v is LoginSession {
  if (!isRecord(v)) return false
  return typeof v.sid === 'string' && v.sid.length > 0
}

export function isAuthBundle(v: unknown): v is AuthBundle {
  if (!isRecord(v)) return false
  return (
    isAuthUser(v.user) &&
    typeof v.access_token === 'string' &&
    v.access_token.length > 0 &&
    typeof v.access_expires_at === 'number' &&
    isLoginSession(v.session)
  )
}

export type { AuthBundle }

export function applyAuthBundle(
  bundle: AuthBundle,
  synchronizeTabs = true
): AuthBundle {
  useAuthStore.getState().auth.setAuthBundle(bundle)
  if (synchronizeTabs) {
    publishAuthSessionEvent('authenticated', bundle.session.sid)
  }
  return bundle
}

export function clearAuthenticatedClientState(
  queryClient?: QueryClient,
  bootstrapState: AuthBootstrapState = 'anonymous'
): void {
  useAuthStore.getState().auth.reset(bootstrapState)
  if (queryClient) {
    queryClient.clear()
  }
}

export function clearAuthentication(
  synchronizeTabs = true,
  bootstrapState: AuthBootstrapState = 'anonymous'
): void {
  const curSID = useAuthStore.getState().auth.session?.sid || 'unknown'
  clearAuthenticatedClientState(undefined, bootstrapState)
  if (synchronizeTabs) {
    publishAuthSessionEvent('signed_out', curSID)
  }
}

export async function refreshAuthentication(): Promise<RefreshOutcome> {
  if (refreshPromise) return refreshPromise

  refreshPromise = (async (): Promise<RefreshOutcome> => {
    const expectedSID = useAuthStore.getState().auth.session?.sid
    try {
      const res = await authClient.post('/api/user/auth/refresh', {
        expected_sid: expectedSID || undefined,
      })
      if (res.data?.success === true && isAuthBundle(res.data?.data)) {
        applyAuthBundle(res.data.data, false)
        return { kind: 'authenticated', bundle: res.data.data }
      }
      clearAuthentication(false, 'anonymous')
      return { kind: 'anonymous' }
    } catch (error) {
      if (axios.isAxiosError(error) && error.response?.status === 401) {
        clearAuthentication(false, 'anonymous')
        return { kind: 'anonymous' }
      }
      useAuthStore.getState().auth.setBootstrapState('transient_error')
      return { kind: 'transient_error', error }
    }
  })().finally(() => {
    refreshPromise = null
  })

  return refreshPromise
}

export async function bootstrapAuthentication(): Promise<RefreshOutcome> {
  const { auth } = useAuthStore.getState()
  if (auth.user && auth.accessToken && auth.accessExpiresAt * 1000 > Date.now() + 15000) {
    return {
      kind: 'authenticated',
      bundle: {
        user: auth.user,
        access_token: auth.accessToken,
        token_type: 'Bearer',
        access_expires_at: auth.accessExpiresAt,
        session: auth.session!,
      },
    }
  }
  if (!hasSessionHint()) {
    auth.reset('anonymous')
    return { kind: 'anonymous' }
  }
  auth.setBootstrapState('bootstrapping')
  return refreshAuthentication()
}

export async function resolveAuthentication(): Promise<RefreshOutcome> {
  const { auth } = useAuthStore.getState()
  if (auth.user && auth.accessToken && auth.accessExpiresAt * 1000 > Date.now() + 15000) {
    return {
      kind: 'authenticated',
      bundle: {
        user: auth.user,
        access_token: auth.accessToken,
        token_type: 'Bearer',
        access_expires_at: auth.accessExpiresAt,
        session: auth.session!,
      },
    }
  }
  return refreshAuthentication()
}

export async function getFreshAuthHeaders(): Promise<Record<string, string>> {
  const { auth } = useAuthStore.getState()
  const nowSec = Math.floor(Date.now() / 1000)
  if (!auth.accessToken || auth.accessExpiresAt - nowSec < 30) {
    await refreshAuthentication()
  }
  const latestToken = useAuthStore.getState().auth.accessToken
  if (!latestToken) return {}
  return {
    Authorization: `Bearer ${latestToken}`,
  }
}
