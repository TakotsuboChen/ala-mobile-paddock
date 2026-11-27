import axios, { type AxiosRequestConfig } from 'axios'

import {
  clearAuthentication,
  getFreshAuthHeaders,
  refreshAuthentication,
} from '@/lib/auth-session'
import { handleServerError } from '@/lib/handle-server-error'
import { useAuthStore } from '@/stores/auth-store'

declare module 'axios' {
  export interface AxiosRequestConfig {
    skipBusinessError?: boolean
    skipErrorHandler?: boolean
    disableDuplicate?: boolean
    skipAuthRefresh?: boolean
    authRetry?: boolean
  }
}

export type ApiRequestConfig = AxiosRequestConfig

export const api = axios.create({
  baseURL: '',
  withCredentials: true,
  headers: {
    'Cache-Control': 'no-cache, no-store',
  },
})

api.interceptors.request.use(async (config) => {
  if (!config.skipAuthRefresh) {
    const authHeaders = await getFreshAuthHeaders()
    if (authHeaders.Authorization && !config.headers.Authorization) {
      config.headers.Authorization = authHeaders.Authorization
    }
  } else {
    const token = useAuthStore.getState().auth.accessToken
    if (token && !config.headers.Authorization) {
      config.headers.Authorization = `Bearer ${token}`
    }
  }
  return config
})

api.interceptors.response.use(
  (response) => response,
  async (error) => {
    const config = error?.config as ApiRequestConfig | undefined
    const status = error?.response?.status
    if (status === 401 && config && !config.skipAuthRefresh && !config.authRetry) {
      const outcome = await refreshAuthentication()
      if (outcome.kind === 'authenticated') {
        config.authRetry = true
        config.headers = config.headers || {}
        config.headers.Authorization = `Bearer ${outcome.bundle.access_token}`
        return api.request(config)
      }
      if (outcome.kind === 'anonymous') {
        clearAuthentication(true)
        if (
          typeof window !== 'undefined' &&
          window.location.pathname !== '/sign-in'
        ) {
          window.location.replace('/sign-in')
        }
      }
    }
    if (!config?.skipErrorHandler && status !== 401) {
      const msg = error?.response?.data?.message || error?.message || '请求失败'
      handleServerError(error, msg)
    }
    return Promise.reject(error)
  }
)
