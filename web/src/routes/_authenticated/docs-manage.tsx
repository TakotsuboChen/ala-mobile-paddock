import { createFileRoute } from '@tanstack/react-router'

import { AdminDocsManagePage } from '@/features/docs/admin-docs-page'

export const Route = createFileRoute('/_authenticated/docs-manage')({
  component: AdminDocsManagePage,
})
