import { createFileRoute } from '@tanstack/react-router'

import { SettingsLiveryStoragePage } from '@/features/system-settings/livery-storage'

export const Route = createFileRoute('/_authenticated/system-settings/livery-storage')({
  component: SettingsLiveryStoragePage,
})
