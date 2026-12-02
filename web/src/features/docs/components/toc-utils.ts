import GithubSlugger from 'github-slugger'

export interface TocHeading {
  id: string
  text: string
  level: number
  line: number
}

function stripInlineMarkdown(raw: string): string {
  return raw
    .replace(/!\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
    .replace(/`([^`]+)`/g, '$1')
    .replace(/(\*\*|__|\*|_|~~)(.*?)\1/g, '$2')
    .replace(/\\([\\`*_{}[\]()#+\-.!>~|])/g, '$1')
    .trim()
}

export function extractMarkdownHeadings(
  markdown: string,
  maxLevel = 4
): TocHeading[] {
  if (!markdown) return []
  const slugger = new GithubSlugger()
  const lines = markdown.split(/\r?\n/)
  const headings: TocHeading[] = []
  let activeFence: { char: '`' | '~'; len: number } | null = null

  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i]
    const trimmed = line.trimStart()
    const fenceMatch = /^(?:```+|~~~+)/.exec(trimmed)
    if (fenceMatch) {
      const marker = fenceMatch[0]
      const char = marker[0] as '`' | '~'
      if (!activeFence) {
        activeFence = { char, len: marker.length }
        continue
      }
      if (
        activeFence.char === char &&
        marker.length >= activeFence.len &&
        trimmed.slice(marker.length).trim() === ''
      ) {
        activeFence = null
        continue
      }
    }
    if (activeFence) continue

    const headingMatch = /^(#{1,6})\s+(.+?)\s*#*\s*$/.exec(line)
    if (!headingMatch) continue
    const level = headingMatch[1].length
    if (level > maxLevel) continue
    const text = stripInlineMarkdown(headingMatch[2])
    if (!text) continue
    headings.push({
      id: slugger.slug(text),
      text,
      level,
      line: i + 1,
    })
  }

  return headings
}
