import { api } from '@/lib/http-client'
import { applyAuthBundle, clearAuthentication, isAuthBundle } from '@/lib/auth-session'
import type { AuthBundle } from '@/stores/auth-store'

export async function loginAdmin(username: string, password: string): Promise<AuthBundle> {
  const res = await api.post(
    '/api/user/login',
    { username, password },
    { skipAuthRefresh: true, skipErrorHandler: true }
  )
  if (res.data?.success !== true || !isAuthBundle(res.data?.data)) {
    throw new Error(res.data?.message || '登录失败')
  }
  return applyAuthBundle(res.data.data, true)
}

export async function logout(): Promise<{ success: boolean; message?: string }> {
  try {
    await api.post('/api/user/auth/logout', {}, { skipAuthRefresh: true, skipErrorHandler: true })
    return { success: true }
  } finally {
    clearAuthentication(true, 'anonymous')
  }
}
