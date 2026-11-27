import { createFileRoute } from '@tanstack/react-router'

import { SettingsSystemInfoPage } from '@/features/system-settings/system-info'

export const Route = createFileRoute('/_authenticated/system-settings/system-info')({
  component: SettingsSystemInfoPage,
})
