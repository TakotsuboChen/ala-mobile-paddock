import { createFileRoute } from '@tanstack/react-router'

import { SettingsQQBotPage } from '@/features/system-settings/qq-bot'

export const Route = createFileRoute('/_authenticated/system-settings/qq-bot')({
  component: SettingsQQBotPage,
})
