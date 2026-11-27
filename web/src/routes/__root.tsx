import { type QueryClient } from '@tanstack/react-query'
import { createRootRouteWithContext, Outlet } from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'

import { NavigationProgress } from '@/components/navigation-progress'
import { Button } from '@/components/ui/button'
import { Toaster } from '@/components/ui/sonner'
import { bootstrapAuthentication } from '@/lib/auth-session'

function RootErrorComponent() {
  const { t } = useTranslation()
  return (
    <div className='flex min-h-svh flex-col items-center justify-center gap-3 p-6 text-center'>
      <h2 className='text-xl font-semibold'>页面渲染出现异常</h2>
      <p className='text-muted-foreground text-sm'>请尝试刷新页面或重新进入。</p>
      <Button type='button' onClick={() => window.location.reload()}>
        {t('Continue')}
      </Button>
    </div>
  )
}

export const Route = createRootRouteWithContext<{
  queryClient: QueryClient
}>()({
  beforeLoad: async () => {
    await bootstrapAuthentication()
  },
  errorComponent: RootErrorComponent,
  component: () => (
    <>
      <NavigationProgress />
      <Outlet />
      <Toaster duration={4500} />
    </>
  ),
})
