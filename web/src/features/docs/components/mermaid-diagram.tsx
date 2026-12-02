import { Code2, Eye, Network } from 'lucide-react'
import { useEffect, useId, useState } from 'react'

import { CopyButton } from '@/components/copy-button'
import { Button } from '@/components/ui/button'
import { useTheme } from '@/context/theme-provider'
import { cn } from '@/lib/utils'

interface MermaidDiagramProps {
  code: string
  className?: string
  showHeader?: boolean
}

export function MermaidDiagram({
  code,
  className,
  showHeader = true,
}: MermaidDiagramProps) {
  const { resolvedTheme } = useTheme()
  const rawId = useId()
  const renderId = `mmd-${rawId.replace(/[^a-zA-Z0-9_-]/g, '')}`

  const [renderState, setRenderState] = useState<{
    code: string
    theme: string
    svg: string
    error: string
  }>({
    code: '',
    theme: '',
    svg: '',
    error: '',
  })
  const [showSource, setShowSource] = useState(false)

  const trimmed = code.trim()
  const themeKey = resolvedTheme === 'dark' ? 'dark' : 'default'

  useEffect(() => {
    if (!trimmed) return
    let cancelled = false

    const timer = window.setTimeout(async () => {
      try {
        const mermaidMod = await import('mermaid')
        const mermaid = mermaidMod.default
        mermaid.initialize({
          startOnLoad: false,
          securityLevel: 'strict',
          theme: themeKey,
        })
        await mermaid.parse(trimmed)
        const result = await mermaid.render(`${renderId}-${Date.now()}`, trimmed)
        if (!cancelled) {
          setRenderState({
            code: trimmed,
            theme: themeKey,
            svg: result.svg,
            error: '',
          })
        }
      } catch (err) {
        if (!cancelled) {
          const msg = err instanceof Error ? err.message : String(err)
          setRenderState({
            code: trimmed,
            theme: themeKey,
            svg: '',
            error: msg || 'Mermaid 语法解析失败',
          })
        }
      }
    }, 120)

    return () => {
      cancelled = true
      window.clearTimeout(timer)
    }
  }, [trimmed, renderId, themeKey])

  const isCurrent =
    Boolean(trimmed) &&
    renderState.code === trimmed &&
    renderState.theme === themeKey
  const activeSvg = isCurrent ? renderState.svg : ''
  const activeError = isCurrent ? renderState.error : ''

  return (
    <div
      className={cn(
        'border-border bg-card my-4 overflow-hidden rounded-xl border',
        className
      )}
    >
      {showHeader && (
        <div className='border-border/70 bg-muted/40 flex items-center justify-between border-b px-3 py-1.5'>
          <span className='text-muted-foreground flex items-center gap-1.5 text-xs font-medium'>
            <Network className='size-3.5' />
            Mermaid 图表
          </span>
          <div className='flex items-center gap-1'>
            <Button
              type='button'
              variant='ghost'
              size='xs'
              onClick={() => setShowSource((prev) => !prev)}
            >
              {showSource ? (
                <>
                  <Eye className='size-3' />
                  图表
                </>
              ) : (
                <>
                  <Code2 className='size-3' />
                  源码
                </>
              )}
            </Button>
            <CopyButton
              value={code}
              size='icon'
              className='size-6'
              iconClassName='size-3'
              tooltip='复制 Mermaid 源码'
            />
          </div>
        </div>
      )}

      {showSource ? (
        <pre className='text-foreground overflow-x-auto p-4 font-mono text-xs leading-relaxed'>
          <code>{code}</code>
        </pre>
      ) : !trimmed ? (
        <div className='text-muted-foreground p-6 text-center text-xs'>
          空白 Mermaid 代码块
        </div>
      ) : activeError ? (
        <div className='space-y-2 p-4 text-xs'>
          <div className='text-destructive font-medium'>
            图表渲染失败：{activeError}
          </div>
          <pre className='bg-muted/60 text-muted-foreground overflow-x-auto rounded-lg p-3 font-mono'>
            <code>{code}</code>
          </pre>
        </div>
      ) : activeSvg ? (
        <div
          className='flex justify-center overflow-x-auto p-4 [&_svg]:h-auto [&_svg]:max-w-full'
          dangerouslySetInnerHTML={{ __html: activeSvg }}
        />
      ) : (
        <div className='text-muted-foreground p-6 text-center text-xs'>
          正在渲染 Mermaid 图表…
        </div>
      )}
    </div>
  )
}
