import { useEffect } from 'react'

import { DEFAULT_LOGO, DEFAULT_SYSTEM_NAME } from '@/lib/constants'

import { useStatus } from './use-status'

export function useSystemConfig() {
  const { status, loading } = useStatus()
  const systemName = status?.system_name || DEFAULT_SYSTEM_NAME
  const logo = status?.logo || DEFAULT_LOGO
  const version = status?.version || '2.0.0'

  useEffect(() => {
    if (typeof document !== 'undefined' && systemName) {
      document.title = `${systemName} · Paddock ${version}`
    }
  }, [systemName, version])

  return {
    systemName,
    logo,
    version,
    loading,
  }
}
