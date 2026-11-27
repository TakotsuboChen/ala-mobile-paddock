import { createFileRoute, redirect } from '@tanstack/react-router'

export const Route = createFileRoute('/admin/laps')({
  beforeLoad: () => {
    throw redirect({ to: '/laps' })
  },
})
