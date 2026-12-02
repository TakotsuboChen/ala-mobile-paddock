import { createFileRoute } from '@tanstack/react-router'

import { DocsPortalPage } from '@/features/docs'

export const Route = createFileRoute('/docs/')({
  component: () => <DocsPortalPage />,
})
