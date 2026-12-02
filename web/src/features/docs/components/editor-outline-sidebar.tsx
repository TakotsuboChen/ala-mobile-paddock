import { Hash, ListTree, PanelRightClose } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

export interface EditorOutlineItem {
  key: string
  level: number
  text: string
  pos?: number
  line?: number
}

interface EditorOutlineSidebarProps {
  items: EditorOutlineItem[]
  activeKey?: string
  wordCount: number
  charCount: number
  onSelect: (item: EditorOutlineItem) => void
  onClose?: () => void
  className?: string
}

export function EditorOutlineSidebar({
  items,
  activeKey,
  wordCount,
  charCount,
  onSelect,
  onClose,
  className,
}: EditorOutlineSidebarProps) {
  const minLevel =
    items.length > 0 ? Math.min(...items.map((item) => item.level)) : 1

  return (
    <aside
      aria-label='编辑器文档标题层级大纲'
      className={cn(
        'border-border bg-muted/20 flex flex-col lg:border-l',
        className
      )}
    >
      <div className='border-border/80 flex items-center justify-between border-b px-3.5 py-2.5'>
        <div className='flex items-center gap-1.5 text-xs font-semibold tracking-wide'>
          <ListTree className='text-primary size-3.5' />
          标题层级大纲
          <span className='bg-muted text-muted-foreground rounded px-1.5 py-0.5 text-[10px] tabular-nums'>
            {items.length}
          </span>
        </div>
        {onClose && (
          <Button
            type='button'
            variant='ghost'
            size='icon-xs'
            onClick={onClose}
            title='收起大纲侧栏'
          >
            <PanelRightClose className='size-3.5' />
          </Button>
        )}
      </div>

      <div className='flex-1 overflow-y-auto p-2.5'>
        {items.length === 0 ? (
          <div className='text-muted-foreground flex flex-col items-center justify-center gap-1.5 px-3 py-10 text-center text-xs'>
            <Hash className='size-4 opacity-50' />
            <span>暂无标题</span>
            <span className='text-[11px] opacity-80'>
              使用 # / ## / ### 添加标题，大纲将实时同步
            </span>
          </div>
        ) : (
          <ul className='space-y-0.5'>
            {items.map((item) => {
              const indent = Math.max(0, item.level - minLevel)
              const isActive = activeKey === item.key
              return (
                <li key={item.key}>
                  <button
                    type='button'
                    onClick={() => onSelect(item)}
                    style={{ paddingLeft: `${0.5 + indent * 0.75}rem` }}
                    title={`H${item.level}: ${item.text}`}
                    className={cn(
                      'hover:bg-muted/80 flex w-full items-center gap-1.5 rounded-md py-1.5 pr-2 text-left text-xs transition-colors',
                      isActive
                        ? 'bg-primary/10 text-primary font-medium'
                        : 'text-muted-foreground hover:text-foreground'
                    )}
                  >
                    <span
                      className={cn(
                        'shrink-0 rounded px-1 font-mono text-[10px]',
                        isActive
                          ? 'bg-primary/15 text-primary'
                          : 'bg-muted text-muted-foreground'
                      )}
                    >
                      H{item.level}
                    </span>
                    <span className='truncate'>{item.text}</span>
                  </button>
                </li>
              )
            })}
          </ul>
        )}
      </div>

      <div className='border-border/80 text-muted-foreground flex items-center justify-between border-t px-3.5 py-2 text-[11px] tabular-nums'>
        <span>{charCount} 字符</span>
        <span>约 {wordCount} 词</span>
      </div>
    </aside>
  )
}
