import { useLocation } from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'

import { ConfigDrawer } from '@/components/config-drawer'
import { LanguageSwitcher } from '@/components/language-switcher'
import { ProfileDropdown } from '@/components/profile-dropdown'
import { Search } from '@/components/search'

import { defaultTopNavLinks } from '../config/top-nav.config'
import type { TopNavLink } from '../types'
import { Header } from './header'
import { SystemBrand } from './system-brand'
import { TopNav } from './top-nav'

type AppHeaderProps = {
  navLinks?: TopNavLink[]
  showTopNav?: boolean
  leftContent?: React.ReactNode
  showSearch?: boolean
  rightContent?: React.ReactNode
  showConfigDrawer?: boolean
  showProfileDropdown?: boolean
}

export function AppHeader({
  navLinks = defaultTopNavLinks,
  showTopNav = true,
  leftContent,
  showSearch = true,
  rightContent,
  showConfigDrawer = true,
  showProfileDropdown = true,
}: AppHeaderProps) {
  const { t } = useTranslation()
  const pathname = useLocation({ select: (l) => l.pathname })

  const mappedLinks = navLinks.map((link) => {
    const prefix = link.href.split('/').slice(0, 2).join('/')
    return {
      ...link,
      title: t(link.title),
      isActive:
        link.href === '/'
          ? pathname === '/'
          : pathname === prefix || pathname.startsWith(`${prefix}/`),
    }
  })

  return (
    <Header>
      <SystemBrand to='/dashboard/overview' className='mr-2' />
      {leftContent ?? (showTopNav ? <TopNav links={mappedLinks} /> : null)}
      <div className='ms-auto flex items-center gap-1.5 sm:gap-2'>
        {showSearch ? <Search /> : null}
        {rightContent}
        <LanguageSwitcher />
        {showConfigDrawer ? <ConfigDrawer /> : null}
        {showProfileDropdown ? <ProfileDropdown /> : null}
      </div>
    </Header>
  )
}
