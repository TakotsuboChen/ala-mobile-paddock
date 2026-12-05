import { useLocation } from '@tanstack/react-router'
import {
  BookOpen,
  Flag,
  LayoutDashboard,
  Paintbrush,
  ScrollText,
  Settings,
  ShieldCheck,
  User,
  Users,
} from 'lucide-react'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import { resolveSidebarView } from '@/components/layout/lib/sidebar-view-registry'
import type { NavGroup, SidebarView } from '@/components/layout/types'

export interface ResolvedSidebarView {
  key: string
  view: SidebarView | null
  navGroups: NavGroup[]
}

export function useSidebarView(): ResolvedSidebarView {
  const { t } = useTranslation()
  const pathname = useLocation({ select: (loc) => loc.pathname })
  const view = useMemo(() => resolveSidebarView(pathname), [pathname])

  const rootNavGroups = useMemo<NavGroup[]>(
    () => [
      {
        id: 'console',
        title: '围场控制台',
        items: [
          {
            title: t('Overview'),
            url: '/dashboard/overview',
            icon: LayoutDashboard,
          },
          {
            title: t('Drivers'),
            url: '/users',
            icon: Users,
          },
          {
            title: t('Laps'),
            url: '/laps',
            icon: Flag,
          },
          {
            title: t('Liveries'),
            url: '/liveries-manage',
            icon: Paintbrush,
          },
          {
            title: t('Docs'),
            url: '/docs-manage',
            icon: BookOpen,
          },
          {
            title: t('Logs'),
            url: '/logs',
            icon: ScrollText,
          },
        ],
      },
      {
        id: 'account-system',
        title: '管理与配置',
        items: [
          {
            title: t('System Settings'),
            url: '/system-settings/site',
            icon: Settings,
          },
          {
            title: t('Profile'),
            url: '/profile',
            icon: User,
          },
          {
            title: t('Security'),
            url: '/security',
            icon: ShieldCheck,
          },
        ],
      },
    ],
    [t]
  )

  const navGroups = useMemo(
    () => (view ? view.getNavGroups(t, {}) : rootNavGroups),
    [view, t, rootNavGroups]
  )

  return {
    key: view?.id ?? 'root',
    view,
    navGroups,
  }
}
