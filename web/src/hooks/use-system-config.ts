import { useEffect } from 'react'

import { DEFAULT_LOGO, DEFAULT_SYSTEM_NAME } from '@/lib/constants'

import { useStatus } from './use-status'

export function useSystemConfig(options?: { syncTitle?: boolean }) {
  const syncTitle = options?.syncTitle ?? true
  const { status, loading } = useStatus()
  const systemName = status?.system_name || DEFAULT_SYSTEM_NAME
  const logo = status?.logo || DEFAULT_LOGO
  const version = status?.version || '2.0.0'

  useEffect(() => {
    if (syncTitle && typeof document !== 'undefined' && systemName) {
      document.title = systemName
    }
  }, [syncTitle, systemName])

  useEffect(() => {
    if (typeof document === 'undefined' || !status?.logo) return
    const targetHref = status.logo
    const existing = document.querySelector<HTMLLinkElement>("link[rel~='icon']")
    if (!existing) {
      const created = document.createElement('link')
      created.rel = 'icon'
      created.href = targetHref
      document.head.appendChild(created)
      return
    }
    if (existing.getAttribute('href') === targetHref) return
    const next = existing.cloneNode(false) as HTMLLinkElement
    next.setAttribute('href', targetHref)
    if (!targetHref.toLowerCase().includes('.svg')) {
      next.removeAttribute('type')
    }
    existing.replaceWith(next)
  }, [status?.logo])

  return {
    systemName,
    logo,
    version,
    loading,
  }
}
