import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import dayjs from 'dayjs'
import {
  ArrowDown,
  ArrowUp,
  BookOpen,
  ChevronDown,
  ChevronRight,
  Copy,
  Database,
  Edit3,
  ExternalLink,
  FileArchive,
  FilePlus2,
  FileText,
  Folder,
  FolderOpen,
  FolderPlus,
  Image as ImageIcon,
  Sparkles,
  Trash2,
  Upload,
} from 'lucide-react'
import { useEffect, useMemo, useRef, useState } from 'react'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Main } from '@/components/layout'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { useCopyToClipboard } from '@/hooks/use-copy-to-clipboard'

import {
  buildAssetMarkdownRef,
  deleteAdminDoc,
  deleteAdminDocAsset,
  type DocAsset,
  type DocDetail,
  type DocNodeType,
  type DocSummary,
  fetchAdminDoc,
  fetchAdminDocAssets,
  fetchAdminDocsList,
  formatAssetSize,
  reorderAdminDocs,
  STARTER_DOC_TEMPLATE,
  updateAdminDoc,
  uploadDocAsset,
} from './api'
import { BackToTopButton } from './components/back-to-top-button'
import { DocEditorPanel } from './components/doc-editor-panel'
import {
  buildDocTree,
  type DocTreeNode,
  flattenAllNodes,
} from './components/doc-tree-utils'

export function AdminDocsManagePage() {
  const queryClient = useQueryClient()
  const { copyToClipboard } = useCopyToClipboard()
  const assetInputRef = useRef<HTMLInputElement | null>(null)
  const scrollContainerRef = useRef<HTMLDivElement | null>(null)

  const [activeTab, setActiveTab] = useState<'docs' | 'assets'>('docs')
  const [editingDoc, setEditingDoc] = useState<DocDetail | null>(null)
  const [creatingNew, setCreatingNew] = useState(false)
  const [createNodeType, setCreateNodeType] = useState<DocNodeType>('doc')
  const [createParentId, setCreateParentId] = useState<string | null>(null)
  const [starterContent, setStarterContent] = useState('')
  const [loadingDocId, setLoadingDocId] = useState<string | null>(null)
  const [collapsedIds, setCollapsedIds] = useState<Set<string>>(() => new Set())
  const [deleteTarget, setDeleteTarget] = useState<DocTreeNode | null>(null)
  const [deleteAssetTarget, setDeleteAssetTarget] = useState<DocAsset | null>(null)
  const [uploadingAsset, setUploadingAsset] = useState(false)

  const { data: docsList = [], isLoading } = useQuery<DocSummary[]>({
    queryKey: ['docs-list', 'admin'],
    queryFn: fetchAdminDocsList,
  })

  const { data: assetsList = [], isLoading: isAssetsLoading } = useQuery<DocAsset[]>({
    queryKey: ['docs-assets', 'admin'],
    queryFn: fetchAdminDocAssets,
  })

  const treeNodes = useMemo(() => buildDocTree(docsList), [docsList])

  const treeById = useMemo(() => {
    const map = new Map<string, DocTreeNode>()
    const visit = (nodes: DocTreeNode[]) => {
      for (const n of nodes) {
        map.set(n.id, n)
        if (n.children.length > 0) visit(n.children)
      }
    }
    visit(treeNodes)
    return map
  }, [treeNodes])

  const visibleRows = useMemo(
    () => flattenAllNodes(treeNodes, collapsedIds),
    [treeNodes, collapsedIds]
  )

  const togglePublishMutation = useMutation({
    mutationFn: (doc: DocSummary) =>
      updateAdminDoc(doc.id, { is_published: !doc.is_published }),
    onSuccess: (updated) => {
      toast.success(
        updated.is_published
          ? '已设为公开状态'
          : '已设为草稿（访客端隐藏该节点及子分支）'
      )
      void queryClient.invalidateQueries({ queryKey: ['docs-list'] })
      void queryClient.invalidateQueries({ queryKey: ['doc-detail'] })
    },
  })

  const reorderMutation = useMutation({
    mutationFn: (ids: string[]) => reorderAdminDocs(ids),
    onSuccess: () => {
      toast.success('同级排序已更新')
      void queryClient.invalidateQueries({ queryKey: ['docs-list'] })
    },
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => deleteAdminDoc(id),
    onSuccess: () => {
      toast.success('已删除')
      setDeleteTarget(null)
      void queryClient.invalidateQueries({ queryKey: ['docs-list'] })
      void queryClient.invalidateQueries({ queryKey: ['doc-detail'] })
    },
  })

  const deleteAssetMutation = useMutation({
    mutationFn: (id: string) => deleteAdminDocAsset(id),
    onSuccess: () => {
      toast.success('S3 对象与索引记录已删除')
      setDeleteAssetTarget(null)
      void queryClient.invalidateQueries({ queryKey: ['docs-assets'] })
    },
  })

  const openEdit = async (doc: DocSummary) => {
    setLoadingDocId(doc.id)
    try {
      const full = await fetchAdminDoc(doc.id)
      setEditingDoc(full)
      setCreatingNew(false)
    } finally {
      setLoadingDocId(null)
    }
  }

  const startCreate = (
    nodeType: DocNodeType = 'doc',
    parentId: string | null = null,
    starter = ''
  ) => {
    setEditingDoc(null)
    setCreateNodeType(nodeType)
    setCreateParentId(parentId)
    setStarterContent(starter)
    setCreatingNew(true)
  }

  const toggleCollapse = (id: string) => {
    setCollapsedIds((prev) => {
      const next = new Set(prev)
      if (next.has(id)) {
        next.delete(id)
      } else {
        next.add(id)
      }
      return next
    })
  }

  const handleMoveSibling = (
    siblings: DocTreeNode[],
    index: number,
    delta: -1 | 1
  ) => {
    const targetIdx = index + delta
    if (targetIdx < 0 || targetIdx >= siblings.length) return
    const next = [...siblings]
    const [moved] = next.splice(index, 1)
    next.splice(targetIdx, 0, moved)
    reorderMutation.mutate(next.map((d) => d.id))
  }

  const handleUploadDirectAsset = async (
    e: React.ChangeEvent<HTMLInputElement>
  ) => {
    const files = Array.from(e.target.files ?? [])
    e.target.value = ''
    if (files.length === 0) return
    setUploadingAsset(true)
    try {
      for (const file of files) {
        await uploadDocAsset(file)
      }
      toast.success(`已上传 ${files.length} 个文件至对象存储`)
      void queryClient.invalidateQueries({ queryKey: ['docs-assets'] })
    } finally {
      setUploadingAsset(false)
    }
  }

  const isAncestorDraft = (node: DocTreeNode): boolean => {
    let curParentId = node.parent_id
    while (curParentId) {
      const p = treeById.get(curParentId)
      if (!p) break
      if (!p.is_published) return true
      curParentId = p.parent_id
    }
    return false
  }

  const isEditingView = creatingNew || Boolean(editingDoc)

  useEffect(() => {
    scrollContainerRef.current?.scrollTo({ top: 0 })
  }, [isEditingView, editingDoc?.id])

  return (
    <Main>
      <div
        ref={scrollContainerRef}
        data-docs-scroll-container='true'
        className='min-h-0 flex-1 overflow-x-clip overflow-y-auto px-3 pb-4 sm:px-6 sm:pb-5'
      >
        {isEditingView ? (
          <DocEditorPanel
            initialDoc={editingDoc}
            initialNodeType={createNodeType}
            initialParentId={createParentId}
            initialContent={creatingNew ? starterContent : ''}
            allDocs={docsList}
            onSaved={() => {
              setCreatingNew(false)
              setEditingDoc(null)
              setCreateParentId(null)
              setStarterContent('')
              void queryClient.invalidateQueries({ queryKey: ['docs-assets'] })
            }}
            onCancel={() => {
              setCreatingNew(false)
              setEditingDoc(null)
              setCreateParentId(null)
              setStarterContent('')
            }}
          />
        ) : (
        <div className='space-y-6 pt-4 sm:pt-5'>
          <div className='flex flex-wrap items-center justify-between gap-4'>
            <div>
              <h1 className='text-2xl font-bold tracking-tight'>公共文档管理</h1>
              <p className='text-muted-foreground text-sm'>
                支持多级子文档与纯文件夹分组；纯文本 Markdown 存数据库，图片与附件等全部非纯文本资源统一存放在 S3 / OSS。
              </p>
            </div>
            <div className='flex flex-wrap items-center gap-2'>
              <Button
                type='button'
                variant='outline'
                render={<Link to='/docs' />}
              >
                <BookOpen className='size-4' />
                访问公共文档站
              </Button>
              {docsList.length === 0 && (
                <Button
                  type='button'
                  variant='outline'
                  onClick={() => startCreate('doc', null, STARTER_DOC_TEMPLATE)}
                >
                  <Sparkles className='size-4' />
                  用示例模板新建
                </Button>
              )}
              <Button
                type='button'
                variant='outline'
                onClick={() => startCreate('folder', null, '')}
              >
                <FolderPlus className='size-4' />
                新建文件夹
              </Button>
              <Button type='button' onClick={() => startCreate('doc', null, '')}>
                <FilePlus2 className='size-4' />
                新建文档
              </Button>
            </div>
          </div>

          <Tabs
            value={activeTab}
            onValueChange={(v) => setActiveTab(v as 'docs' | 'assets')}
          >
            <TabsList>
              <TabsTrigger value='docs'>
                <BookOpen className='size-3.5' />
                文档目录树（{docsList.length}）
              </TabsTrigger>
              <TabsTrigger value='assets'>
                <Database className='size-3.5' />
                S3 资源库（{assetsList.length}）
              </TabsTrigger>
            </TabsList>

            <TabsContent value='docs' className='mt-4'>
              <Card data-card-hover='false'>
                <CardHeader>
                  <CardTitle className='text-base'>
                    目录与文档列表（{docsList.length}）
                  </CardTitle>
                  <CardDescription>
                    支持在任意文档或纯文件夹下挂接子文档与子文件夹、按同级调整排序；含子项的父节点需先清空或移出子项后再删除。公共路径 /docs 仅作为访客阅读视图。
                  </CardDescription>
                </CardHeader>
                <CardContent>
                  {isLoading ? (
                    <div className='space-y-3'>
                      {['s1', 's2', 's3'].map((k) => (
                        <Skeleton key={k} className='h-12 w-full rounded-lg' />
                      ))}
                    </div>
                  ) : visibleRows.length === 0 ? (
                    <div className='text-muted-foreground py-12 text-center text-sm'>
                      暂无文档或文件夹，点击右上角「新建文件夹」或「新建文档」开始搭建目录树。
                    </div>
                  ) : (
                    <div className='overflow-x-auto'>
                      <Table>
                        <TableHeader>
                          <TableRow>
                            <TableHead className='w-20'>同级排序</TableHead>
                            <TableHead>层级结构与名称</TableHead>
                            <TableHead>完整路径</TableHead>
                            <TableHead className='w-36'>状态</TableHead>
                            <TableHead className='w-40'>更新时间</TableHead>
                            <TableHead className='w-64 text-right'>操作</TableHead>
                          </TableRow>
                        </TableHeader>
                        <TableBody>
                          {visibleRows.map((node) => {
                            const parentNode = node.parent_id
                              ? treeById.get(node.parent_id)
                              : null
                            const siblings = parentNode
                              ? parentNode.children
                              : treeNodes
                            const siblingIdx = siblings.findIndex(
                              (s) => s.id === node.id
                            )
                            const hasChildren = node.children.length > 0
                            const isExpanded = !collapsedIds.has(node.id)
                            const isFolder = node.node_type === 'folder'
                            const hiddenByAncestor = isAncestorDraft(node)

                            return (
                              <TableRow key={node.id}>
                                <TableCell>
                                  <div className='flex items-center gap-1'>
                                    <Button
                                      type='button'
                                      variant='ghost'
                                      size='icon-xs'
                                      disabled={
                                        siblingIdx <= 0 ||
                                        reorderMutation.isPending
                                      }
                                      onClick={() =>
                                        handleMoveSibling(siblings, siblingIdx, -1)
                                      }
                                      title='同级上移'
                                    >
                                      <ArrowUp className='size-3.5' />
                                    </Button>
                                    <Button
                                      type='button'
                                      variant='ghost'
                                      size='icon-xs'
                                      disabled={
                                        siblingIdx < 0 ||
                                        siblingIdx >= siblings.length - 1 ||
                                        reorderMutation.isPending
                                      }
                                      onClick={() =>
                                        handleMoveSibling(siblings, siblingIdx, 1)
                                      }
                                      title='同级下移'
                                    >
                                      <ArrowDown className='size-3.5' />
                                    </Button>
                                  </div>
                                </TableCell>

                                <TableCell>
                                  <div
                                    className='flex items-start gap-1.5'
                                    style={{
                                      paddingLeft: `${node.depth * 22}px`,
                                    }}
                                  >
                                    {hasChildren ? (
                                      <button
                                        type='button'
                                        onClick={() => toggleCollapse(node.id)}
                                        className='text-muted-foreground hover:text-foreground mt-0.5 rounded p-0.5'
                                        title={isExpanded ? '折叠子级' : '展开子级'}
                                      >
                                        {isExpanded ? (
                                          <ChevronDown className='size-4' />
                                        ) : (
                                          <ChevronRight className='size-4' />
                                        )}
                                      </button>
                                    ) : (
                                      <span className='w-5 shrink-0' />
                                    )}

                                    {isFolder ? (
                                      isExpanded ? (
                                        <FolderOpen className='mt-0.5 size-4 shrink-0 text-amber-500' />
                                      ) : (
                                        <Folder className='mt-0.5 size-4 shrink-0 text-amber-500' />
                                      )
                                    ) : (
                                      <FileText className='text-muted-foreground mt-0.5 size-4 shrink-0' />
                                    )}

                                    <div className='min-w-0'>
                                      <div className='flex flex-wrap items-center gap-1.5'>
                                        <span className='font-medium'>
                                          {node.title}
                                        </span>
                                        {isFolder && (
                                          <Badge
                                            variant='outline'
                                            className='border-amber-500/40 bg-amber-500/10 px-1.5 py-0 text-[10px] text-amber-600 dark:text-amber-400'
                                          >
                                            文件夹
                                          </Badge>
                                        )}
                                        {hasChildren && (
                                          <span className='text-muted-foreground text-[11px]'>
                                            ({node.children.length} 项)
                                          </span>
                                        )}
                                      </div>
                                      {node.summary && (
                                        <div className='text-muted-foreground max-w-md truncate text-xs'>
                                          {node.summary}
                                        </div>
                                      )}
                                    </div>
                                  </div>
                                </TableCell>

                                <TableCell>
                                  {!isFolder &&
                                  node.is_published &&
                                  !hiddenByAncestor ? (
                                    <Link
                                      to='/docs/$'
                                      params={{ _splat: node.full_path }}
                                      className='text-primary inline-flex items-center gap-1 font-mono text-xs hover:underline'
                                    >
                                      /docs/{node.full_path}
                                      <ExternalLink className='size-3' />
                                    </Link>
                                  ) : (
                                    <span
                                      className='text-muted-foreground font-mono text-xs'
                                      title={
                                        isFolder
                                          ? '纯文件夹仅作目录展开，不可直接打开正文'
                                          : '未公开或父级处于草稿状态'
                                      }
                                    >
                                      /docs/{node.full_path}
                                    </span>
                                  )}
                                </TableCell>

                                <TableCell>
                                  <div className='flex flex-wrap items-center gap-1.5'>
                                    <Switch
                                      checked={node.is_published}
                                      disabled={togglePublishMutation.isPending}
                                      onCheckedChange={() =>
                                        togglePublishMutation.mutate(node)
                                      }
                                    />
                                    <Badge
                                      variant={
                                        node.is_published ? 'default' : 'outline'
                                      }
                                      className='text-[11px]'
                                    >
                                      {node.is_published ? '公开' : '草稿'}
                                    </Badge>
                                    {node.is_published && hiddenByAncestor && (
                                      <span className='text-muted-foreground text-[10px]'>
                                        父级隐藏中
                                      </span>
                                    )}
                                  </div>
                                </TableCell>

                                <TableCell className='text-muted-foreground text-xs'>
                                  <div>
                                    {dayjs(node.updated_at).format(
                                      'YYYY-MM-DD HH:mm'
                                    )}
                                  </div>
                                  {node.updated_by && (
                                    <div>by {node.updated_by}</div>
                                  )}
                                </TableCell>

                                <TableCell className='text-right'>
                                  <div className='inline-flex items-center gap-1'>
                                    <Button
                                      type='button'
                                      variant='ghost'
                                      size='icon-xs'
                                      onClick={() =>
                                        startCreate('doc', node.id, '')
                                      }
                                      title='在此下新建子文档'
                                    >
                                      <FilePlus2 className='size-3.5' />
                                    </Button>
                                    <Button
                                      type='button'
                                      variant='ghost'
                                      size='icon-xs'
                                      onClick={() =>
                                        startCreate('folder', node.id, '')
                                      }
                                      title='在此下新建子文件夹'
                                    >
                                      <FolderPlus className='size-3.5' />
                                    </Button>
                                    <Button
                                      type='button'
                                      variant='outline'
                                      size='xs'
                                      disabled={loadingDocId === node.id}
                                      onClick={() => void openEdit(node)}
                                    >
                                      <Edit3 className='size-3' />
                                      {loadingDocId === node.id
                                        ? '加载中…'
                                        : '编辑'}
                                    </Button>
                                    <Button
                                      type='button'
                                      variant='destructive'
                                      size='xs'
                                      disabled={hasChildren}
                                      title={
                                        hasChildren
                                          ? '请先移出或删除其下的子文档/子文件夹后再删除'
                                          : '删除'
                                      }
                                      onClick={() => setDeleteTarget(node)}
                                    >
                                      <Trash2 className='size-3' />
                                      删除
                                    </Button>
                                  </div>
                                </TableCell>
                              </TableRow>
                            )
                          })}
                        </TableBody>
                      </Table>
                    </div>
                  )}
                </CardContent>
              </Card>
            </TabsContent>

            <TabsContent value='assets' className='mt-4'>
              <Card data-card-hover='false'>
                <CardHeader className='flex flex-row flex-wrap items-center justify-between gap-3'>
                  <div>
                    <CardTitle className='text-base'>
                      S3 / OSS 文档资产库（{assetsList.length}）
                    </CardTitle>
                    <CardDescription>
                      所有编辑器内上传、粘贴或拖入的图片、PDF、安装包等二进制资源均存放于对象存储。
                    </CardDescription>
                  </div>
                  <div>
                    <input
                      ref={assetInputRef}
                      type='file'
                      multiple
                      className='hidden'
                      onChange={handleUploadDirectAsset}
                    />
                    <Button
                      type='button'
                      size='sm'
                      disabled={uploadingAsset}
                      onClick={() => assetInputRef.current?.click()}
                    >
                      <Upload className='size-4' />
                      {uploadingAsset ? '上传中…' : '上传资源到 S3'}
                    </Button>
                  </div>
                </CardHeader>
                <CardContent>
                  {isAssetsLoading ? (
                    <div className='space-y-3'>
                      {['a1', 'a2', 'a3'].map((k) => (
                        <Skeleton key={k} className='h-12 w-full rounded-lg' />
                      ))}
                    </div>
                  ) : assetsList.length === 0 ? (
                    <div className='text-muted-foreground py-12 text-center text-sm'>
                      尚未上传任何图片或附件资源。
                    </div>
                  ) : (
                    <div className='overflow-x-auto'>
                      <Table>
                        <TableHeader>
                          <TableRow>
                            <TableHead className='w-16'>预览</TableHead>
                            <TableHead>文件名与类型</TableHead>
                            <TableHead className='w-28'>大小</TableHead>
                            <TableHead className='w-28'>存储后端</TableHead>
                            <TableHead className='w-44'>上传信息</TableHead>
                            <TableHead className='w-52 text-right'>操作</TableHead>
                          </TableRow>
                        </TableHeader>
                        <TableBody>
                          {assetsList.map((asset) => {
                            const isImage = asset.content_type
                              .toLowerCase()
                              .startsWith('image/')
                            return (
                              <TableRow key={asset.id}>
                                <TableCell>
                                  {isImage ? (
                                    <img
                                      src={asset.public_url}
                                      alt={asset.filename}
                                      className='border-border bg-muted size-10 rounded-md border object-cover'
                                    />
                                  ) : (
                                    <div className='border-border bg-muted flex size-10 items-center justify-center rounded-md border'>
                                      <FileArchive className='text-muted-foreground size-5' />
                                    </div>
                                  )}
                                </TableCell>
                                <TableCell>
                                  <div className='flex items-center gap-1.5 font-medium'>
                                    {isImage ? (
                                      <ImageIcon className='text-muted-foreground size-3.5 shrink-0' />
                                    ) : (
                                      <FileArchive className='text-muted-foreground size-3.5 shrink-0' />
                                    )}
                                    <span className='max-w-xs truncate'>
                                      {asset.filename}
                                    </span>
                                  </div>
                                  <div className='text-muted-foreground max-w-sm truncate font-mono text-[11px]'>
                                    {asset.content_type} · {asset.object_key}
                                  </div>
                                </TableCell>
                                <TableCell className='font-mono text-xs tabular-nums'>
                                  {formatAssetSize(asset.size_bytes)}
                                </TableCell>
                                <TableCell>
                                  <Badge variant='outline' className='text-[11px]'>
                                    {asset.storage_backend === 'oss'
                                      ? '阿里云 OSS'
                                      : 'Garage S3'}
                                  </Badge>
                                </TableCell>
                                <TableCell className='text-muted-foreground text-xs'>
                                  <div>
                                    {dayjs(asset.created_at).format(
                                      'YYYY-MM-DD HH:mm'
                                    )}
                                  </div>
                                  {asset.uploaded_by && (
                                    <div>by {asset.uploaded_by}</div>
                                  )}
                                </TableCell>
                                <TableCell className='text-right'>
                                  <div className='inline-flex items-center gap-1.5'>
                                    <Button
                                      type='button'
                                      variant='outline'
                                      size='xs'
                                      onClick={() => {
                                        void copyToClipboard(
                                          buildAssetMarkdownRef(asset)
                                        )
                                        toast.success('已复制 Markdown 引用语法')
                                      }}
                                    >
                                      <Copy className='size-3' />
                                      复制引用
                                    </Button>
                                    <Button
                                      type='button'
                                      variant='outline'
                                      size='icon-xs'
                                      render={
                                        <a
                                          href={asset.public_url}
                                          target='_blank'
                                          rel='noopener noreferrer'
                                          title='打开或下载原文件'
                                        />
                                      }
                                    >
                                      <ExternalLink className='size-3' />
                                    </Button>
                                    <Button
                                      type='button'
                                      variant='destructive'
                                      size='xs'
                                      onClick={() =>
                                        setDeleteAssetTarget(asset)
                                      }
                                    >
                                      <Trash2 className='size-3' />
                                      删除
                                    </Button>
                                  </div>
                                </TableCell>
                              </TableRow>
                            )
                          })}
                        </TableBody>
                      </Table>
                    </div>
                  )}
                </CardContent>
              </Card>
            </TabsContent>
          </Tabs>
        </div>
        )}
      </div>

      <BackToTopButton scrollContainerRef={scrollContainerRef} />

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={(open) => {
          if (!open) setDeleteTarget(null)
        }}
        title={`删除${deleteTarget?.node_type === 'folder' ? '文件夹' : '文档'}「${deleteTarget?.title ?? ''}」？`}
        desc='删除后将无法恢复，公共路径也将失效。'
        confirmText='确认删除'
        destructive
        isLoading={deleteMutation.isPending}
        handleConfirm={() => {
          if (deleteTarget) deleteMutation.mutate(deleteTarget.id)
        }}
      />

      <ConfirmDialog
        open={Boolean(deleteAssetTarget)}
        onOpenChange={(open) => {
          if (!open) setDeleteAssetTarget(null)
        }}
        title={`从对象存储删除「${deleteAssetTarget?.filename ?? ''}」？`}
        desc='将同时删除 S3/OSS 中的对象本体和数据库索引，正文中若仍在引用此 URL 将无法加载。'
        confirmText='确认永久删除'
        destructive
        isLoading={deleteAssetMutation.isPending}
        handleConfirm={() => {
          if (deleteAssetTarget) deleteAssetMutation.mutate(deleteAssetTarget.id)
        }}
      />
    </Main>
  )
}
