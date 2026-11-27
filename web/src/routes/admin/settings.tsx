import { createFileRoute, redirect } from '@tanstack/react-router'

export const Route = createFileRoute('/admin/settings')({
  beforeLoad: () => {
    throw redirect({ to: '/system-settings/site' })
  },
})
