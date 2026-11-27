import { useTranslation } from 'react-i18next'

import type { AuthUser } from '@/stores/auth-store'

export function useUserDisplay(user: AuthUser | null) {
  const { t } = useTranslation()
  const displayName = user?.display_name || user?.username || 'Admin'
  const roleLabel = t('Super Admin')
  return { displayName, roleLabel }
}
