export { api, type ApiRequestConfig } from '@/lib/http-client'
export {
  applyAuthBundle,
  bootstrapAuthentication,
  clearAuthenticatedClientState,
  clearAuthentication,
  getFreshAuthHeaders,
  isAuthBundle,
  refreshAuthentication,
  resolveAuthentication,
} from '@/lib/auth-session'
export { useAuthStore, type AuthBundle, type AuthUser, type LoginSession } from '@/stores/auth-store'
