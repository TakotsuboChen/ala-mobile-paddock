import { Link } from '@tanstack/react-router'

import { Skeleton } from '@/components/ui/skeleton'
import { useSystemConfig } from '@/hooks/use-system-config'
import { cn } from '@/lib/utils'

type SystemBrandProps = {
  to?: string
  showLogo?: boolean
  showTitle?: boolean
  className?: string
  logoClassName?: string
  titleClassName?: string
}

export function SystemBrand({
  to = '/',
  showLogo = true,
  showTitle = true,
  className,
  logoClassName,
  titleClassName,
}: SystemBrandProps) {
  const { systemName, logo, loading } = useSystemConfig()

  const content = (
    <>
      {showLogo && (
        <div className={cn('relative size-7 shrink-0', logoClassName)}>
          {loading ? (
            <Skeleton className='absolute inset-0 rounded-full' />
          ) : (
            <img
              src={logo}
              alt={systemName}
              className='size-full rounded-full object-cover'
            />
          )}
        </div>
      )}
      {showTitle &&
        (loading ? (
          <Skeleton className='h-5 w-20' />
        ) : (
          <span
            className={cn(
              'truncate text-sm font-semibold tracking-tight',
              titleClassName
            )}
          >
            {systemName}
          </span>
        ))}
    </>
  )

  return (
    <Link
      to={to}
      className={cn(
        'flex items-center gap-2 transition-opacity hover:opacity-80',
        className
      )}
    >
      {content}
    </Link>
  )
}
