import { useNavigate } from '@tanstack/react-router'
import {
  Activity,
  BookOpen,
  Bot,
  Database,
  Flag,
  LayoutDashboard,
  Paintbrush,
  ScrollText,
  Settings,
  ShieldCheck,
  Users,
} from 'lucide-react'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import {
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from '@/components/ui/command'
import { useSearch } from '@/context/search-provider'

export function CommandMenu() {
  const navigate = useNavigate()
  const { open, setOpen } = useSearch()
  const { t } = useTranslation()

  const items = useMemo(
    () => [
      { label: t('Overview'), to: '/dashboard/overview', icon: LayoutDashboard, group: '控制台' },
      { label: t('Drivers'), to: '/users', icon: Users, group: '控制台' },
      { label: t('Laps'), to: '/laps', icon: Flag, group: '控制台' },
      { label: t('Liveries'), to: '/liveries-manage', icon: Paintbrush, group: '控制台' },
      { label: t('Docs'), to: '/docs-manage', icon: BookOpen, group: '控制台' },
      { label: t('Public Docs'), to: '/docs', icon: BookOpen, group: '控制台' },
      { label: t('Logs'), to: '/logs', icon: ScrollText, group: '控制台' },
      { label: t('Site & Branding'), to: '/system-settings/site', icon: Settings, group: '系统设置' },
      { label: t('QQ Bot'), to: '/system-settings/qq-bot', icon: Bot, group: '系统设置' },
      { label: t('Telegram Bot'), to: '/system-settings/telegram-bot', icon: Bot, group: '系统设置' },
      { label: t('Bot Rules'), to: '/system-settings/bot-rules', icon: Activity, group: '系统设置' },
      { label: t('Object Storage & OSS'), to: '/system-settings/oss', icon: Database, group: '系统设置' },
      { label: t('Livery R2 & CDN'), to: '/system-settings/livery-storage', icon: Database, group: '系统设置' },
      { label: t('Security'), to: '/security', icon: ShieldCheck, group: '账号与安全' },
    ],
    [t]
  )

  return (
    <CommandDialog open={open} onOpenChange={setOpen}>
      <CommandInput placeholder='输入页面或设置名称快速跳转...' />
      <CommandList>
        <CommandEmpty>未找到匹配的页面</CommandEmpty>
        {['控制台', '系统设置', '账号与安全'].map((groupName) => (
          <CommandGroup key={groupName} heading={groupName}>
            {items
              .filter((x) => x.group === groupName)
              .map((item) => {
                const Icon = item.icon
                return (
                  <CommandItem
                    key={item.to}
                    onSelect={() => {
                      setOpen(false)
                      void navigate({ to: item.to })
                    }}
                  >
                    <Icon className='mr-2 size-4' />
                    <span>{item.label}</span>
                  </CommandItem>
                )
              })}
          </CommandGroup>
        ))}
      </CommandList>
    </CommandDialog>
  )
}
