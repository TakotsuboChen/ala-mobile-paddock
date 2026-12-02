import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import dayjs from 'dayjs'
import {
  ArrowLeft,
  ArrowRight,
  BookOpen,
  ChevronDown,
  ChevronRight,
  Download,
  FileText,
  Folder,
  FolderOpen,
  ListTree,
  Lock,
  Menu,
  Search,
} from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'

import { PublicLayout } from '@/components/layout'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { Skeleton } from '@/components/ui/skeleton'
import { useStatus } from '@/hooks/use-status'
import { cn } from '@/lib/utils'

import {
  type DocDetail,
  type DocSummary,
  fetchPublicDoc,
  fetchPublicDocsList,
  normalizeClientDocPath,
} from './api'
import { BackToTopButton } from './components/back-to-top-button'
import { DocToc } from './components/doc-toc'
import {
  buildDocTree,
  type DocTreeNode,
  filterDocTree,
  findAncestorsByPath,
  findNodeByPath,
  flattenReadableDocs,
} from './components/doc-tree-utils'
import { MarkdownRenderer } from './components/markdown-renderer'
import { extractMarkdownHeadings } from './components/toc-utils'

interface DocsPortalPageProps {
  docPath?: string
}

interface VisitorTreeBranchProps {
  nodes: DocTreeNode[]
  activePath: string
  forceExpand: boolean
  collapsedIds: Set<string>
  onToggleCollapse: (id: string) => void
  onNavigate: () => void
  level?: number
}

function VisitorTreeBranch({
  nodes,
  activePath,
  forceExpand,
  collapsedIds,
  onToggleCollapse,
  onNavigate,
  level = 0,
}: VisitorTreeBranchProps) {
  return (
    <div
      className={cn(
        'space-y-0.5',
        level > 0 && 'border-border/60 ml-2.5 border-l pl-2'
      )}
    >
      {nodes.map((node) => {
        const hasChildren = node.children.length > 0
        const isExpanded = forceExpand || !collapsedIds.has(node.id)
        const isFolder = node.node_type === 'folder'
        const isActive = !isFolder && node.full_path === activePath

        if (isFolder) {
          // Pure folder: non-navigable, clicking toggles expand/collapse.
          return (
            <div key={node.id}>
              <button
                type='button'
                onClick={() => onToggleCollapse(node.id)}
                aria-expanded={isExpanded}
                className='text-foreground hover:bg-muted/70 flex w-full items-center gap-1.5 rounded-lg px-2 py-1.5 text-left text-sm transition-colors'
              >
                {hasChildren ? (
                  isExpanded ? (
                    <ChevronDown className='text-muted-foreground size-3.5 shrink-0' />
                  ) : (
                    <ChevronRight className='text-muted-foreground size-3.5 shrink-0' />
                  )
                ) : (
                  <span className='size-3.5 shrink-0' />
                )}
                {isExpanded ? (
                  <FolderOpen className='size-3.5 shrink-0 text-amber-500' />
                ) : (
                  <Folder className='size-3.5 shrink-0 text-amber-500' />
                )}
                <span className='truncate font-medium'>{node.title}</span>
              </button>

              {hasChildren && isExpanded && (
                <VisitorTreeBranch
                  nodes={node.children}
                  activePath={activePath}
                  forceExpand={forceExpand}
                  collapsedIds={collapsedIds}
                  onToggleCollapse={onToggleCollapse}
                  onNavigate={onNavigate}
                  level={level + 1}
                />
              )}
            </div>
          )
        }

        return (
          <div key={node.id}>
            <div
              className={cn(
                'flex items-center gap-1 rounded-lg transition-colors',
                isActive
                  ? 'bg-primary/10 text-primary'
                  : 'hover:bg-muted/70 text-foreground'
              )}
            >
              {hasChildren ? (
                <button
                  type='button'
                  onClick={() => onToggleCollapse(node.id)}
                  aria-expanded={isExpanded}
                  aria-label={isExpanded ? '折叠子文档' : '展开子文档'}
                  className='text-muted-foreground hover:text-foreground ml-1 rounded p-1'
                >
                  {isExpanded ? (
                    <ChevronDown className='size-3.5' />
                  ) : (
                    <ChevronRight className='size-3.5' />
                  )}
                </button>
              ) : (
                <span className='ml-1 w-5.5 shrink-0' />
              )}

              <Link
                to='/docs/$'
                params={{ _splat: node.full_path }}
                onClick={onNavigate}
                className='flex min-w-0 flex-1 items-center gap-2 py-1.5 pr-2 text-sm'
              >
                <FileText
                  className={cn(
                    'size-3.5 shrink-0',
                    isActive ? 'text-primary' : 'text-muted-foreground'
                  )}
                />
                <span className='truncate font-medium'>{node.title}</span>
              </Link>
            </div>

            {hasChildren && isExpanded && (
              <VisitorTreeBranch
                nodes={node.children}
                activePath={activePath}
                forceExpand={forceExpand}
                collapsedIds={collapsedIds}
                onToggleCollapse={onToggleCollapse}
                onNavigate={onNavigate}
                level={level + 1}
              />
            )}
          </div>
        )
      })}
    </div>
  )
}

interface DocsDirectoryContentProps {
  searchQuery: string
  onSearchChange: (val: string) => void
  isListLoading: boolean
  hasAnyDocs: boolean
  filteredTree: DocTreeNode[]
  activePath: string
  collapsedIds: Set<string>
  onToggleCollapse: (id: string) => void
  onNavigate: () => void
  treeClassName?: string
}

function DocsDirectoryContent({
  searchQuery,
  onSearchChange,
  isListLoading,
  hasAnyDocs,
  filteredTree,
  activePath,
  collapsedIds,
  onToggleCollapse,
  onNavigate,
  treeClassName,
}: DocsDirectoryContentProps) {
  return (
    <div className='space-y-3'>
      <div className='relative'>
        <Search className='text-muted-foreground pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2' />
        <Input
          value={searchQuery}
          onChange={(e) => onSearchChange(e.target.value)}
          placeholder='筛选文档…'
          className='h-8 pl-8 text-xs'
        />
      </div>

      <div
        className={cn(
          'border-border/70 bg-card/60 overflow-y-auto rounded-xl border p-2',
          treeClassName
        )}
      >
        {isListLoading ? (
          <div className='space-y-2 p-1'>
            {['d1', 'd2', 'd3', 'd4'].map((k) => (
              <Skeleton key={k} className='h-8 w-full rounded-md' />
            ))}
          </div>
        ) : filteredTree.length === 0 ? (
          <div className='text-muted-foreground px-2 py-6 text-center text-xs'>
            {!hasAnyDocs ? '暂无文档' : '无匹配文档'}
          </div>
        ) : (
          <VisitorTreeBranch
            nodes={filteredTree}
            activePath={activePath}
            forceExpand={Boolean(searchQuery.trim())}
            collapsedIds={collapsedIds}
            onToggleCollapse={onToggleCollapse}
            onNavigate={onNavigate}
          />
        )}
      </div>
    </div>
  )
}

export function DocsPortalPage({ docPath }: DocsPortalPageProps) {
  const { status } = useStatus()
  const [searchQuery, setSearchQuery] = useState('')
  const [mobileMenuOpen, setMobileMenuOpen] = useState(false)
  const [mobileTocOpen, setMobileTocOpen] = useState(false)
  const [collapsedIds, setCollapsedIds] = useState<Set<string>>(() => new Set())

  const brandTitle = status?.system_name ? `${status.system_name} 文档中心` : 'CAMDA 文档中心'

  useEffect(() => {
    if (typeof document !== 'undefined') {
      document.title = brandTitle
    }
  }, [brandTitle])

  const normalizedRoutePath = docPath ? normalizeClientDocPath(docPath) : ''

  const { data: docsList = [], isLoading: isListLoading } = useQuery<DocSummary[]>({
    queryKey: ['docs-list', 'public'],
    queryFn: fetchPublicDocsList,
    staleTime: 15_000,
  })

  const fullTree = useMemo(() => buildDocTree(docsList), [docsList])
  const readableDocs = useMemo(() => flattenReadableDocs(fullTree), [fullTree])
  const filteredTree = useMemo(
    () => filterDocTree(fullTree, searchQuery),
    [fullTree, searchQuery]
  )

  const matchedTreeNode = useMemo(
    () => (normalizedRoutePath ? findNodeByPath(fullTree, normalizedRoutePath) : null),
    [fullTree, normalizedRoutePath]
  )
  const matchedFolderNode =
    matchedTreeNode?.node_type === 'folder' ? matchedTreeNode : null

  const effectiveDocPath =
    normalizedRoutePath || readableDocs[0]?.full_path || ''

  const {
    data: activeDoc,
    isLoading: isDocLoading,
    isError: isDocError,
  } = useQuery<DocDetail>({
    queryKey: ['doc-detail', 'public', effectiveDocPath],
    queryFn: () => fetchPublicDoc(effectiveDocPath),
    enabled: Boolean(effectiveDocPath) && !matchedFolderNode,
    retry: false,
  })

  const headings = useMemo(
    () => extractMarkdownHeadings(activeDoc?.content ?? '', 4),
    [activeDoc?.content]
  )

  const breadcrumbs = useMemo(
    () =>
      activeDoc ? findAncestorsByPath(fullTree, activeDoc.full_path) : [],
    [fullTree, activeDoc]
  )

  const activeIndex = readableDocs.findIndex(
    (d) => d.full_path === effectiveDocPath
  )
  const prevDoc = activeIndex > 0 ? readableDocs[activeIndex - 1] : null
  const nextDoc =
    activeIndex >= 0 && activeIndex < readableDocs.length - 1
      ? readableDocs[activeIndex + 1]
      : null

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

  const handleExportCurrent = () => {
    if (!activeDoc) return
    const blob = new Blob([activeDoc.content], {
      type: 'text/markdown;charset=utf-8',
    })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `${activeDoc.slug}.md`
    document.body.appendChild(a)
    a.click()
    a.remove()
    URL.revokeObjectURL(url)
  }

  const folderReadableChildren = useMemo(
    () => (matchedFolderNode ? flattenReadableDocs(matchedFolderNode.children) : []),
    [matchedFolderNode]
  )

  const hasFloatingToc = Boolean(activeDoc && !matchedFolderNode && headings.length > 0)

  return (
    <PublicLayout
      showMainContainer={false}
      headerProps={{
        showNav: false,
        showAuthButtons: false,
        brandTo: '/docs',
        syncDocumentTitle: false,
        mobileLeftSlot: (
          <Button
            type='button'
            variant='ghost'
            size='icon-sm'
            className='lg:hidden'
            onClick={() => setMobileMenuOpen(true)}
            aria-label='打开文档目录'
            title='文档目录'
          >
            <Menu className='size-5' />
          </Button>
        ),
      }}
    >
      <main className='mx-auto max-w-7xl px-4 py-6 sm:px-6'>
        <div className='flex flex-col gap-6 lg:flex-row lg:items-start'>
          {/* Desktop Left Directory Sidebar */}
          <aside className='hidden w-64 shrink-0 space-y-3 lg:sticky lg:top-20 lg:block'>
            <div className='flex items-center gap-1.5 text-sm font-semibold'>
              <BookOpen className='text-primary size-4' />
              文档目录
            </div>
            <DocsDirectoryContent
              searchQuery={searchQuery}
              onSearchChange={setSearchQuery}
              isListLoading={isListLoading}
              hasAnyDocs={docsList.length > 0}
              filteredTree={filteredTree}
              activePath={activeDoc?.full_path ?? effectiveDocPath}
              collapsedIds={collapsedIds}
              onToggleCollapse={toggleCollapse}
              onNavigate={() => setMobileMenuOpen(false)}
              treeClassName='max-h-[68vh]'
            />
          </aside>

          {/* Center Document Content */}
          <div className='min-w-0 flex-1'>
            {isListLoading ? (
              <Card data-card-hover='false'>
                <CardContent className='space-y-4 p-8'>
                  <Skeleton className='h-8 w-2/5' />
                  <Skeleton className='h-4 w-3/4' />
                  <Skeleton className='h-48 w-full' />
                </CardContent>
              </Card>
            ) : readableDocs.length === 0 && !normalizedRoutePath ? (
              <Card data-card-hover='false'>
                <CardContent className='flex flex-col items-center justify-center gap-4 px-6 py-16 text-center'>
                  <div className='bg-muted flex size-12 items-center justify-center rounded-full'>
                    <BookOpen className='text-muted-foreground size-6' />
                  </div>
                  <div className='space-y-1.5'>
                    <h1 className='text-xl font-semibold'>暂无已发布的文档</h1>
                    <p className='text-muted-foreground max-w-md text-sm'>
                      管理员尚未发布任何文档，请稍后再来查看。
                    </p>
                  </div>
                  <div className='flex flex-wrap justify-center gap-2.5 pt-2'>
                    <Button
                      type='button'
                      variant='outline'
                      render={<Link to='/' />}
                    >
                      <ArrowLeft className='size-4' />
                      返回围场主页
                    </Button>
                  </div>
                </CardContent>
              </Card>
            ) : matchedFolderNode ? (
              <Card data-card-hover='false'>
                <CardContent className='space-y-5 p-6 sm:p-8'>
                  <div className='space-y-2 border-b pb-4'>
                    <div className='text-muted-foreground flex items-center gap-2 text-xs'>
                      <FolderOpen className='size-4 text-amber-500' />
                      <span>目录分组</span>
                    </div>
                    <h1 className='text-2xl font-bold tracking-tight'>
                      {matchedFolderNode.title}
                    </h1>
                    {matchedFolderNode.summary && (
                      <p className='text-muted-foreground text-sm'>
                        {matchedFolderNode.summary}
                      </p>
                    )}
                  </div>
                  <div className='grid gap-3 sm:grid-cols-2'>
                    {folderReadableChildren.map((child) => (
                      <Link
                        key={child.id}
                        to='/docs/$'
                        params={{ _splat: child.full_path }}
                        className='border-border hover:border-primary/50 bg-background flex items-start gap-3 rounded-xl border p-4 transition-colors'
                      >
                        <FileText className='text-primary mt-0.5 size-4 shrink-0' />
                        <div className='min-w-0'>
                          <div className='truncate font-medium'>{child.title}</div>
                          {child.summary && (
                            <div className='text-muted-foreground mt-0.5 line-clamp-2 text-xs'>
                              {child.summary}
                            </div>
                          )}
                        </div>
                      </Link>
                    ))}
                  </div>
                </CardContent>
              </Card>
            ) : isDocLoading ? (
              <Card data-card-hover='false'>
                <CardContent className='space-y-4 p-8'>
                  <Skeleton className='h-8 w-1/2' />
                  <Skeleton className='h-4 w-2/3' />
                  <Skeleton className='h-64 w-full' />
                </CardContent>
              </Card>
            ) : isDocError || !activeDoc ? (
              <Card data-card-hover='false'>
                <CardContent className='flex flex-col items-center justify-center gap-4 px-6 py-16 text-center'>
                  <div className='bg-muted flex size-12 items-center justify-center rounded-full'>
                    <Lock className='text-muted-foreground size-5' />
                  </div>
                  <div className='space-y-1'>
                    <h1 className='text-xl font-semibold'>文档不存在或未发布</h1>
                    <p className='text-muted-foreground text-sm'>
                      路径 <code className='font-mono'>/docs/{effectiveDocPath}</code>{' '}
                      对应的内容不存在或尚未公开。
                    </p>
                  </div>
                  <div className='flex gap-2'>
                    <Button
                      type='button'
                      variant='outline'
                      render={<Link to='/docs' />}
                    >
                      浏览默认文档
                    </Button>
                  </div>
                </CardContent>
              </Card>
            ) : (
              <div className='space-y-6 pb-16 sm:pb-6'>
                <article className='border-border bg-card rounded-2xl border px-5 py-6 sm:px-8 sm:py-8'>
                  <header className='border-border/70 mb-6 border-b pb-5'>
                    <div className='flex flex-wrap items-start justify-between gap-4'>
                      <div className='space-y-2'>
                        {breadcrumbs.length > 0 && (
                          <nav
                            aria-label='文档路径层级'
                            className='text-muted-foreground flex flex-wrap items-center gap-1.5 text-xs'
                          >
                            {breadcrumbs.map((crumb) => (
                              <span key={crumb.id} className='inline-flex items-center gap-1'>
                                {crumb.node_type === 'folder' ? (
                                  <span className='inline-flex items-center gap-1'>
                                    <Folder className='size-3 text-amber-500' />
                                    {crumb.title}
                                  </span>
                                ) : (
                                  <Link
                                    to='/docs/$'
                                    params={{ _splat: crumb.full_path }}
                                    className='hover:text-primary inline-flex items-center gap-1 transition-colors'
                                  >
                                    <FileText className='size-3' />
                                    {crumb.title}
                                  </Link>
                                )}
                                <ChevronRight className='size-3 opacity-60' />
                              </span>
                            ))}
                          </nav>
                        )}
                        <h1 className='text-2xl font-bold tracking-tight sm:text-3xl'>
                          {activeDoc.title}
                        </h1>
                        {activeDoc.summary && (
                          <p className='text-muted-foreground text-sm sm:text-base'>
                            {activeDoc.summary}
                          </p>
                        )}
                        <div className='text-muted-foreground flex flex-wrap items-center gap-x-4 gap-y-1 text-xs'>
                          <span>
                            最后更新：
                            {dayjs(activeDoc.updated_at).format('YYYY-MM-DD HH:mm')}
                          </span>
                          {activeDoc.updated_by && (
                            <span>编辑者：{activeDoc.updated_by}</span>
                          )}
                        </div>
                      </div>

                      <div className='flex flex-wrap items-center gap-2'>
                        <Button
                          type='button'
                          variant='outline'
                          size='sm'
                          onClick={handleExportCurrent}
                        >
                          <Download className='size-3.5' />
                          导出 .md
                        </Button>
                      </div>
                    </div>
                  </header>

                  {activeDoc.content.trim() ? (
                    <MarkdownRenderer content={activeDoc.content} />
                  ) : (
                    <div className='text-muted-foreground py-12 text-center text-sm'>
                      此文档暂无正文内容。
                    </div>
                  )}
                </article>

                {(prevDoc || nextDoc) && (
                  <div className='grid gap-3 sm:grid-cols-2'>
                    {prevDoc ? (
                      <Link
                        to='/docs/$'
                        params={{ _splat: prevDoc.full_path }}
                        className='border-border hover:border-primary/50 bg-card flex items-center gap-3 rounded-xl border p-4 transition-colors'
                      >
                        <ArrowLeft className='text-muted-foreground size-4 shrink-0' />
                        <div className='min-w-0'>
                          <div className='text-muted-foreground text-xs'>上一篇</div>
                          <div className='truncate text-sm font-medium'>
                            {prevDoc.title}
                          </div>
                        </div>
                      </Link>
                    ) : (
                      <div />
                    )}

                    {nextDoc && (
                      <Link
                        to='/docs/$'
                        params={{ _splat: nextDoc.full_path }}
                        className='border-border hover:border-primary/50 bg-card flex items-center justify-end gap-3 rounded-xl border p-4 text-right transition-colors'
                      >
                        <div className='min-w-0'>
                          <div className='text-muted-foreground text-xs'>下一篇</div>
                          <div className='truncate text-sm font-medium'>
                            {nextDoc.title}
                          </div>
                        </div>
                        <ArrowRight className='text-muted-foreground size-4 shrink-0' />
                      </Link>
                    )}
                  </div>
                )}
              </div>
            )}
          </div>

          {/* Desktop Right Table of Contents */}
          {activeDoc && !matchedFolderNode && headings.length > 0 && (
            <aside className='hidden w-56 shrink-0 xl:sticky xl:top-20 xl:block'>
              <DocToc headings={headings} />
            </aside>
          )}
        </div>
      </main>

      {/* Mobile Left Directory Sheet (instead of top inline toggle) */}
      <Sheet open={mobileMenuOpen} onOpenChange={setMobileMenuOpen}>
        <SheetContent side='left' className='w-72 gap-0 p-0'>
          <SheetHeader className='border-b px-4 py-3'>
            <SheetTitle className='flex items-center gap-2 text-sm'>
              <BookOpen className='text-primary size-4' />
              文档目录
            </SheetTitle>
            <SheetDescription className='sr-only'>
              浏览全部文档分类与子文档目录
            </SheetDescription>
          </SheetHeader>
          <div className='min-h-0 flex-1 overflow-y-auto p-3'>
            <DocsDirectoryContent
              searchQuery={searchQuery}
              onSearchChange={setSearchQuery}
              isListLoading={isListLoading}
              hasAnyDocs={docsList.length > 0}
              filteredTree={filteredTree}
              activePath={activeDoc?.full_path ?? effectiveDocPath}
              collapsedIds={collapsedIds}
              onToggleCollapse={toggleCollapse}
              onNavigate={() => setMobileMenuOpen(false)}
              treeClassName='max-h-none border-0 bg-transparent p-0'
            />
          </div>
        </SheetContent>
      </Sheet>

      {/* Mobile / Tablet Floating Right Table-of-Contents Sheet */}
      {hasFloatingToc && (
        <Sheet open={mobileTocOpen} onOpenChange={setMobileTocOpen}>
          <SheetContent side='right' className='w-72 gap-0 p-0'>
            <SheetHeader className='border-b px-4 py-3'>
              <SheetTitle className='flex items-center gap-2 text-sm'>
                <ListTree className='text-primary size-4' />
                本页目录
              </SheetTitle>
              <SheetDescription className='sr-only'>
                快速跳转到当前文档的章节标题
              </SheetDescription>
            </SheetHeader>
            <div className='min-h-0 flex-1 overflow-y-auto px-4 py-3'>
              <DocToc
                headings={headings}
                hideTitle
                onItemSelect={(id) => {
                  setMobileTocOpen(false)
                  window.setTimeout(() => {
                    document
                      .getElementById(id)
                      ?.scrollIntoView({ behavior: 'smooth', block: 'start' })
                  }, 180)
                }}
              />
            </div>
          </SheetContent>
        </Sheet>
      )}

      {/* Bottom-Right Floating Action Dock: Mobile TOC Icon + Back-to-Top */}
      <div className='fixed right-4 bottom-4 z-30 flex flex-col items-end gap-2.5 sm:right-6 sm:bottom-6'>
        {hasFloatingToc && (
          <Button
            type='button'
            size='icon'
            variant='outline'
            onClick={() => setMobileTocOpen(true)}
            aria-label='本页目录'
            title='本页目录'
            className='bg-background/95 hover:bg-accent size-10 rounded-full shadow-lg backdrop-blur-sm xl:hidden'
          >
            <ListTree className='size-4' />
          </Button>
        )}
        <BackToTopButton stacked />
      </div>
    </PublicLayout>
  )
}
