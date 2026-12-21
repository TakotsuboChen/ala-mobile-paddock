import { X } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'

export interface DocLightboxImage {
  src: string
  alt?: string
}

interface DocImageLightboxProps {
  image: DocLightboxImage | null
  onClose: () => void
}

const DRAG_ACTIVATION_PX = 6
const SWIPE_DISMISS_DISTANCE_PX = 60
const SWIPE_FLICK_DISTANCE_PX = 28
const SWIPE_FLICK_MAX_MS = 240
const WHEEL_DISMISS_THRESHOLD_PX = 24

function DocImageLightboxModal({
  image,
  onClose,
}: {
  image: DocLightboxImage
  onClose: () => void
}) {
  const overlayRef = useRef<HTMLDivElement | null>(null)
  const onCloseRef = useRef(onClose)

  const [offset, setOffset] = useState<{ x: number; y: number }>({ x: 0, y: 0 })
  const [dragging, setDragging] = useState(false)

  const activePointersRef = useRef<Set<number>>(new Set())
  const dragStateRef = useRef<{
    pointerId: number
    startX: number
    startY: number
    startTime: number
    moved: boolean
  } | null>(null)
  const suppressNextClickRef = useRef(false)
  const wheelAccumRef = useRef(0)

  useEffect(() => {
    onCloseRef.current = onClose
  }, [onClose])

  // Lock page scroll & handle Escape key while open.
  useEffect(() => {
    const prevOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'

    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        onCloseRef.current()
      }
    }

    window.addEventListener('keydown', handleKeyDown)
    return () => {
      document.body.style.overflow = prevOverflow
      window.removeEventListener('keydown', handleKeyDown)
    }
  }, [])

  // Dismiss on desktop wheel / trackpad scroll swipe without scrolling the underlying document.
  useEffect(() => {
    const el = overlayRef.current
    if (!el) return

    const handleWheel = (e: WheelEvent) => {
      e.preventDefault()
      wheelAccumRef.current += Math.abs(e.deltaY) + Math.abs(e.deltaX)
      if (wheelAccumRef.current >= WHEEL_DISMISS_THRESHOLD_PX) {
        wheelAccumRef.current = 0
        onCloseRef.current()
      }
    }

    el.addEventListener('wheel', handleWheel, { passive: false })
    return () => {
      el.removeEventListener('wheel', handleWheel)
    }
  }, [])

  const handlePointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.pointerType === 'mouse' && e.button !== 0) return
    if ((e.target as HTMLElement | null)?.closest('[data-lightbox-close]')) {
      return
    }

    activePointersRef.current.add(e.pointerId)
    if (activePointersRef.current.size > 1) {
      // Multi-touch (e.g. pinch): cancel single-finger swipe-to-dismiss.
      dragStateRef.current = null
      setDragging(false)
      setOffset({ x: 0, y: 0 })
      return
    }

    dragStateRef.current = {
      pointerId: e.pointerId,
      startX: e.clientX,
      startY: e.clientY,
      startTime: performance.now(),
      moved: false,
    }
    try {
      e.currentTarget.setPointerCapture(e.pointerId)
    } catch {
      // Ignore synthetic / unsupported pointer capture errors.
    }
  }

  const handlePointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    const state = dragStateRef.current
    if (!state || state.pointerId !== e.pointerId) return
    if (activePointersRef.current.size > 1) return

    const dx = e.clientX - state.startX
    const dy = e.clientY - state.startY
    const dist = Math.hypot(dx, dy)

    if (!state.moved && dist >= DRAG_ACTIVATION_PX) {
      state.moved = true
      setDragging(true)
    }
    if (state.moved) {
      setOffset({ x: dx, y: dy })
    }
  }

  const finishPointer = (
    e: React.PointerEvent<HTMLDivElement>,
    cancelled: boolean
  ) => {
    activePointersRef.current.delete(e.pointerId)
    const state = dragStateRef.current
    if (!state || state.pointerId !== e.pointerId) return

    dragStateRef.current = null
    setDragging(false)

    if (e.currentTarget.hasPointerCapture(e.pointerId)) {
      try {
        e.currentTarget.releasePointerCapture(e.pointerId)
      } catch {
        // Ignore release errors.
      }
    }

    if (cancelled || !state.moved) {
      setOffset({ x: 0, y: 0 })
      return
    }

    const dx = e.clientX - state.startX
    const dy = e.clientY - state.startY
    const dist = Math.hypot(dx, dy)
    const elapsed = performance.now() - state.startTime

    suppressNextClickRef.current = true
    window.setTimeout(() => {
      suppressNextClickRef.current = false
    }, 0)

    const shouldDismiss =
      dist >= SWIPE_DISMISS_DISTANCE_PX ||
      (dist >= SWIPE_FLICK_DISTANCE_PX && elapsed <= SWIPE_FLICK_MAX_MS)

    if (shouldDismiss) {
      onCloseRef.current()
    } else {
      setOffset({ x: 0, y: 0 })
    }
  }

  const handleClick = () => {
    if (suppressNextClickRef.current) {
      suppressNextClickRef.current = false
      return
    }
    onClose()
  }

  const dragDistance = Math.hypot(offset.x, offset.y)
  const backdropAlpha = Math.max(
    0.18,
    0.86 * (1 - Math.min(dragDistance / 280, 0.78))
  )
  const imageScale = 1 - Math.min(dragDistance / 900, 0.12)

  return createPortal(
    <div
      ref={overlayRef}
      role='dialog'
      aria-modal='true'
      aria-label={image.alt ? `查看大图：${image.alt}` : '查看大图'}
      onPointerDown={handlePointerDown}
      onPointerMove={handlePointerMove}
      onPointerUp={(e) => finishPointer(e, false)}
      onPointerCancel={(e) => finishPointer(e, true)}
      onClick={handleClick}
      style={{
        backgroundColor: `rgba(0, 0, 0, ${backdropAlpha.toFixed(3)})`,
        touchAction: 'none',
      }}
      className='animate-in fade-in-0 fixed inset-0 z-50 flex cursor-zoom-out flex-col items-center justify-center p-4 backdrop-blur-xs duration-150 select-none sm:p-6'
    >
      <button
        type='button'
        data-lightbox-close='true'
        aria-label='关闭大图'
        onClick={(e) => {
          e.stopPropagation()
          onClose()
        }}
        className='fixed top-4 right-4 z-10 flex size-9 cursor-pointer items-center justify-center rounded-full bg-white/15 text-white transition-colors hover:bg-white/25'
      >
        <X className='size-5' />
      </button>

      <img
        src={image.src}
        alt={image.alt ?? ''}
        draggable={false}
        style={{
          transform: `translate3d(${offset.x}px, ${offset.y}px, 0) scale(${imageScale.toFixed(4)})`,
          transition: dragging
            ? 'none'
            : 'transform 180ms cubic-bezier(0.2, 0.8, 0.2, 1)',
        }}
        className='max-h-[88svh] max-w-[94vw] rounded-lg object-contain shadow-2xl will-change-transform'
      />

      {image.alt && (
        <div className='pointer-events-none mt-3 max-w-[85vw] truncate rounded-full bg-black/45 px-3 py-1 text-xs text-white/85'>
          {image.alt}
        </div>
      )}
    </div>,
    document.body
  )
}

export function DocImageLightbox({ image, onClose }: DocImageLightboxProps) {
  if (!image?.src || typeof document === 'undefined') {
    return null
  }
  return <DocImageLightboxModal key={image.src} image={image} onClose={onClose} />
}
