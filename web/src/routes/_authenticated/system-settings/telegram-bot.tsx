import { createFileRoute } from '@tanstack/react-router'

import { SettingsTelegramBotPage } from '@/features/system-settings/telegram-bot'

export const Route = createFileRoute('/_authenticated/system-settings/telegram-bot')({
  component: SettingsTelegramBotPage,
})
