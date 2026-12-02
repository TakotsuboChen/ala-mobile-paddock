import { NodeViewContent, NodeViewWrapper, type ReactNodeViewProps } from '@tiptap/react'
import katex from 'katex'
import { Code2, Eye } from 'lucide-react'
import { useState } from 'react'

import { CopyButton } from '@/components/copy-button'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

import { MermaidDiagram } from './mermaid-diagram'

const CODE_LANGUAGES = [
  { value: '', label: '纯文本 (text)' },
  { value: 'mermaid', label: 'Mermaid 图表' },
  { value: 'math', label: 'KaTeX 数学块' },
  { value: 'bash', label: 'Bash / Shell' },
  { value: 'typescript', label: 'TypeScript' },
  { value: 'javascript', label: 'JavaScript' },
  { value: 'go', label: 'Go' },
  { value: 'sql', label: 'SQL' },
  { value: 'json', label: 'JSON' },
  { value: 'yaml', label: 'YAML' },
  { value: 'markdown', label: 'Markdown' },
  { value: 'css', label: 'CSS' },
  { value: 'html', label: 'HTML' },
  { value: 'rust', label: 'Rust' },
  { value: 'kotlin', label: 'Kotlin' },
  { value: 'c', label: 'C / C++' },
]

export function CodeBlockNodeView({ node, updateAttributes }: ReactNodeViewProps) {
  const language = String(node.attrs.language || '').toLowerCase()
  const codeText = node.textContent || ''
  const isMermaid = language === 'mermaid'
  const isMath = language === 'math'
  const isDiagramOrMath = isMermaid || isMath

  // If newly inserted empty mermaid/math block, keep code visible so user can type immediately.
  const [showCodeInDiagram, setShowCodeInDiagram] = useState<boolean>(
    codeText.trim().length === 0
  )

  const renderedMathHtml = isMath
    ? (() => {
        try {
          return katex.renderToString(codeText.trim(), {
            displayMode: true,
            throwOnError: false,
          })
        } catch {
          return ''
        }
      })()
    : ''

  return (
    <NodeViewWrapper className='border-border bg-muted/30 my-4 overflow-hidden rounded-xl border'>
      <div
        contentEditable={false}
        className='border-border/70 bg-muted/50 flex flex-wrap items-center justify-between gap-2 border-b px-3 py-1.5 select-none'
      >
        <div className='flex items-center gap-2'>
          <select
            aria-label='代码块语言'
            value={language}
            onChange={(e) => {
              const nextLang = e.target.value || null
              updateAttributes({ language: nextLang })
              if (nextLang === 'mermaid' || nextLang === 'math') {
                setShowCodeInDiagram(true)
              }
            }}
            className='border-border bg-background text-foreground h-6 rounded-md border px-1.5 font-mono text-xs outline-none'
          >
            {CODE_LANGUAGES.map((item) => (
              <option key={item.value || 'plain'} value={item.value}>
                {item.label}
              </option>
            ))}
            {language && !CODE_LANGUAGES.some((i) => i.value === language) && (
              <option value={language}>{language}</option>
            )}
          </select>
        </div>

        <div className='flex items-center gap-1'>
          {isDiagramOrMath && (
            <Button
              type='button'
              variant='ghost'
              size='xs'
              onClick={() => setShowCodeInDiagram((prev) => !prev)}
            >
              {showCodeInDiagram ? (
                <>
                  <Eye className='size-3' />
                  仅看渲染
                </>
              ) : (
                <>
                  <Code2 className='size-3' />
                  编辑代码
                </>
              )}
            </Button>
          )}
          <CopyButton
            value={codeText}
            size='icon'
            className='size-6'
            iconClassName='size-3'
            tooltip='复制代码块'
          />
        </div>
      </div>

      {/* Keep NodeViewContent mounted at all times so ProseMirror state stays valid */}
      <pre
        className={cn(
          'bg-muted/20 overflow-x-auto p-3.5 font-mono text-[13px] leading-relaxed',
          isDiagramOrMath && !showCodeInDiagram
            ? 'pointer-events-none m-0 h-0 max-h-0 overflow-hidden border-0 p-0 opacity-0'
            : ''
        )}
      >
        <NodeViewContent as='div' />
      </pre>

      {isMermaid && (
        <div
          contentEditable={false}
          className={cn(showCodeInDiagram ? 'border-border/70 border-t' : '')}
        >
          <MermaidDiagram
            code={codeText}
            showHeader={false}
            className='my-0 rounded-none border-0'
          />
        </div>
      )}

      {isMath && (
        <div
          contentEditable={false}
          className={cn(
            'bg-card overflow-x-auto p-4 text-center',
            showCodeInDiagram ? 'border-border/70 border-t' : ''
          )}
        >
          {renderedMathHtml ? (
            <div dangerouslySetInnerHTML={{ __html: renderedMathHtml }} />
          ) : (
            <div className='text-muted-foreground text-xs'>空白数学公式块</div>
          )}
        </div>
      )}
    </NodeViewWrapper>
  )
}
