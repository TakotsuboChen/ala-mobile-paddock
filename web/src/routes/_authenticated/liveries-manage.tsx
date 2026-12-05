import { createFileRoute } from '@tanstack/react-router'

import { AdminLiveriesManagePage } from '@/features/liveries/admin-liveries-page'

export const Route = createFileRoute('/_authenticated/liveries-manage')({
  component: AdminLiveriesManagePage,
})
