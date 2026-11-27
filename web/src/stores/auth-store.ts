import { create } from 'zustand'

export interface AuthUser {
  id: string
  username: string
  display_name: string
  role: number
}

export interface LoginSession {
  sid: string
  version: number
  login_method: string
  ip: string
  user_agent: string
  created_at: number
  last_active_at: number
  expires_at: number
  current: boolean
}

export interface AuthBundle {
  user: AuthUser
  access_token: string
  token_type: string
  access_expires_at: number
  session: LoginSession
}

export type AuthBootstrapState =
  | 'idle'
  | 'bootstrapping'
  | 'authenticated'
  | 'anonymous'
  | 'transient_error'

interface AuthState {
  auth: {
    user: AuthUser | null
    accessToken: string
    accessExpiresAt: number
    session: LoginSession | null
    bootstrapState: AuthBootstrapState
    setAuthBundle: (bundle: AuthBundle) => void
    setUser: (user: AuthUser | null) => void
    setAccessToken: (
      token: string,
      expiresAt: number,
      session?: LoginSession | null
    ) => void
    setBootstrapState: (state: AuthBootstrapState) => void
    reset: (bootstrapState?: AuthBootstrapState) => void
  }
}

export const useAuthStore = create<AuthState>()((set) => ({
  auth: {
    user: null,
    accessToken: '',
    accessExpiresAt: 0,
    session: null,
    bootstrapState: 'idle',
    setAuthBundle: (bundle) =>
      set((state) => ({
        auth: {
          ...state.auth,
          user: bundle.user,
          accessToken: bundle.access_token,
          accessExpiresAt: bundle.access_expires_at,
          session: bundle.session,
          bootstrapState: 'authenticated',
        },
      })),
    setUser: (user) =>
      set((state) => ({
        auth: {
          ...state.auth,
          user,
          bootstrapState: user ? 'authenticated' : state.auth.bootstrapState,
        },
      })),
    setAccessToken: (accessToken, accessExpiresAt, session) =>
      set((state) => ({
        auth: {
          ...state.auth,
          accessToken,
          accessExpiresAt,
          session: session === undefined ? state.auth.session : session,
        },
      })),
    setBootstrapState: (bootstrapState) =>
      set((state) => ({
        auth: {
          ...state.auth,
          bootstrapState,
        },
      })),
    reset: (bootstrapState = 'anonymous') =>
      set((state) => ({
        auth: {
          ...state.auth,
          user: null,
          accessToken: '',
          accessExpiresAt: 0,
          session: null,
          bootstrapState,
        },
      })),
  },
}))
