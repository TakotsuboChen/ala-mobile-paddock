import 'katex/dist/katex.min.css'
import '../docs-prose.css'

import CodeBlockLowlight from '@tiptap/extension-code-block-lowlight'
import Image from '@tiptap/extension-image'
import { TaskItem, TaskList } from '@tiptap/extension-list'
import { Mathematics } from '@tiptap/extension-mathematics'
import { TableKit } from '@tiptap/extension-table'
import { Placeholder } from '@tiptap/extensions'
import { Markdown } from '@tiptap/markdown'
import { EditorContent, ReactNodeViewRenderer, useEditor } from '@tiptap/react'
import StarterKit from '@tiptap/starter-kit'
import katex from 'katex'
import { common, createLowlight } from 'lowlight'
import {
  Bold,
  CheckSquare,
  Code,
  Code2,
  Columns3,
  Download,
  Eye,
  FileCode2,
  Image as ImageIcon,
  Italic,
  Link2,
  List,
  ListOrdered,
  ListTree,
  Loader2,
  Minus,
  Network,
  Paperclip,
  Plus,
  Quote,
  Redo2,
  Rows3,
  Save,
  Sigma,
  Sparkles,
  Strikethrough,
  Table as TableIcon,
  Trash2,
  Undo2,
  Upload,
} from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import { cn } from '@/lib/utils'

import {
  buildAssetMarkdownRef,
  formatAssetSize,
  STARTER_DOC_TEMPLATE,
  uploadDocAsset,
} from '../api'
import { CodeBlockNodeView } from './code-block-node-view'
import { DocImageLightbox, type DocLightboxImage } from './doc-image-lightbox'
import {
  type EditorOutlineItem,
  EditorOutlineSidebar,
} from './editor-outline-sidebar'
import { extractMarkdownHeadings } from './toc-utils'

const lowlight = createLowlight(common)

const RichCodeBlock = CodeBlockLowlight.extend({
  addNodeView() {
    return ReactNodeViewRenderer(CodeBlockNodeView)
  },
}).configure({
  lowlight,
  defaultLanguage: null,
})

export type EditorViewMode = 'wysiwyg' | 'source'

interface MarkdownWysiwygEditorProps {
  value: string
  onChange: (markdown: string) => void
  filenameBase?: string
  placeholder?: string
  className?: string
  isSaving?: boolean
  isDirty?: boolean
  saveLabel?: string
  onSave?: () => void
  onSaveShortcut?: () => void
}

type MathEditState = {
  open: boolean
  kind: 'inline' | 'block'
  latex: string
  pos?: number
}

function countWordsAndChars(markdown: string): { words: number; chars: number } {
  const chars = markdown.length
  const trimmed = markdown.trim()
  if (!trimmed) return { words: 0, chars: 0 }
  const cjkCount = (trimmed.match(/[\u4e00-\u9fff\u3400-\u4dbf]/g) || []).length
  const nonCjkWords = trimmed
    .replace(/[\u4e00-\u9fff\u3400-\u4dbf]/g, ' ')
    .split(/\s+/)
    .filter(Boolean).length
  return { words: cjkCount + nonCjkWords, chars }
}

function computeLineFromOffset(text: string, offset: number): number {
  let line = 1
  const limit = Math.min(offset, text.length)
  for (let i = 0; i < limit; i += 1) {
    if (text.charCodeAt(i) === 10) line += 1
  }
  return line
}

export function MarkdownWysiwygEditor({
  value,
  onChange,
  filenameBase = 'document',
  placeholder,
  className,
  isSaving = false,
  isDirty = false,
  saveLabel,
  onSave,
  onSaveShortcut,
}: MarkdownWysiwygEditorProps) {
  const [mode, setMode] = useState<EditorViewMode>('wysiwyg')
  const [showOutline, setShowOutline] = useState<boolean>(() =>
    typeof window !== 'undefined' ? window.innerWidth >= 1024 : true
  )
  const [activeOutlineKey, setActiveOutlineKey] = useState<string>('')
  const [wysiwygOutline, setWysiwygOutline] = useState<EditorOutlineItem[]>([])
  const [, setSelectionTick] = useState(0)
  const [uploadingCount, setUploadingCount] = useState(0)

  const [linkDialog, setLinkDialog] = useState<{ open: boolean; url: string }>({
    open: false,
    url: '',
  })
  const [imageDialog, setImageDialog] = useState<{
    open: boolean
    url: string
    alt: string
  }>({
    open: false,
    url: '',
    alt: '',
  })
  const [mathDialog, setMathDialog] = useState<MathEditState>({
    open: false,
    kind: 'inline',
    latex: '',
  })
  const [templateConfirmOpen, setTemplateConfirmOpen] = useState(false)
  const [stickyTopOffset, setStickyTopOffset] = useState(48)
  const [lightboxImage, setLightboxImage] = useState<DocLightboxImage | null>(null)

  const lastEmittedRef = useRef<string>(value)
  const valueRef = useRef<string>(value)
  const fileInputRef = useRef<HTMLInputElement | null>(null)
  const imageUploadInputRef = useRef<HTMLInputElement | null>(null)
  const assetUploadInputRef = useRef<HTMLInputElement | null>(null)
  const textareaRef = useRef<HTMLTextAreaElement | null>(null)
  const stickyToolbarRef = useRef<HTMLDivElement | null>(null)
  const onSaveShortcutRef = useRef(onSaveShortcut)
  const onChangeRef = useRef(onChange)
  const editorRef = useRef<ReturnType<typeof useEditor>>(null)
  const uploadFilesRef = useRef<
    (files: File[], targetMode: EditorViewMode, dropPos?: number) => Promise<void>
  >(async () => {})

  useEffect(() => {
    valueRef.current = value
  }, [value])

  useEffect(() => {
    onSaveShortcutRef.current = onSaveShortcut
  }, [onSaveShortcut])

  useEffect(() => {
    onChangeRef.current = onChange
  }, [onChange])

  useEffect(() => {
    const el = stickyToolbarRef.current
    if (!el) return
    const updateHeight = () => {
      const h = Math.ceil(el.getBoundingClientRect().height)
      if (h > 0) setStickyTopOffset(h)
    }
    updateHeight()
    const observer = new ResizeObserver(updateHeight)
    observer.observe(el)
    return () => observer.disconnect()
  }, [])

  const syncWysiwygOutline = useCallback(
    (
      doc: NonNullable<ReturnType<typeof useEditor>>['state']['doc'],
      cursorPos: number
    ) => {
      const items: EditorOutlineItem[] = []
      let currentKey = ''
      doc.descendants((node, pos) => {
        if (node.type.name === 'heading') {
          const level = Number(node.attrs.level || 1)
          const text = node.textContent.trim()
          const key = `pm-${pos}-${level}`
          items.push({
            key,
            level,
            text: text || '(空标题)',
            pos,
          })
          if (pos <= cursorPos) {
            currentKey = key
          }
        }
      })
      setWysiwygOutline(items)
      if (currentKey) {
        setActiveOutlineKey(currentKey)
      } else if (items.length > 0) {
        setActiveOutlineKey(items[0].key)
      } else {
        setActiveOutlineKey('')
      }
    },
    []
  )

  const insertTextAtTextareaCursor = useCallback((snippet: string) => {
    const el = textareaRef.current
    const curVal = valueRef.current
    const start = el ? el.selectionStart : curVal.length
    const end = el ? el.selectionEnd : curVal.length
    const next = curVal.slice(0, start) + snippet + curVal.slice(end)
    lastEmittedRef.current = next
    valueRef.current = next
    onChangeRef.current(next)
    if (el) {
      window.requestAnimationFrame(() => {
        el.focus()
        const pos = start + snippet.length
        el.selectionStart = pos
        el.selectionEnd = pos
      })
    }
  }, [])

  const uploadAndInsertFiles = useCallback(
    async (files: File[], targetMode: EditorViewMode, dropPos?: number) => {
      if (files.length === 0) return
      setUploadingCount((n) => n + files.length)
      let currentDropPos = dropPos

      for (const file of files) {
        try {
          const asset = await uploadDocAsset(file)
          const isImage =
            asset.is_image ?? asset.content_type.toLowerCase().startsWith('image/')

          if (targetMode === 'source') {
            insertTextAtTextareaCursor(`${buildAssetMarkdownRef(asset)}\n`)
          } else {
            const ed = editorRef.current
            if (ed && !ed.isDestroyed) {
              const chain = ed.chain().focus()
              if (currentDropPos !== undefined) {
                chain.setTextSelection(currentDropPos)
                currentDropPos = undefined
              }
              if (isImage) {
                chain
                  .setImage({ src: asset.public_url, alt: asset.filename })
                  .run()
              } else {
                const label = `${asset.filename} (${formatAssetSize(asset.size_bytes)})`
                chain
                  .insertContent([
                    {
                      type: 'text',
                      text: label,
                      marks: [
                        {
                          type: 'link',
                          attrs: { href: asset.public_url },
                        },
                      ],
                    },
                    { type: 'text', text: ' ' },
                  ])
                  .run()
              }
            }
          }
          toast.success(
            `已上传至 ${asset.storage_backend === 'oss' ? 'OSS' : 'S3'}：${asset.filename}`
          )
        } catch {
          // HTTP client handles server error toast; keep loop running for remaining files.
        } finally {
          setUploadingCount((n) => Math.max(0, n - 1))
        }
      }
    },
    [insertTextAtTextareaCursor]
  )

  useEffect(() => {
    uploadFilesRef.current = uploadAndInsertFiles
  }, [uploadAndInsertFiles])

  const extensions = useMemo(
    () => [
      StarterKit.configure({
        codeBlock: false,
        underline: false,
        link: {
          openOnClick: false,
          autolink: true,
        },
      }),
      RichCodeBlock,
      TableKit.configure({
        table: {
          resizable: false,
        },
      }),
      TaskList,
      TaskItem.configure({
        nested: true,
      }),
      Image.configure({
        inline: false,
        allowBase64: false,
      }),
      Mathematics.configure({
        katexOptions: {
          throwOnError: false,
        },
        inlineOptions: {
          onClick: (node, pos) => {
            setMathDialog({
              open: true,
              kind: 'inline',
              latex: String(node.attrs.latex || ''),
              pos,
            })
          },
        },
        blockOptions: {
          onClick: (node, pos) => {
            setMathDialog({
              open: true,
              kind: 'block',
              latex: String(node.attrs.latex || ''),
              pos,
            })
          },
        },
      }),
      Placeholder.configure({
        placeholder:
          placeholder ??
          '直接输入或粘贴 Markdown；支持直接粘贴截图或拖入图片/附件自动上传至 S3…',
      }),
      Markdown.configure({
        markedOptions: {
          gfm: true,
        },
      }),
    ],
    [placeholder]
  )

  const editor = useEditor({
    immediatelyRender: true,
    extensions,
    content: value,
    contentType: 'markdown',
    onCreate({ editor: ed }) {
      syncWysiwygOutline(ed.state.doc, ed.state.selection.from)
    },
    onUpdate({ editor: ed }) {
      const md = ed.getMarkdown()
      lastEmittedRef.current = md
      syncWysiwygOutline(ed.state.doc, ed.state.selection.from)
      onChange(md)
    },
    onSelectionUpdate({ editor: ed }) {
      setSelectionTick((n) => n + 1)
      syncWysiwygOutline(ed.state.doc, ed.state.selection.from)
    },
    editorProps: {
      attributes: {
        class: 'docs-prose px-5 py-4 focus:outline-none',
      },
      handleKeyDown(_view, event) {
        if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 's') {
          event.preventDefault()
          onSaveShortcutRef.current?.()
          return true
        }
        return false
      },
      handleDOMEvents: {
        click(_view, event) {
          if (
            event.button !== 0 ||
            event.metaKey ||
            event.ctrlKey ||
            event.shiftKey ||
            event.altKey
          ) {
            return false
          }
          const target = event.target
          if (target instanceof HTMLImageElement) {
            const src = target.getAttribute('src') || target.currentSrc
            if (src) {
              setLightboxImage({
                src,
                alt: target.getAttribute('alt') || undefined,
              })
            }
          }
          return false
        },
      },
      handlePaste(_view, event) {
        const files = Array.from(event.clipboardData?.files ?? [])
        if (files.length > 0) {
          event.preventDefault()
          void uploadFilesRef.current(files, 'wysiwyg')
          return true
        }
        const html = event.clipboardData?.getData('text/html') ?? ''
        if (html.toLowerCase().includes('data:')) {
          const parsed = new DOMParser().parseFromString(html, 'text/html')
          const dataImgs = Array.from(parsed.querySelectorAll('img')).filter((img) =>
            (img.getAttribute('src') ?? '').trim().toLowerCase().startsWith('data:')
          )
          if (dataImgs.length > 0) {
            event.preventDefault()
            void (async () => {
              const converted: File[] = []
              for (let i = 0; i < dataImgs.length; i += 1) {
                const src = dataImgs[i].getAttribute('src')
                if (!src) continue
                try {
                  const res = await fetch(src)
                  const blob = await res.blob()
                  const ext =
                    blob.type.split('/')[1]?.replace(/[^a-z0-9]/gi, '') || 'png'
                  converted.push(
                    new File([blob], `pasted-image-${i + 1}.${ext}`, {
                      type: blob.type || 'image/png',
                    })
                  )
                } catch {
                  // Ignore unreadable data URL
                }
              }
              if (converted.length > 0) {
                await uploadFilesRef.current(converted, 'wysiwyg')
              } else {
                toast.error('禁止粘贴 Base64 内联图片，请使用图片上传至 S3')
              }
            })()
            return true
          }
        }
        return false
      },
      handleDrop(view, event, _slice, moved) {
        if (!moved && event.dataTransfer?.files?.length) {
          event.preventDefault()
          const files = Array.from(event.dataTransfer.files)
          const coords = view.posAtCoords({
            left: event.clientX,
            top: event.clientY,
          })
          void uploadFilesRef.current(files, 'wysiwyg', coords?.pos)
          return true
        }
        return false
      },
    },
  })

  useEffect(() => {
    editorRef.current = editor
  }, [editor])

  // Keep TipTap synced if parent updates `value` externally while in WYSIWYG mode.
  useEffect(() => {
    if (mode !== 'wysiwyg') return
    if (value === lastEmittedRef.current) return
    lastEmittedRef.current = value
    if (editor && !editor.isDestroyed) {
      editor.commands.setContent(value, {
        emitUpdate: false,
        contentType: 'markdown',
      })
      window.queueMicrotask(() => {
        if (!editor.isDestroyed) {
          syncWysiwygOutline(editor.state.doc, editor.state.selection.from)
        }
      })
    }
  }, [value, mode, editor, syncWysiwygOutline])

  const sourceOutline = useMemo<EditorOutlineItem[]>(() => {
    if (mode !== 'source') return []
    return extractMarkdownHeadings(value, 6).map((h) => ({
      key: `src-${h.line}-${h.id}`,
      level: h.level,
      text: h.text,
      line: h.line,
    }))
  }, [mode, value])

  const activeStats = useMemo(() => countWordsAndChars(value), [value])

  const handleModeSwitch = (nextMode: EditorViewMode) => {
    if (nextMode === mode) return
    if (nextMode === 'source') {
      const md = editor && !editor.isDestroyed ? editor.getMarkdown() : value
      lastEmittedRef.current = md
      onChange(md)
      setMode('source')
      return
    }

    lastEmittedRef.current = value
    if (editor && !editor.isDestroyed) {
      editor.commands.setContent(value, {
        emitUpdate: false,
        contentType: 'markdown',
      })
      syncWysiwygOutline(editor.state.doc, 0)
    }
    setMode('wysiwyg')
  }

  const handleSourceChange = (nextText: string) => {
    lastEmittedRef.current = nextText
    onChange(nextText)
  }

  const handleSourceCursorChange = () => {
    const el = textareaRef.current
    if (!el || mode !== 'source') return
    const curLine = computeLineFromOffset(el.value, el.selectionStart)
    let matched = ''
    for (const item of sourceOutline) {
      if ((item.line ?? 0) <= curLine) matched = item.key
    }
    setActiveOutlineKey(matched || sourceOutline[0]?.key || '')
  }

  const handleOutlineSelect = (item: EditorOutlineItem) => {
    setActiveOutlineKey(item.key)
    if (mode === 'source') {
      const el = textareaRef.current
      if (!el || !item.line) return
      const lines = value.split(/\r?\n/)
      let offset = 0
      for (let i = 0; i < Math.min(item.line - 1, lines.length); i += 1) {
        offset += lines[i].length + 1
      }
      const lineLen = lines[item.line - 1]?.length ?? 0
      el.focus()
      el.setSelectionRange(offset, offset + lineLen)
      const approxLineHeight = 22
      const targetLineTop = Math.max(0, (item.line - 3) * approxLineHeight)
      if (el.scrollHeight > el.clientHeight + 4) {
        el.scrollTo({
          top: targetLineTop,
          behavior: 'smooth',
        })
      } else {
        const scroller = el.closest('[data-docs-scroll-container]')
        if (scroller instanceof HTMLElement) {
          const elRect = el.getBoundingClientRect()
          const scrollerRect = scroller.getBoundingClientRect()
          const scrollTarget =
            scroller.scrollTop +
            (elRect.top - scrollerRect.top) +
            targetLineTop -
            stickyTopOffset -
            16
          scroller.scrollTo({
            top: Math.max(0, scrollTarget),
            behavior: 'smooth',
          })
        }
      }
      return
    }

    if (!editor || editor.isDestroyed || item.pos === undefined) return
    const targetPos = Math.min(item.pos + 1, editor.state.doc.content.size)
    editor.chain().focus().setTextSelection(targetPos).run()
    const dom = editor.view.nodeDOM(item.pos)
    if (dom instanceof HTMLElement) {
      dom.scrollIntoView({ behavior: 'smooth', block: 'center' })
    }
  }

  const applyMarkdownReplace = (nextMd: string) => {
    lastEmittedRef.current = nextMd
    if (editor && !editor.isDestroyed) {
      editor.commands.setContent(nextMd, {
        emitUpdate: false,
        contentType: 'markdown',
      })
      syncWysiwygOutline(editor.state.doc, 0)
    }
    onChange(nextMd)
  }

  const handleImportMarkdownFile = (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    e.target.value = ''
    if (!file) return
    if (file.size > 2 * 1024 * 1024) {
      toast.error('导入的 Markdown 文件不能超过 2 MiB')
      return
    }
    const reader = new FileReader()
    reader.onload = () => {
      if (typeof reader.result !== 'string') return
      applyMarkdownReplace(reader.result)
      toast.success(`已导入 ${file.name}`)
    }
    reader.readAsText(file, 'utf-8')
  }

  const handleExportMarkdownFile = () => {
    const md =
      mode === 'source'
        ? value
        : editor && !editor.isDestroyed
          ? editor.getMarkdown()
          : value
    const blob = new Blob([md], { type: 'text/markdown;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `${filenameBase || 'document'}.md`
    document.body.appendChild(a)
    a.click()
    a.remove()
    URL.revokeObjectURL(url)
    toast.success(`已导出 ${a.download}`)
  }

  const applyStarterTemplate = () => {
    applyMarkdownReplace(STARTER_DOC_TEMPLATE)
    setTemplateConfirmOpen(false)
    toast.success('已填充示例模板')
  }

  const handleInsertStarterTemplate = () => {
    const current =
      mode === 'source'
        ? value
        : editor && !editor.isDestroyed
          ? editor.getMarkdown()
          : value
    if (current.trim() !== '') {
      setTemplateConfirmOpen(true)
      return
    }
    applyStarterTemplate()
  }

  const currentHeadingValue = (() => {
    if (!editor) return 'p'
    for (const lvl of [1, 2, 3, 4] as const) {
      if (editor.isActive('heading', { level: lvl })) return String(lvl)
    }
    return 'p'
  })()

  const saveLink = () => {
    if (!editor) return
    const trimmed = linkDialog.url.trim()
    if (trimmed.toLowerCase().startsWith('data:')) {
      toast.error('禁止嵌入 data: URI 二进制数据，请改用上传附件至 S3')
      return
    }
    if (!trimmed) {
      editor.chain().focus().extendMarkRange('link').unsetLink().run()
    } else {
      editor.chain().focus().extendMarkRange('link').setLink({ href: trimmed }).run()
    }
    setLinkDialog({ open: false, url: '' })
  }

  const saveImage = () => {
    if (!editor) return
    const trimmed = imageDialog.url.trim()
    if (trimmed.toLowerCase().startsWith('data:')) {
      toast.error('纯文本以外的图片请上传至 S3，禁止使用 data: Base64')
      return
    }
    if (trimmed) {
      editor
        .chain()
        .focus()
        .setImage({ src: trimmed, alt: imageDialog.alt.trim() || undefined })
        .run()
    }
    setImageDialog({ open: false, url: '', alt: '' })
  }

  const saveMath = () => {
    if (!editor) return
    const latex = mathDialog.latex.trim()
    if (!latex) {
      setMathDialog((prev) => ({ ...prev, open: false }))
      return
    }
    if (mathDialog.pos !== undefined) {
      if (mathDialog.kind === 'inline') {
        editor
          .chain()
          .focus()
          .setNodeSelection(mathDialog.pos)
          .updateInlineMath({ latex, pos: mathDialog.pos })
          .run()
      } else {
        editor
          .chain()
          .focus()
          .setNodeSelection(mathDialog.pos)
          .updateBlockMath({ latex, pos: mathDialog.pos })
          .run()
      }
    } else if (mathDialog.kind === 'inline') {
      editor.chain().focus().insertInlineMath({ latex }).run()
    } else {
      editor.chain().focus().insertBlockMath({ latex }).run()
    }
    setMathDialog((prev) => ({ ...prev, open: false }))
  }

  const deleteMathNode = () => {
    if (!editor || mathDialog.pos === undefined) return
    if (mathDialog.kind === 'inline') {
      editor.chain().focus().deleteInlineMath({ pos: mathDialog.pos }).run()
    } else {
      editor.chain().focus().deleteBlockMath({ pos: mathDialog.pos }).run()
    }
    setMathDialog((prev) => ({ ...prev, open: false }))
  }

  const mathPreviewHtml = (() => {
    if (!mathDialog.open || !mathDialog.latex.trim()) return ''
    try {
      return katex.renderToString(mathDialog.latex.trim(), {
        displayMode: mathDialog.kind === 'block',
        throwOnError: false,
      })
    } catch {
      return ''
    }
  })()

  const outlineItems = mode === 'source' ? sourceOutline : wysiwygOutline

  return (
    <div
      style={{ '--editor-sticky-top': `${stickyTopOffset}px` } as React.CSSProperties}
      className={cn(
        'border-border bg-card flex flex-col rounded-xl border',
        className
      )}
    >
      {/* Hidden file inputs for S3 upload & markdown import */}
      <input
        ref={fileInputRef}
        type='file'
        accept='.md,.markdown,text/markdown,text/plain'
        className='hidden'
        onChange={handleImportMarkdownFile}
      />
      <input
        ref={imageUploadInputRef}
        type='file'
        accept='image/png,image/jpeg,image/webp,image/gif,image/avif,image/svg+xml'
        multiple
        className='hidden'
        onChange={(e) => {
          const files = Array.from(e.target.files ?? [])
          e.target.value = ''
          if (files.length > 0) {
            setImageDialog({ open: false, url: '', alt: '' })
            void uploadAndInsertFiles(files, mode)
          }
        }}
      />
      <input
        ref={assetUploadInputRef}
        type='file'
        multiple
        className='hidden'
        onChange={(e) => {
          const files = Array.from(e.target.files ?? [])
          e.target.value = ''
          if (files.length > 0) {
            void uploadAndInsertFiles(files, mode)
          }
        }}
      />

      {/* Sticky Top Chrome: Toolbar + Table Controls + Mobile Collapsible Outline */}
      <div className='bg-card/95 sticky top-0 z-20 rounded-t-xl backdrop-blur-sm'>
        <div ref={stickyToolbarRef}>
          {/* Top Toolbar */}
          <div className='border-border bg-muted/50 flex flex-wrap items-center justify-between gap-2 rounded-t-xl border-b px-3 py-2'>
        {mode === 'wysiwyg' && editor ? (
          <div className='flex w-full min-w-0 flex-nowrap items-center gap-1 overflow-x-auto pb-0.5 sm:w-auto sm:max-w-full sm:flex-wrap sm:overflow-visible sm:pb-0'>
            <Button
              type='button'
              variant='ghost'
              size='icon-xs'
              disabled={!editor.can().undo()}
              onClick={() => editor.chain().focus().undo().run()}
              title='撤销'
            >
              <Undo2 className='size-3.5' />
            </Button>
            <Button
              type='button'
              variant='ghost'
              size='icon-xs'
              disabled={!editor.can().redo()}
              onClick={() => editor.chain().focus().redo().run()}
              title='重做'
            >
              <Redo2 className='size-3.5' />
            </Button>

            <div className='bg-border mx-1 h-4 w-px' />

            <select
              aria-label='段落或标题级别'
              value={currentHeadingValue}
              onChange={(e) => {
                const v = e.target.value
                if (v === 'p') {
                  editor.chain().focus().setParagraph().run()
                } else {
                  editor
                    .chain()
                    .focus()
                    .toggleHeading({ level: Number(v) as 1 | 2 | 3 | 4 })
                    .run()
                }
              }}
              className='border-border bg-background text-foreground h-6 rounded-md border px-1.5 text-xs outline-none'
            >
              <option value='p'>正文段落</option>
              <option value='1'>H1 一级标题</option>
              <option value='2'>H2 二级标题</option>
              <option value='3'>H3 三级标题</option>
              <option value='4'>H4 四级标题</option>
            </select>

            <div className='bg-border mx-1 h-4 w-px' />

            <Button
              type='button'
              variant={editor.isActive('bold') ? 'secondary' : 'ghost'}
              size='icon-xs'
              onClick={() => editor.chain().focus().toggleBold().run()}
              title='加粗'
            >
              <Bold className='size-3.5' />
            </Button>
            <Button
              type='button'
              variant={editor.isActive('italic') ? 'secondary' : 'ghost'}
              size='icon-xs'
              onClick={() => editor.chain().focus().toggleItalic().run()}
              title='斜体'
            >
              <Italic className='size-3.5' />
            </Button>
            <Button
              type='button'
              variant={editor.isActive('strike') ? 'secondary' : 'ghost'}
              size='icon-xs'
              onClick={() => editor.chain().focus().toggleStrike().run()}
              title='删除线'
            >
              <Strikethrough className='size-3.5' />
            </Button>
            <Button
              type='button'
              variant={editor.isActive('code') ? 'secondary' : 'ghost'}
              size='icon-xs'
              onClick={() => editor.chain().focus().toggleCode().run()}
              title='行内代码'
            >
              <Code className='size-3.5' />
            </Button>

            <div className='bg-border mx-1 h-4 w-px' />

            <Button
              type='button'
              variant={editor.isActive('bulletList') ? 'secondary' : 'ghost'}
              size='icon-xs'
              onClick={() => editor.chain().focus().toggleBulletList().run()}
              title='无序列表'
            >
              <List className='size-3.5' />
            </Button>
            <Button
              type='button'
              variant={editor.isActive('orderedList') ? 'secondary' : 'ghost'}
              size='icon-xs'
              onClick={() => editor.chain().focus().toggleOrderedList().run()}
              title='有序列表'
            >
              <ListOrdered className='size-3.5' />
            </Button>
            <Button
              type='button'
              variant={editor.isActive('taskList') ? 'secondary' : 'ghost'}
              size='icon-xs'
              onClick={() => editor.chain().focus().toggleTaskList().run()}
              title='任务列表'
            >
              <CheckSquare className='size-3.5' />
            </Button>
            <Button
              type='button'
              variant={editor.isActive('blockquote') ? 'secondary' : 'ghost'}
              size='icon-xs'
              onClick={() => editor.chain().focus().toggleBlockquote().run()}
              title='引用块'
            >
              <Quote className='size-3.5' />
            </Button>
            <Button
              type='button'
              variant='ghost'
              size='icon-xs'
              onClick={() => editor.chain().focus().setHorizontalRule().run()}
              title='分割线'
            >
              <Minus className='size-3.5' />
            </Button>

            <div className='bg-border mx-1 h-4 w-px' />

            <Button
              type='button'
              variant={editor.isActive('link') ? 'secondary' : 'ghost'}
              size='icon-xs'
              onClick={() => {
                const prev = String(editor.getAttributes('link').href || '')
                setLinkDialog({ open: true, url: prev })
              }}
              title='插入 / 编辑链接'
            >
              <Link2 className='size-3.5' />
            </Button>
            <Button
              type='button'
              variant='ghost'
              size='icon-xs'
              onClick={() => setImageDialog({ open: true, url: '', alt: '' })}
              title='插入图片（上传至 S3 或输入 URL）'
            >
              <ImageIcon className='size-3.5' />
            </Button>
            <Button
              type='button'
              variant='ghost'
              size='icon-xs'
              onClick={() => assetUploadInputRef.current?.click()}
              title='上传非纯文本附件至 S3（PDF / ZIP / APK / 音视频等）'
            >
              <Paperclip className='size-3.5' />
            </Button>
            <Button
              type='button'
              variant={editor.isActive('table') ? 'secondary' : 'ghost'}
              size='icon-xs'
              onClick={() =>
                editor
                  .chain()
                  .focus()
                  .insertTable({ rows: 3, cols: 3, withHeaderRow: true })
                  .run()
              }
              title='插入 3×3 表格'
            >
              <TableIcon className='size-3.5' />
            </Button>
            <Button
              type='button'
              variant={editor.isActive('codeBlock') ? 'secondary' : 'ghost'}
              size='icon-xs'
              onClick={() => editor.chain().focus().toggleCodeBlock().run()}
              title='代码块'
            >
              <FileCode2 className='size-3.5' />
            </Button>
            <Button
              type='button'
              variant='ghost'
              size='xs'
              onClick={() =>
                editor
                  .chain()
                  .focus()
                  .insertContent({
                    type: 'codeBlock',
                    attrs: { language: 'mermaid' },
                    content: [
                      {
                        type: 'text',
                        text: 'flowchart LR\n  A[开始] --> B[处理]\n  B --> C[完成]',
                      },
                    ],
                  })
                  .run()
              }
              title='插入 Mermaid 流程图'
            >
              <Network className='size-3.5' />
              Mermaid
            </Button>
            <Button
              type='button'
              variant='ghost'
              size='xs'
              onClick={() =>
                setMathDialog({ open: true, kind: 'inline', latex: 'E = mc^2' })
              }
              title='插入行内公式 $...$'
            >
              <Sigma className='size-3.5' />
              行内公式
            </Button>
            <Button
              type='button'
              variant='ghost'
              size='xs'
              onClick={() =>
                setMathDialog({
                  open: true,
                  kind: 'block',
                  latex:
                    'P = \\operatorname{round}\\left(\\frac{N - r}{N} \\times 100\\right)',
                })
              }
              title='插入块级公式 $$...$$'
            >
              <Sigma className='size-3.5' />
              块公式
            </Button>
          </div>
        ) : (
          <div className='text-muted-foreground flex flex-wrap items-center gap-2 text-xs'>
            <Code2 className='text-primary size-4' />
            <span className='font-medium'>Markdown 纯源码视图</span>
            <Button
              type='button'
              variant='outline'
              size='xs'
              onClick={() => imageUploadInputRef.current?.click()}
            >
              <ImageIcon className='size-3' />
              传图到 S3
            </Button>
            <Button
              type='button'
              variant='outline'
              size='xs'
              onClick={() => assetUploadInputRef.current?.click()}
            >
              <Paperclip className='size-3' />
              传附件到 S3
            </Button>
          </div>
        )}

        {/* Right Controls: Upload status, Import/Export/Template, Outline Toggle, View Mode Switch */}
        <div className='ms-auto flex flex-wrap items-center gap-1.5'>
          {uploadingCount > 0 && (
            <span className='text-primary inline-flex items-center gap-1 text-xs font-medium'>
              <Loader2 className='size-3.5 animate-spin' />
              上传至 S3 ({uploadingCount})
            </span>
          )}
          <Button
            type='button'
            variant='outline'
            size='xs'
            onClick={() => fileInputRef.current?.click()}
            title='导入本地 .md 文件'
          >
            <Upload className='size-3' />
            导入
          </Button>
          <Button
            type='button'
            variant='outline'
            size='xs'
            onClick={handleExportMarkdownFile}
            title='导出为 .md 文件'
          >
            <Download className='size-3' />
            导出
          </Button>
          <Button
            type='button'
            variant='outline'
            size='xs'
            onClick={handleInsertStarterTemplate}
            title='填充带表格/公式/Mermaid 的示例文档'
          >
            <Sparkles className='size-3' />
            示例
          </Button>
          <Button
            type='button'
            variant={showOutline ? 'secondary' : 'outline'}
            size='xs'
            onClick={() => setShowOutline((prev) => !prev)}
            title='展开/收起标题大纲侧栏'
          >
            <ListTree className='size-3' />
            大纲
          </Button>

          <div className='border-border bg-background inline-flex items-center rounded-lg border p-0.5'>
            <button
              type='button'
              onClick={() => handleModeSwitch('wysiwyg')}
              className={cn(
                'inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs font-medium transition-colors',
                mode === 'wysiwyg'
                  ? 'bg-primary text-primary-foreground shadow-xs'
                  : 'text-muted-foreground hover:text-foreground'
              )}
            >
              <Eye className='size-3' />
              所见即所得
            </button>
            <button
              type='button'
              onClick={() => handleModeSwitch('source')}
              className={cn(
                'inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs font-medium transition-colors',
                mode === 'source'
                  ? 'bg-primary text-primary-foreground shadow-xs'
                  : 'text-muted-foreground hover:text-foreground'
              )}
            >
              <Code2 className='size-3' />
              源码视图
            </button>
          </div>

          {onSave && (
            <Button
              type='button'
              size='xs'
              disabled={isSaving}
              onClick={onSave}
              title='保存文档 (Ctrl/Cmd + S)'
              className='gap-1'
            >
              {isSaving ? (
                <Loader2 className='size-3 animate-spin' />
              ) : (
                <Save className='size-3' />
              )}
              {isSaving ? '保存中…' : (saveLabel ?? (isDirty ? '保存 *' : '保存'))}
            </Button>
          )}
        </div>
      </div>

      {/* Contextual Table Action Bar */}
      {mode === 'wysiwyg' && editor?.isActive('table') && (
        <div className='border-border bg-muted/25 flex flex-wrap items-center gap-1.5 border-b px-3 py-1.5 text-xs'>
          <span className='text-muted-foreground mr-1 font-medium'>表格操作：</span>
          <Button
            type='button'
            variant='outline'
            size='xs'
            onClick={() => editor.chain().focus().addRowBefore().run()}
          >
            <Plus className='size-3' />
            上方插行
          </Button>
          <Button
            type='button'
            variant='outline'
            size='xs'
            onClick={() => editor.chain().focus().addRowAfter().run()}
          >
            <Rows3 className='size-3' />
            下方插行
          </Button>
          <Button
            type='button'
            variant='outline'
            size='xs'
            onClick={() => editor.chain().focus().deleteRow().run()}
          >
            删行
          </Button>
          <Button
            type='button'
            variant='outline'
            size='xs'
            onClick={() => editor.chain().focus().addColumnBefore().run()}
          >
            <Plus className='size-3' />
            左侧插列
          </Button>
          <Button
            type='button'
            variant='outline'
            size='xs'
            onClick={() => editor.chain().focus().addColumnAfter().run()}
          >
            <Columns3 className='size-3' />
            右侧插列
          </Button>
          <Button
            type='button'
            variant='outline'
            size='xs'
            onClick={() => editor.chain().focus().deleteColumn().run()}
          >
            删列
          </Button>
          <Button
            type='button'
            variant='destructive'
            size='xs'
            onClick={() => editor.chain().focus().deleteTable().run()}
          >
            <Trash2 className='size-3' />
            删表
          </Button>
        </div>
      )}
        </div>

        {/* Mobile/Tablet sticky outline drawer (below toolbar) */}
        {showOutline && (
          <EditorOutlineSidebar
            items={outlineItems}
            activeKey={activeOutlineKey}
            wordCount={activeStats.words}
            charCount={activeStats.chars}
            onSelect={handleOutlineSelect}
            onClose={() => setShowOutline(false)}
            className='bg-card/95 max-h-44 w-full border-b lg:hidden'
          />
        )}
      </div>

      {/* Main Editor Area + Desktop Sticky Outline Sidebar */}
      <div className='flex min-h-[280px] flex-col sm:min-h-[480px] lg:flex-row lg:items-start'>
        <div className='min-w-0 flex-1'>
          {mode === 'wysiwyg' ? (
            <EditorContent
              editor={editor}
              className='min-h-[280px] sm:min-h-[480px]'
            />
          ) : (
            <textarea
              ref={textareaRef}
              value={value}
              onChange={(e) => handleSourceChange(e.target.value)}
              onClick={handleSourceCursorChange}
              onKeyUp={handleSourceCursorChange}
              onPaste={(e) => {
                const files = Array.from(e.clipboardData?.files ?? [])
                if (files.length > 0) {
                  e.preventDefault()
                  void uploadAndInsertFiles(files, 'source')
                }
              }}
              onDrop={(e) => {
                const files = Array.from(e.dataTransfer?.files ?? [])
                if (files.length > 0) {
                  e.preventDefault()
                  void uploadAndInsertFiles(files, 'source')
                }
              }}
              onKeyDown={(e) => {
                if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 's') {
                  e.preventDefault()
                  onSaveShortcut?.()
                  return
                }
                if (e.key === 'Tab') {
                  e.preventDefault()
                  const el = e.currentTarget
                  const start = el.selectionStart
                  const end = el.selectionEnd
                  const next = value.slice(0, start) + '  ' + value.slice(end)
                  handleSourceChange(next)
                  window.requestAnimationFrame(() => {
                    el.selectionStart = start + 2
                    el.selectionEnd = start + 2
                  })
                }
              }}
              spellCheck={false}
              placeholder='# 输入 Markdown 源码，支持直接粘贴或拖入图片/附件上传至 S3…'
              className='docs-source-textarea bg-background text-foreground min-h-[280px] w-full resize-y border-0 px-4 py-3.5 font-mono text-[13.5px] leading-relaxed outline-none sm:min-h-[480px] sm:px-5 sm:py-4'
            />
          )}
        </div>

        {showOutline && (
          <EditorOutlineSidebar
            items={outlineItems}
            activeKey={activeOutlineKey}
            wordCount={activeStats.words}
            charCount={activeStats.chars}
            onSelect={handleOutlineSelect}
            onClose={() => setShowOutline(false)}
            className='hidden w-64 shrink-0 lg:sticky lg:top-[var(--editor-sticky-top,48px)] lg:flex lg:h-[calc(100svh-var(--app-header-height,3rem)-var(--editor-sticky-top,48px)-1.25rem)] lg:self-start'
          />
        )}
      </div>

      {/* Link Dialog */}
      <Dialog
        open={linkDialog.open}
        onOpenChange={(open) => setLinkDialog((prev) => ({ ...prev, open }))}
      >
        <DialogContent className='sm:max-w-md'>
          <DialogHeader>
            <DialogTitle>插入 / 编辑链接</DialogTitle>
            <DialogDescription>留空并确定可移除当前选中文本的链接。</DialogDescription>
          </DialogHeader>
          <div className='space-y-2'>
            <Label htmlFor='doc-link-url'>目标 URL</Label>
            <Input
              id='doc-link-url'
              value={linkDialog.url}
              onChange={(e) =>
                setLinkDialog((prev) => ({ ...prev, url: e.target.value }))
              }
              placeholder='https://example.com 或 /docs/guide'
            />
          </div>
          <DialogFooter>
            <Button
              type='button'
              variant='outline'
              onClick={() => setLinkDialog({ open: false, url: '' })}
            >
              取消
            </Button>
            <Button type='button' onClick={saveLink}>
              确定
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Image Dialog (S3 Upload + URL) */}
      <Dialog
        open={imageDialog.open}
        onOpenChange={(open) => setImageDialog((prev) => ({ ...prev, open }))}
      >
        <DialogContent className='sm:max-w-md'>
          <DialogHeader>
            <DialogTitle>插入图片</DialogTitle>
            <DialogDescription>
              本地图片将直接上传到 S3 对象存储，Markdown 中仅保存 URL 引用。
            </DialogDescription>
          </DialogHeader>
          <div className='space-y-4'>
            <div className='border-border bg-muted/30 flex items-center justify-between gap-3 rounded-lg border p-3'>
              <div className='text-xs'>
                <div className='font-medium'>从本地上传图片到 S3</div>
                <div className='text-muted-foreground'>
                  支持 PNG / JPG / WebP / GIF / SVG（≤ 50 MB）
                </div>
              </div>
              <Button
                type='button'
                size='sm'
                onClick={() => imageUploadInputRef.current?.click()}
              >
                <Upload className='size-3.5' />
                选择上传
              </Button>
            </div>

            <div className='space-y-1.5'>
              <Label htmlFor='doc-image-url'>或输入现有图片 URL</Label>
              <Input
                id='doc-image-url'
                value={imageDialog.url}
                onChange={(e) =>
                  setImageDialog((prev) => ({ ...prev, url: e.target.value }))
                }
                placeholder='https://... 或 /api/public/docs/assets/...'
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='doc-image-alt'>替代文本（Alt，可选）</Label>
              <Input
                id='doc-image-alt'
                value={imageDialog.alt}
                onChange={(e) =>
                  setImageDialog((prev) => ({ ...prev, alt: e.target.value }))
                }
                placeholder='图片说明'
              />
            </div>
          </div>
          <DialogFooter>
            <Button
              type='button'
              variant='outline'
              onClick={() => setImageDialog({ open: false, url: '', alt: '' })}
            >
              取消
            </Button>
            <Button type='button' onClick={saveImage}>
              插入图片
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* KaTeX Math Formula Dialog */}
      <Dialog
        open={mathDialog.open}
        onOpenChange={(open) => setMathDialog((prev) => ({ ...prev, open }))}
      >
        <DialogContent className='sm:max-w-lg'>
          <DialogHeader>
            <DialogTitle>
              {mathDialog.kind === 'inline'
                ? '编辑行内公式 ($...$)'
                : '编辑块级公式 ($$...$$)'}
            </DialogTitle>
            <DialogDescription>
              使用 LaTeX 语法编写数学公式，下方可实时查看 KaTeX 渲染结果。
            </DialogDescription>
          </DialogHeader>
          <div className='space-y-3'>
            <div className='space-y-1.5'>
              <Label htmlFor='doc-math-latex'>LaTeX 源码</Label>
              <Textarea
                id='doc-math-latex'
                rows={3}
                value={mathDialog.latex}
                onChange={(e) =>
                  setMathDialog((prev) => ({ ...prev, latex: e.target.value }))
                }
                className='font-mono text-sm'
                placeholder='例如：\frac{a}{b} + \sqrt{c}'
              />
            </div>
            <div className='border-border bg-muted/30 rounded-lg border p-3'>
              <div className='text-muted-foreground mb-1.5 text-[11px]'>实时预览</div>
              {mathPreviewHtml ? (
                <div
                  className='overflow-x-auto py-1 text-center'
                  dangerouslySetInnerHTML={{ __html: mathPreviewHtml }}
                />
              ) : (
                <div className='text-muted-foreground text-center text-xs'>
                  输入公式以查看预览
                </div>
              )}
            </div>
          </div>
          <DialogFooter className='flex items-center justify-between gap-2'>
            {mathDialog.pos !== undefined ? (
              <Button type='button' variant='destructive' onClick={deleteMathNode}>
                删除公式
              </Button>
            ) : (
              <span />
            )}
            <div className='flex items-center gap-2'>
              <Button
                type='button'
                variant='outline'
                onClick={() => setMathDialog((prev) => ({ ...prev, open: false }))}
              >
                取消
              </Button>
              <Button type='button' onClick={saveMath}>
                应用
              </Button>
            </div>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={templateConfirmOpen}
        onOpenChange={setTemplateConfirmOpen}
        title='使用示例模板覆盖当前内容？'
        desc='当前编辑区已有正文，填充示例模板将替换全部现有正文内容。'
        confirmText='确认覆盖'
        destructive
        handleConfirm={applyStarterTemplate}
      />

      <DocImageLightbox
        image={lightboxImage}
        onClose={() => setLightboxImage(null)}
      />
    </div>
  )
}
