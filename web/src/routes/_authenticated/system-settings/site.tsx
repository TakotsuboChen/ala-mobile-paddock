import { createFileRoute } from '@tanstack/react-router'

import { SettingsSitePage } from '@/features/system-settings/site'

export const Route = createFileRoute('/_authenticated/system-settings/site')({
  component: SettingsSitePage,
})
