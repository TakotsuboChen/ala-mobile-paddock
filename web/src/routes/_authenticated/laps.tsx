import { createFileRoute } from '@tanstack/react-router'

import { LapsPage } from '@/features/laps'

export const Route = createFileRoute('/_authenticated/laps')({
  component: LapsPage,
})
