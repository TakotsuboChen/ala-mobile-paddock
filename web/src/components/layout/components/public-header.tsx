import { Link, useLocation } from '@tanstack/react-router'
import { ArrowRight, BookOpen } from 'lucide-react'

import { ConfigDrawer } from '@/components/config-drawer'
import { LanguageSwitcher } from '@/components/language-switcher'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { useAuthStore } from '@/stores/auth-store'

import { SystemBrand } from './system-brand'

export type PublicHeaderProps = {
  navContent?: React.ReactNode
  navLinks?: unknown
  showThemeSwitch?: boolean
  showNav?: boolean
  showAuthButtons?: boolean
  showNotifications?: boolean
  brandTo?: string
  syncDocumentTitle?: boolean
  mobileLeftSlot?: React.ReactNode
  logo?: React.ReactNode
  siteName?: string
}

export function PublicHeader({
  showNav = true,
  showAuthButtons = true,
  brandTo = '/',
  syncDocumentTitle = true,
  mobileLeftSlot,
}: PublicHeaderProps) {
  const user = useAuthStore((s) => s.auth.user)
  const pathname = useLocation({ select: (l) => l.pathname })

  const isHome = pathname === '/'
  const isDocs = pathname === '/docs' || pathname.startsWith('/docs/')

  return (
    <header className='bg-background/80 border-border/60 sticky top-0 z-40 border-b backdrop-blur-md'>
      <div className='mx-auto flex h-14 max-w-7xl items-center justify-between gap-4 px-4 sm:px-6'>
        <div className='flex items-center gap-3 sm:gap-6'>
          {mobileLeftSlot}
          <SystemBrand
            to={brandTo}
            syncDocumentTitle={syncDocumentTitle}
          />
          {showNav && (
            <nav className='flex items-center gap-1 sm:gap-2' aria-label='公共导航'>
              <Link
                to='/'
                className={cn(
                  'rounded-md px-2.5 py-1.5 text-sm font-medium transition-colors',
                  isHome
                    ? 'bg-muted text-foreground'
                    : 'text-muted-foreground hover:text-foreground'
                )}
              >
                主页
              </Link>
              <Link
                to='/docs'
                className={cn(
                  'inline-flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-sm font-medium transition-colors',
                  isDocs
                    ? 'bg-muted text-foreground'
                    : 'text-muted-foreground hover:text-foreground'
                )}
              >
                <BookOpen className='size-3.5' />
                文档
              </Link>
            </nav>
          )}
        </div>
        <div className='flex items-center gap-2'>
          <LanguageSwitcher />
          <ConfigDrawer />
          {showAuthButtons &&
            (user ? (
              <Button size='sm' render={<Link to='/dashboard/overview' />}>
                进入控制台
                <ArrowRight className='ms-1.5 size-3.5' />
              </Button>
            ) : (
              <Button size='sm' render={<Link to='/sign-in' />}>
                管理员登录
                <ArrowRight className='ms-1.5 size-3.5' />
              </Button>
            ))}
        </div>
      </div>
    </header>
  )
}
