import { createFileRoute, redirect } from '@tanstack/react-router'

import { SignIn } from '@/features/auth/sign-in'
import { useAuthStore } from '@/stores/auth-store'

export const Route = createFileRoute('/sign-in')({
  beforeLoad: () => {
    const { auth } = useAuthStore.getState()
    if (auth.user && auth.accessToken) {
      throw redirect({ to: '/dashboard/overview' })
    }
  },
  component: SignIn,
})
