import { SYSTEM_SETTINGS_SIDEBAR_VIEW } from '../config/system-settings.config'
import type { SidebarView } from '../types'

const SIDEBAR_VIEWS: readonly SidebarView[] = [SYSTEM_SETTINGS_SIDEBAR_VIEW]

export function resolveSidebarView(pathname: string): SidebarView | null {
  return SIDEBAR_VIEWS.find((view) => view.pathPattern.test(pathname)) ?? null
}
