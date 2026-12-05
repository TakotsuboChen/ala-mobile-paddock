import type { TFunction } from 'i18next'
import {
  Activity,
  Bot,
  CloudCog,
  Database,
  Info,
  MessageSquareCode,
  Send,
  Settings,
} from 'lucide-react'

import type { NavGroup, SidebarView } from '../types'

export function getSystemSettingsNavGroups(t: TFunction): NavGroup[] {
  return [
    {
      id: 'system-administration',
      title: t('System Administration'),
      items: [
        {
          title: t('Site & Branding'),
          icon: Settings,
          url: '/system-settings/site',
        },
        {
          title: t('QQ Bot'),
          icon: Bot,
          url: '/system-settings/qq-bot',
        },
        {
          title: t('Telegram Bot'),
          icon: Send,
          url: '/system-settings/telegram-bot',
        },
        {
          title: t('Bot Rules'),
          icon: MessageSquareCode,
          url: '/system-settings/bot-rules',
        },
        {
          title: t('Object Storage & OSS'),
          icon: Database,
          url: '/system-settings/oss',
        },
        {
          title: t('Livery R2 & CDN'),
          icon: CloudCog,
          url: '/system-settings/livery-storage',
        },
        {
          title: t('System Info'),
          icon: Info,
          url: '/system-settings/system-info',
        },
      ],
    },
  ]
}

export const SYSTEM_SETTINGS_SIDEBAR_VIEW: SidebarView = {
  id: 'system-settings',
  pathPattern: /^\/system-settings(?:\/|$)/,
  parent: {
    label: 'Back to Console',
    to: '/dashboard/overview',
  },
  getNavGroups: getSystemSettingsNavGroups,
}

export const _unusedActivityRef = Activity
