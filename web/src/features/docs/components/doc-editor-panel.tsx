import { useMutation, useQueryClient } from '@tanstack/react-query'
import { ArrowLeft, FileText, Folder, FolderTree, Save, Sparkles, Wand2 } from 'lucide-react'
import { lazy, Suspense, useMemo, useState } from 'react'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
} from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'

import {
  createAdminDoc,
  type DocDetail,
  type DocNodeType,
  type DocSummary,
  generateSlugFromTitle,
  updateAdminDoc,
} from '../api'
import { buildDocTree, buildParentOptions } from './doc-tree-utils'

const LazyMarkdownWysiwygEditor = lazy(() =>
  import('./markdown-wysiwyg-editor').then((m) => ({
    default: m.MarkdownWysiwygEditor,
  }))
)

const ROOT_PARENT_SENTINEL = '__root__'

interface DocEditorPanelProps {
  /** Undefined or null means creating a new document or folder. */
  initialDoc?: DocDetail | null
  /** Initial node type when creating a new item. */
  initialNodeType?: DocNodeType
  /** Initial parent node UUID when creating a child item directly from tree actions. */
  initialParentId?: string | null
  /** Initial markdown content when creating from template. */
  initialContent?: string
  /** Full node list used to populate the hierarchical parent selector. */
  allDocs?: DocSummary[]
  onSaved: (saved: DocDetail, isNew: boolean) => void
  onCancel: () => void
}

function DocEditorPanelInner({
  initialDoc,
  initialNodeType = 'doc',
  initialParentId = null,
  initialContent = '',
  allDocs = [],
  onSaved,
  onCancel,
}: DocEditorPanelProps) {
  const queryClient = useQueryClient()
  const isNew = !initialDoc

  const [nodeType, setNodeType] = useState<DocNodeType>(
    initialDoc?.node_type ?? initialNodeType
  )
  const [parentId, setParentId] = useState<string | null>(
    initialDoc ? initialDoc.parent_id : initialParentId
  )
  const [title, setTitle] = useState(initialDoc?.title ?? '')
  const [slug, setSlug] = useState(initialDoc?.slug ?? '')
  const [slugTouched, setSlugTouched] = useState(!isNew)
  const [summary, setSummary] = useState(initialDoc?.summary ?? '')
  const [isPublished, setIsPublished] = useState(initialDoc?.is_published ?? true)
  const [content, setContent] = useState(initialDoc?.content ?? initialContent)
  const [discardOpen, setDiscardOpen] = useState(false)

  const isFolder = nodeType === 'folder'

  const parentOptions = useMemo(() => {
    const tree = buildDocTree(allDocs)
    return buildParentOptions(tree, initialDoc?.id)
  }, [allDocs, initialDoc?.id])

  const selectedParentOption = useMemo(
    () => (parentId ? parentOptions.find((o) => o.id === parentId) ?? null : null),
    [parentId, parentOptions]
  )

  const selectedParentLabel = selectedParentOption
    ? `${selectedParentOption.nodeType === 'folder' ? '📁' : '📄'} /${selectedParentOption.fullPath}`
    : '顶级（根目录）'

  const previewFullPath = selectedParentOption
    ? `${selectedParentOption.fullPath}/${slug.trim() || '<slug>'}`
    : slug.trim() || '<slug>'

  const initialParentCompare = initialDoc ? initialDoc.parent_id : initialParentId
  const initialContentCompare = isNew ? initialContent : initialDoc.content
  const isDirty = isNew
    ? Boolean(
        title.trim() ||
          slug.trim() ||
          summary.trim() ||
          parentId !== initialParentCompare ||
          (!isFolder && content !== initialContentCompare)
      )
    : title !== initialDoc.title ||
      slug !== initialDoc.slug ||
      summary !== initialDoc.summary ||
      parentId !== initialDoc.parent_id ||
      isPublished !== initialDoc.is_published ||
      (!isFolder && content !== initialDoc.content)

  const saveMutation = useMutation({
    mutationFn: async () => {
      const cleanTitle = title.trim()
      if (!cleanTitle) {
        throw new Error(isFolder ? '请输入文件夹名称' : '请输入文档标题')
      }
      const cleanSlug = (
        slug.trim() ||
        generateSlugFromTitle(cleanTitle, isFolder ? 'folder' : 'doc')
      ).toLowerCase()
      const payload = {
        parent_id: parentId,
        node_type: nodeType,
        slug: cleanSlug,
        title: cleanTitle,
        summary: summary.trim(),
        content: isFolder ? '' : content,
        is_published: isPublished,
      }
      if (isNew) {
        return createAdminDoc(payload)
      }
      return updateAdminDoc(initialDoc.id, {
        parent_id: parentId,
        slug: cleanSlug,
        title: cleanTitle,
        summary: summary.trim(),
        content: isFolder ? '' : content,
        is_published: isPublished,
      })
    },
    onSuccess: (saved) => {
      toast.success(
        isNew
          ? isFolder
            ? '文件夹已创建'
            : '文档已创建'
          : isFolder
            ? '文件夹已保存'
            : '文档已保存'
      )
      void queryClient.invalidateQueries({ queryKey: ['docs-list'] })
      void queryClient.invalidateQueries({ queryKey: ['doc-detail'] })
      onSaved(saved, isNew)
    },
    onError: (err) => {
      if (
        err instanceof Error &&
        (err.message === '请输入文档标题' || err.message === '请输入文件夹名称')
      ) {
        toast.error(err.message)
      }
    },
  })

  const handleRequestCancel = () => {
    if (isDirty) {
      setDiscardOpen(true)
      return
    }
    onCancel()
  }

  return (
    <div className='space-y-3 pt-4 pb-24 sm:space-y-4 sm:pt-5 sm:pb-10'>
      <div className='flex flex-wrap items-center justify-between gap-3'>
        <div className='flex flex-wrap items-center gap-2.5'>
          <Button type='button' variant='outline' size='sm' onClick={handleRequestCancel}>
            <ArrowLeft className='size-3.5' />
            返回
          </Button>
          <div className='flex items-center gap-2'>
            {isFolder ? (
              <Folder className='text-amber-500 size-5' />
            ) : (
              <FileText className='text-primary size-5' />
            )}
            <h2 className='text-lg font-semibold'>
              {isNew
                ? isFolder
                  ? '新建纯文件夹'
                  : '新建文档'
                : `编辑${isFolder ? '文件夹' : '文档'}：${initialDoc.title}`}
            </h2>
          </div>
          {isDirty && (
            <Badge variant='outline' className='text-amber-600 dark:text-amber-400'>
              未保存修改
            </Badge>
          )}
        </div>

        <div className='flex flex-wrap items-center gap-3'>
          {isNew && (
            <div className='border-border bg-muted/40 flex items-center rounded-lg border p-0.5'>
              <button
                type='button'
                onClick={() => setNodeType('doc')}
                className={`rounded-md px-2.5 py-1 text-xs font-medium transition-colors ${
                  !isFolder
                    ? 'bg-background text-foreground shadow-xs'
                    : 'text-muted-foreground hover:text-foreground'
                }`}
              >
                普通文档
              </button>
              <button
                type='button'
                onClick={() => setNodeType('folder')}
                className={`rounded-md px-2.5 py-1 text-xs font-medium transition-colors ${
                  isFolder
                    ? 'bg-background text-foreground shadow-xs'
                    : 'text-muted-foreground hover:text-foreground'
                }`}
              >
                纯文件夹
              </button>
            </div>
          )}

          <div className='flex items-center gap-2'>
            <Switch
              id='doc-publish-switch'
              checked={isPublished}
              onCheckedChange={(checked) => setIsPublished(checked)}
            />
            <Label htmlFor='doc-publish-switch' className='cursor-pointer text-sm'>
              {isPublished ? '公开显示' : '存为草稿（隐藏该分支）'}
            </Label>
          </div>
          {isFolder && (
            <Button
              type='button'
              disabled={saveMutation.isPending}
              onClick={() => saveMutation.mutate()}
            >
              <Save className='size-4' />
              {saveMutation.isPending ? '保存中…' : '保存文件夹'}
            </Button>
          )}
        </div>
      </div>

      <Card data-card-hover='false'>
        <CardContent className='grid gap-3 pt-4 sm:gap-4 sm:pt-5 md:grid-cols-12'>
          <div className='space-y-1.5 md:col-span-3'>
            <Label htmlFor='doc-meta-title'>
              {isFolder ? '文件夹名称' : '文档标题'}
            </Label>
            <Input
              id='doc-meta-title'
              value={title}
              onChange={(e) => {
                const nextTitle = e.target.value
                setTitle(nextTitle)
                if (!slugTouched && nextTitle.trim()) {
                  setSlug(
                    generateSlugFromTitle(
                      nextTitle,
                      isFolder ? 'folder' : 'doc'
                    )
                  )
                }
              }}
              placeholder={isFolder ? '例如：使用指南' : '例如：安装与激活'}
            />
          </div>

          <div className='space-y-1.5 md:col-span-3'>
            <div className='flex items-center justify-between'>
              <Label htmlFor='doc-meta-slug'>当前路径段（Slug）</Label>
              <button
                type='button'
                onClick={() => {
                  setSlug(
                    generateSlugFromTitle(
                      title || (isFolder ? 'folder' : 'doc'),
                      isFolder ? 'folder' : 'doc'
                    )
                  )
                  setSlugTouched(true)
                }}
                className='text-muted-foreground hover:text-primary inline-flex items-center gap-1 text-[11px]'
              >
                <Wand2 className='size-3' />
                自动生成
              </button>
            </div>
            <Input
              id='doc-meta-slug'
              value={slug}
              onChange={(e) => {
                setSlugTouched(true)
                setSlug(e.target.value.toLowerCase())
              }}
              className='font-mono text-sm'
              placeholder={isFolder ? 'guides' : 'getting-started'}
            />
            <p className='text-muted-foreground truncate text-[11px]'>
              完整路径：/docs/{previewFullPath}
            </p>
          </div>

          <div className='space-y-1.5 md:col-span-3'>
            <Label className='flex items-center gap-1'>
              <FolderTree className='size-3.5' />
              所属父级
            </Label>
            <Select
              value={parentId ?? ROOT_PARENT_SENTINEL}
              onValueChange={(val) =>
                setParentId(!val || val === ROOT_PARENT_SENTINEL ? null : val)
              }
            >
              <SelectTrigger className='w-full text-sm'>
                <span className='flex-1 truncate text-left'>
                  {selectedParentLabel}
                </span>
              </SelectTrigger>
              <SelectContent>
                <SelectItem value={ROOT_PARENT_SENTINEL}>顶级（根目录）</SelectItem>
                {parentOptions.map((opt) => (
                  <SelectItem key={opt.id} value={opt.id}>
                    {opt.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          <div className='space-y-1.5 md:col-span-3'>
            <Label htmlFor='doc-meta-summary'>简介（可选）</Label>
            <Input
              id='doc-meta-summary'
              value={summary}
              onChange={(e) => setSummary(e.target.value)}
              placeholder={isFolder ? '分组说明（可选）' : '一句话说明文档内容'}
            />
          </div>
        </CardContent>
      </Card>

      {isFolder ? (
        <Card data-card-hover='false'>
          <CardContent className='flex flex-col items-center justify-center gap-2 py-14 text-center'>
            <Folder className='text-amber-500 size-10' />
            <div className='font-medium'>纯文件夹节点</div>
            <p className='text-muted-foreground max-w-md text-sm'>
              纯文件夹不包含文章正文；在公共文档站（<code className='font-mono'>/docs</code>）点击文件夹时仅展开/收起其下子文档与子文件夹，其下方没有已发布可读文档时会自动隐藏。
            </p>
          </CardContent>
        </Card>
      ) : (
        <Suspense
          fallback={
            <div className='border-border bg-card space-y-3 rounded-xl border p-6'>
              <div className='flex items-center gap-2 text-sm'>
                <Sparkles className='text-primary size-4 animate-pulse' />
                正在加载所见即所得编辑器…
              </div>
              <Skeleton className='h-9 w-full rounded-lg' />
              <Skeleton className='h-[420px] w-full rounded-lg' />
            </div>
          }
        >
          <LazyMarkdownWysiwygEditor
            value={content}
            onChange={setContent}
            filenameBase={slug.trim() || 'document'}
            isSaving={saveMutation.isPending}
            isDirty={isDirty}
            onSave={() => {
              if (!saveMutation.isPending) saveMutation.mutate()
            }}
            onSaveShortcut={() => {
              if (!saveMutation.isPending) saveMutation.mutate()
            }}
          />
        </Suspense>
      )}

      <ConfirmDialog
        open={discardOpen}
        onOpenChange={setDiscardOpen}
        title='放弃未保存的修改？'
        desc='当前存在未保存内容，返回后这些修改将会丢失。'
        confirmText='放弃并离开'
        destructive
        handleConfirm={() => {
          setDiscardOpen(false)
          onCancel()
        }}
      />
    </div>
  )
}

export function DocEditorPanel(props: DocEditorPanelProps) {
  const editorKey = `${props.initialDoc?.id ?? 'new'}:${props.initialNodeType ?? 'doc'}:${props.initialParentId ?? 'root'}:${props.initialDoc?.updated_at ?? ''}:${props.initialContent?.length ?? 0}`
  return <DocEditorPanelInner key={editorKey} {...props} />
}
