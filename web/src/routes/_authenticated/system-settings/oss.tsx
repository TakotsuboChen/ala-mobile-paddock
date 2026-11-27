import { createFileRoute } from '@tanstack/react-router'

import { SettingsOSSPage } from '@/features/system-settings/oss'

export const Route = createFileRoute('/_authenticated/system-settings/oss')({
  component: SettingsOSSPage,
})
