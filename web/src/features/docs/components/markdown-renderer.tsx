import 'katex/dist/katex.min.css'
import '../docs-prose.css'

import katex from 'katex'
import { isValidElement, memo, type ReactNode, useState } from 'react'
import ReactMarkdown, { type Components } from 'react-markdown'
import rehypeHighlight from 'rehype-highlight'
import rehypeKatex from 'rehype-katex'
import rehypeSlug from 'rehype-slug'
import remarkGfm from 'remark-gfm'
import remarkMath from 'remark-math'

import { CopyButton } from '@/components/copy-button'
import { cn } from '@/lib/utils'

import { DocImageLightbox, type DocLightboxImage } from './doc-image-lightbox'
import { MermaidDiagram } from './mermaid-diagram'

interface MarkdownRendererProps {
  content: string
  className?: string
}

function extractNodeText(node: ReactNode): string {
  if (typeof node === 'string' || typeof node === 'number') {
    return String(node)
  }
  if (Array.isArray(node)) {
    return node.map(extractNodeText).join('')
  }
  if (isValidElement<{ children?: ReactNode }>(node)) {
    return extractNodeText(node.props.children)
  }
  return ''
}

function MathCodeBlock({ latex }: { latex: string }) {
  let html = ''
  let failed = false
  try {
    html = katex.renderToString(latex.trim(), {
      displayMode: true,
      throwOnError: false,
    })
  } catch {
    failed = true
  }

  if (failed || !html) {
    return (
      <pre className='border-border bg-muted/40 my-4 overflow-x-auto rounded-xl border p-4 font-mono text-xs'>
        <code>{latex}</code>
      </pre>
    )
  }

  return (
    <div
      className='my-4 overflow-x-auto py-2 text-center'
      dangerouslySetInnerHTML={{ __html: html }}
    />
  )
}

const REMARK_PLUGINS = [remarkGfm, remarkMath]

const REHYPE_PLUGINS: Parameters<typeof ReactMarkdown>[0]['rehypePlugins'] = [
  rehypeSlug,
  rehypeKatex,
  [
    rehypeHighlight,
    {
      detect: false,
      ignoreMissing: true,
      plainText: ['mermaid', 'math'],
    },
  ],
]

const MARKDOWN_COMPONENTS: Components = {
  pre({ children }) {
    const child = Array.isArray(children) ? children[0] : children
    if (isValidElement<{ className?: string; children?: ReactNode }>(child)) {
      const cls = child.props.className ?? ''
      const langMatch = /language-([^\s]+)/.exec(cls)
      const lang = langMatch?.[1]?.toLowerCase() ?? ''
      const rawCode = extractNodeText(child.props.children).replace(/\n$/, '')

      if (lang === 'mermaid') {
        return <MermaidDiagram code={rawCode} />
      }
      if (lang === 'math') {
        return <MathCodeBlock latex={rawCode} />
      }

      return (
        <div className='border-border bg-muted/35 my-4 overflow-hidden rounded-xl border'>
          <div className='border-border/70 bg-muted/50 flex items-center justify-between border-b px-3 py-1.5'>
            <span className='text-muted-foreground font-mono text-[11px] uppercase'>
              {lang || 'text'}
            </span>
            <CopyButton
              value={rawCode}
              size='icon'
              className='size-6'
              iconClassName='size-3'
              tooltip='复制代码'
            />
          </div>
          <pre>{children}</pre>
        </div>
      )
    }
    return <pre>{children}</pre>
  },
  table({ children, ...props }) {
    return (
      <div className='docs-table-wrap'>
        <table {...props}>{children}</table>
      </div>
    )
  },
  a({ href, children, ...props }) {
    const isExternal = Boolean(
      href && (href.startsWith('http://') || href.startsWith('https://'))
    )
    return (
      <a
        href={href}
        target={isExternal ? '_blank' : undefined}
        rel={isExternal ? 'noopener noreferrer' : undefined}
        {...props}
      >
        {children}
      </a>
    )
  },
  input({ type, checked, ...props }) {
    if (type === 'checkbox') {
      return (
        <input
          type='checkbox'
          checked={Boolean(checked)}
          readOnly
          disabled
          {...props}
        />
      )
    }
    return <input type={type} {...props} />
  },
}

const MemoMarkdownBody = memo(function MemoMarkdownBody({
  content,
}: {
  content: string
}) {
  return (
    <ReactMarkdown
      remarkPlugins={REMARK_PLUGINS}
      rehypePlugins={REHYPE_PLUGINS}
      components={MARKDOWN_COMPONENTS}
    >
      {content}
    </ReactMarkdown>
  )
})

export function MarkdownRenderer({ content, className }: MarkdownRendererProps) {
  const [lightboxImage, setLightboxImage] = useState<DocLightboxImage | null>(null)

  const handleProseClick = (e: React.MouseEvent<HTMLDivElement>) => {
    const target = e.target
    if (!(target instanceof HTMLImageElement)) return
    if (target.closest('a')) return
    const src = target.getAttribute('src') || target.currentSrc
    if (!src) return
    setLightboxImage({
      src,
      alt: target.getAttribute('alt') || undefined,
    })
  }

  return (
    <div className={cn('docs-prose', className)} onClick={handleProseClick}>
      <MemoMarkdownBody content={content} />
      <DocImageLightbox
        image={lightboxImage}
        onClose={() => setLightboxImage(null)}
      />
    </div>
  )
}
