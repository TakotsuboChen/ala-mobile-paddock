import { createFileRoute } from '@tanstack/react-router'

import { DocsPortalPage } from '@/features/docs'

export const Route = createFileRoute('/docs/$')({
  component: DocsPathRoute,
})

function DocsPathRoute() {
  const { _splat } = Route.useParams()
  return <DocsPortalPage docPath={_splat} />
}
