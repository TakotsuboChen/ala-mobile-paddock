import { Link } from '@tanstack/react-router'
import { ArrowRight } from 'lucide-react'

import { ConfigDrawer } from '@/components/config-drawer'
import { LanguageSwitcher } from '@/components/language-switcher'
import { Button } from '@/components/ui/button'
import { useAuthStore } from '@/stores/auth-store'

import { SystemBrand } from './system-brand'

export type PublicHeaderProps = {
  navContent?: React.ReactNode
  navLinks?: unknown
  showThemeSwitch?: boolean
  showAuthButtons?: boolean
  showNotifications?: boolean
  logo?: React.ReactNode
  siteName?: string
}

export function PublicHeader(_props: PublicHeaderProps) {
  const user = useAuthStore((s) => s.auth.user)

  return (
    <header className='bg-background/80 border-border/60 sticky top-0 z-40 border-b backdrop-blur-md'>
      <div className='mx-auto flex h-14 max-w-7xl items-center justify-between px-4 sm:px-6'>
        <SystemBrand to='/' titleClassName='text-base font-semibold' />
        <div className='flex items-center gap-2'>
          <LanguageSwitcher />
          <ConfigDrawer />
          {user ? (
            <Button size='sm' render={<Link to='/dashboard/overview' />}>
              进入控制台
              <ArrowRight className='ms-1.5 size-3.5' />
            </Button>
          ) : (
            <Button size='sm' render={<Link to='/sign-in' />}>
              管理员登录
              <ArrowRight className='ms-1.5 size-3.5' />
            </Button>
          )}
        </div>
      </div>
    </header>
  )
}
