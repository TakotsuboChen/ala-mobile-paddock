import { ArrowUp } from 'lucide-react'
import { type RefObject, useEffect, useState } from 'react'

import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

interface BackToTopButtonProps {
  /** Optional scroll element ref; defaults to window scroll when omitted. */
  scrollContainerRef?: RefObject<HTMLElement | null>
  /** Scroll offset in pixels before the button becomes visible. */
  threshold?: number
  /** When true, omits fixed corner positioning so caller can stack inside a floating dock. */
  stacked?: boolean
  className?: string
}

export function BackToTopButton({
  scrollContainerRef,
  threshold = 220,
  stacked = false,
  className,
}: BackToTopButtonProps) {
  const [visible, setVisible] = useState(false)

  useEffect(() => {
    const container = scrollContainerRef?.current
    const readScrollTop = () => {
      if (container) return container.scrollTop
      return window.scrollY || document.documentElement.scrollTop || 0
    }

    const handleScroll = () => {
      setVisible(readScrollTop() > threshold)
    }

    handleScroll()
    const target: Window | HTMLElement = container ?? window
    target.addEventListener('scroll', handleScroll, { passive: true })
    return () => target.removeEventListener('scroll', handleScroll)
  }, [scrollContainerRef, threshold])

  if (!visible) return null

  const handleClick = () => {
    const container = scrollContainerRef?.current
    if (container) {
      container.scrollTo({ top: 0, behavior: 'smooth' })
      return
    }
    window.scrollTo({ top: 0, behavior: 'smooth' })
  }

  return (
    <Button
      type='button'
      size='icon'
      variant='outline'
      onClick={handleClick}
      aria-label='回到顶部'
      title='回到顶部'
      className={cn(
        'bg-background/95 hover:bg-accent size-10 rounded-full shadow-lg backdrop-blur-sm transition-transform hover:-translate-y-0.5',
        !stacked && 'fixed right-4 bottom-4 z-30 sm:right-6 sm:bottom-6',
        className
      )}
    >
      <ArrowUp className='size-4' />
    </Button>
  )
}
