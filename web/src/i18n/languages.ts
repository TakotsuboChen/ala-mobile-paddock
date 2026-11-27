export const INTERFACE_LANGUAGE_OPTIONS = [
  { code: 'zhCN', label: '简体中文' },
  { code: 'en', label: 'English' },
] as const

export function normalizeInterfaceLanguage(lang?: string): string {
  const lower = (lang || '').toLowerCase()
  if (lower.startsWith('en')) return 'en'
  return 'zhCN'
}

export function convertDetectedLanguage(lang: string): string {
  return normalizeInterfaceLanguage(lang)
}
