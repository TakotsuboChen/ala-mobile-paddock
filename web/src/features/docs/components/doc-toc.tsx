import { ListTree } from 'lucide-react'
import { useEffect, useState } from 'react'

import { cn } from '@/lib/utils'

import type { TocHeading } from './toc-utils'

interface DocTocProps {
  headings: TocHeading[]
  hideTitle?: boolean
  onItemSelect?: (id: string) => void
  className?: string
}

export function DocToc({
  headings,
  hideTitle = false,
  onItemSelect,
  className,
}: DocTocProps) {
  const [activeId, setActiveId] = useState<string>('')

  useEffect(() => {
    if (headings.length === 0) return

    const observer = new IntersectionObserver(
      (entries) => {
        const visible = entries
          .filter((e) => e.isIntersecting)
          .sort((a, b) => a.boundingClientRect.top - b.boundingClientRect.top)
        if (visible.length > 0 && visible[0].target.id) {
          setActiveId(visible[0].target.id)
        }
      },
      {
        rootMargin: '-72px 0px -65% 0px',
        threshold: [0, 1],
      }
    )

    for (const h of headings) {
      const el = document.getElementById(h.id)
      if (el) observer.observe(el)
    }

    return () => observer.disconnect()
  }, [headings])

  if (headings.length === 0) return null

  const minLevel = Math.min(...headings.map((h) => h.level))

  return (
    <nav aria-label='目录大纲' className={cn('space-y-2.5 text-sm', className)}>
      {!hideTitle && (
        <div className='text-muted-foreground flex items-center gap-1.5 text-xs font-semibold tracking-wide uppercase'>
          <ListTree className='size-3.5' />
          本页目录
        </div>
      )}
      <ul className='border-border/70 space-y-1 border-l'>
        {headings.map((h) => {
          const indent = Math.max(0, h.level - minLevel)
          const isActive = activeId === h.id
          return (
            <li key={h.id}>
              <a
                href={`#${h.id}`}
                onClick={(e) => {
                  e.preventDefault()
                  setActiveId(h.id)
                  window.history.replaceState(null, '', `#${h.id}`)
                  if (onItemSelect) {
                    onItemSelect(h.id)
                    return
                  }
                  const target = document.getElementById(h.id)
                  if (target) {
                    target.scrollIntoView({ behavior: 'smooth', block: 'start' })
                  }
                }}
                style={{ paddingLeft: `${0.75 + indent * 0.75}rem` }}
                className={cn(
                  '-ml-px block truncate border-l-2 py-1 pr-2 text-[13px] transition-colors',
                  isActive
                    ? 'border-primary text-primary font-medium'
                    : 'text-muted-foreground hover:text-foreground border-transparent'
                )}
              >
                {h.text}
              </a>
            </li>
          )
        })}
      </ul>
    </nav>
  )
}
