import { createFileRoute } from '@tanstack/react-router'

import { SettingsBotRulesPage } from '@/features/system-settings/bot-rules'

export const Route = createFileRoute('/_authenticated/system-settings/bot-rules')({
  component: SettingsBotRulesPage,
})
