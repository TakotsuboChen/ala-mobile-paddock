import { Link } from '@tanstack/react-router'

import { useSystemConfig } from '@/hooks/use-system-config'
import { cn } from '@/lib/utils'

import { CamdaWordmarkLogo } from './camda-wordmark-logo'

type SystemBrandProps = {
  to?: string
  showLogo?: boolean
  syncDocumentTitle?: boolean
  className?: string
  logoClassName?: string
}

export function SystemBrand({
  to = '/',
  showLogo = true,
  syncDocumentTitle = true,
  className,
  logoClassName,
}: SystemBrandProps) {
  const { systemName } = useSystemConfig({
    syncTitle: syncDocumentTitle,
  })

  return (
    <Link
      to={to}
      aria-label={systemName}
      title={systemName}
      className={cn(
        'inline-flex items-center transition-opacity hover:opacity-80',
        className
      )}
    >
      {showLogo && (
        <CamdaWordmarkLogo
          label={systemName}
          className={cn('h-4 sm:h-5', logoClassName)}
        />
      )}
    </Link>
  )
}
