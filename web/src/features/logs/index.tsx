import { useQuery } from '@tanstack/react-query'
import { Eye, Pause, Play, RefreshCw, Search, Terminal, Trash2 } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'

import { Dialog } from '@/components/dialog'
import { SectionPageLayout } from '@/components/layout'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { useDebounce } from '@/hooks/use-debounce'
import { api } from '@/lib/api'

interface AppLogEntry {
  id: number
  created_at: string
  level: string
  category: string
  event: string
  actor: string
  message: string
  detail: unknown
}

interface RunLogEntry {
  id: number
  timestamp: string
  level: string
  source: string
  message: string
  line: string
}

export function LogsPage() {
  const [tab, setTab] = useState<'audit' | 'runtime'>('audit')

  // Audit logs state
  const [level, setLevel] = useState('all')
  const [category, setCategory] = useState('all')
  const [kwInput, setKwInput] = useState('')
  const kw = useDebounce(kwInput, 300)
  const [page, setPage] = useState(0)
  const [detailEntry, setDetailEntry] = useState<AppLogEntry | null>(null)
  const pageSize = 50

  const { data: auditData, isLoading: auditLoading, refetch: refetchAudit } = useQuery<{
    items: AppLogEntry[]
    total: number
  }>({
    queryKey: ['admin-audit-logs', level, category, kw, page],
    enabled: tab === 'audit',
    queryFn: async () => {
      const res = await api.get('/api/paddock/logs', {
        params: {
          level: level === 'all' ? undefined : level,
          category: category === 'all' ? undefined : category,
          q: kw || undefined,
          limit: pageSize,
          offset: page * pageSize,
        },
      })
      return res.data?.data as { items: AppLogEntry[]; total: number }
    },
  })

  // Runtime ring buffer logs state
  const [runEntries, setRunEntries] = useState<RunLogEntry[]>([])
  const [following, setFollowing] = useState(true)
  const [runLevelFilter, setRunLevelFilter] = useState('all')
  const cursorRef = useRef(0)
  const termBottomRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (tab !== 'runtime') return
    let active = true

    const poll = async () => {
      try {
        const res = await api.get('/api/paddock/logs/runtime', {
          params: { since_id: cursorRef.current },
          skipErrorHandler: true,
        })
        if (!active) return
        const entries = (res.data?.data?.entries ?? []) as RunLogEntry[]
        const latestID = Number(res.data?.data?.latest_id ?? cursorRef.current)
        if (entries.length > 0) {
          cursorRef.current = latestID
          setRunEntries((prev) => [...prev, ...entries].slice(-2000))
        } else if (latestID > cursorRef.current) {
          cursorRef.current = latestID
        }
      } catch {
        // Ignore transient poll glitches cleanly
      }
    }

    void poll()
    const timer = setInterval(() => {
      if (following) void poll()
    }, 2000)
    return () => {
      active = false
      clearInterval(timer)
    }
  }, [tab, following])

  useEffect(() => {
    if (following && tab === 'runtime') {
      termBottomRef.current?.scrollIntoView({ behavior: 'smooth' })
    }
  }, [runEntries.length, following, tab])

  const filteredRuntime = runEntries.filter((e) =>
    runLevelFilter === 'all' ? true : e.level === runLevelFilter
  )

  const totalAudit = auditData?.total ?? 0
  const totalPages = Math.max(1, Math.ceil(totalAudit / pageSize))

  return (
    <>
      <SectionPageLayout fixedContent>
        <SectionPageLayout.Title>系统日志</SectionPageLayout.Title>
        <SectionPageLayout.Description>
          业务审计事件按 90 天保留写入数据库；运行日志保存在服务端 2000 行内存环形缓冲区中。
        </SectionPageLayout.Description>
        <SectionPageLayout.Content>
          <Tabs
            value={tab}
            onValueChange={(v) => setTab(v as 'audit' | 'runtime')}
            className='flex h-full flex-col gap-4'
          >
            <TabsList className='w-fit'>
              <TabsTrigger value='audit'>业务审计日志</TabsTrigger>
              <TabsTrigger value='runtime' className='gap-1.5'>
                <Terminal className='size-3.5' />
                运行实时终端
              </TabsTrigger>
            </TabsList>

            <TabsContent value='audit' className='flex min-h-0 flex-1 flex-col gap-4'>
              <div className='flex flex-wrap items-center gap-3'>
                <div className='relative w-full max-w-xs'>
                  <Search className='text-muted-foreground absolute top-2.5 left-3 size-4' />
                  <Input
                    value={kwInput}
                    onChange={(e) => {
                      setKwInput(e.target.value)
                      setPage(0)
                    }}
                    placeholder='搜索摘要 / 事件 / 操作者...'
                    className='pl-9'
                  />
                </div>
                <Select
                  value={category}
                  onValueChange={(v) => {
                    setCategory(v ?? 'all')
                    setPage(0)
                  }}
                >
                  <SelectTrigger className='w-36'><SelectValue placeholder='全部分类' /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value='all'>全部分类</SelectItem>
                    <SelectItem value='admin'>管理端 (admin)</SelectItem>
                    <SelectItem value='auth'>认证 (auth)</SelectItem>
                    <SelectItem value='account'>账号设置 (account)</SelectItem>
                    <SelectItem value='lap'>圈速 (lap)</SelectItem>
                    <SelectItem value='bot'>机器人 (bot)</SelectItem>
                  </SelectContent>
                </Select>
                <Select
                  value={level}
                  onValueChange={(v) => {
                    setLevel(v ?? 'all')
                    setPage(0)
                  }}
                >
                  <SelectTrigger className='w-32'><SelectValue placeholder='全部级别' /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value='all'>全部级别</SelectItem>
                    <SelectItem value='info'>info</SelectItem>
                    <SelectItem value='warn'>warn</SelectItem>
                    <SelectItem value='error'>error</SelectItem>
                  </SelectContent>
                </Select>
                <Button variant='outline' size='sm' className='ms-auto' onClick={() => void refetchAudit()}>
                  <RefreshCw className='mr-1.5 size-3.5' />
                  刷新
                </Button>
              </div>

              <div className='min-h-0 flex-1 overflow-auto rounded-lg border'>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead className='w-40'>时间</TableHead>
                      <TableHead className='w-20'>级别</TableHead>
                      <TableHead className='w-28'>分类</TableHead>
                      <TableHead className='w-32'>操作者</TableHead>
                      <TableHead>摘要</TableHead>
                      <TableHead className='w-16 text-right'>详情</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {auditLoading ? (
                      <TableRow>
                        <TableCell colSpan={6} className='h-32 text-center text-sm'>
                          加载中...
                        </TableCell>
                      </TableRow>
                    ) : (auditData?.items ?? []).length === 0 ? (
                      <TableRow>
                        <TableCell colSpan={6} className='text-muted-foreground h-32 text-center text-sm'>
                          暂无日志记录
                        </TableCell>
                      </TableRow>
                    ) : (
                      (auditData?.items ?? []).map((entry) => (
                        <TableRow key={entry.id}>
                          <TableCell className='text-muted-foreground font-mono text-xs tabular-nums'>
                            {entry.created_at}
                          </TableCell>
                          <TableCell>
                            <Badge
                              variant={
                                entry.level === 'error'
                                  ? 'destructive'
                                  : entry.level === 'warn'
                                    ? 'secondary'
                                    : 'outline'
                              }
                            >
                              {entry.level}
                            </Badge>
                          </TableCell>
                          <TableCell className='font-mono text-xs'>{entry.category}</TableCell>
                          <TableCell className='text-xs font-medium'>{entry.actor || '—'}</TableCell>
                          <TableCell className='text-sm'>{entry.message}</TableCell>
                          <TableCell className='text-right'>
                            <Button
                              variant='ghost'
                              size='icon'
                              onClick={() => setDetailEntry(entry)}
                            >
                              <Eye className='size-4' />
                            </Button>
                          </TableCell>
                        </TableRow>
                      ))
                    )}
                  </TableBody>
                </Table>
              </div>

              <div className='flex items-center justify-between text-sm'>
                <span className='text-muted-foreground'>
                  第 {page + 1} / {totalPages} 页 · 共 {totalAudit} 条
                </span>
                <div className='flex gap-2'>
                  <Button
                    variant='outline'
                    size='sm'
                    disabled={page === 0}
                    onClick={() => setPage((p) => Math.max(0, p - 1))}
                  >
                    上一页
                  </Button>
                  <Button
                    variant='outline'
                    size='sm'
                    disabled={page + 1 >= totalPages}
                    onClick={() => setPage((p) => p + 1)}
                  >
                    下一页
                  </Button>
                </div>
              </div>
            </TabsContent>

            <TabsContent value='runtime' className='flex min-h-0 flex-1 flex-col gap-3'>
              <div className='flex flex-wrap items-center gap-2'>
                <Button
                  size='sm'
                  variant={following ? 'default' : 'outline'}
                  onClick={() => setFollowing((f) => !f)}
                >
                  {following ? <Pause className='mr-1.5 size-3.5' /> : <Play className='mr-1.5 size-3.5' />}
                  {following ? '实时追踪中' : '已暂停'}
                </Button>
                <Select value={runLevelFilter} onValueChange={(v) => setRunLevelFilter(v ?? 'all')}>
                  <SelectTrigger className='w-32'><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value='all'>全部级别</SelectItem>
                    <SelectItem value='INFO'>INFO</SelectItem>
                    <SelectItem value='WARN'>WARN</SelectItem>
                    <SelectItem value='ERROR'>ERROR</SelectItem>
                  </SelectContent>
                </Select>
                <Button
                  size='sm'
                  variant='outline'
                  onClick={() => setRunEntries([])}
                >
                  <Trash2 className='mr-1.5 size-3.5' />
                  清屏
                </Button>
                <span className='text-muted-foreground ms-auto text-xs'>
                  已显示 {filteredRuntime.length} 行
                </span>
              </div>

              <div className='min-h-0 flex-1 overflow-auto rounded-lg border bg-zinc-950 p-4 font-mono text-xs leading-relaxed text-zinc-200'>
                {filteredRuntime.length === 0 ? (
                  <div className='text-zinc-500'>等待新的运行日志输出...</div>
                ) : (
                  filteredRuntime.map((item) => {
                    let levelColor = 'text-emerald-400'
                    if (item.level === 'WARN') levelColor = 'text-amber-400'
                    if (item.level === 'ERROR') levelColor = 'text-red-400'
                    return (
                      <div key={item.id} className='whitespace-pre-wrap'>
                        <span className='text-zinc-500'>{item.timestamp} </span>
                        <span className={levelColor}>{item.level.padEnd(5, ' ')} </span>
                        <span className='text-sky-400'>[{item.source}] </span>
                        <span>{item.message}</span>
                      </div>
                    )
                  })
                )}
                <div ref={termBottomRef} />
              </div>
            </TabsContent>
          </Tabs>
        </SectionPageLayout.Content>
      </SectionPageLayout>

      <Dialog
        open={!!detailEntry}
        onOpenChange={(o) => !o && setDetailEntry(null)}
        title={`事件详情 #${detailEntry?.id}`}
        description={`${detailEntry?.event} · ${detailEntry?.created_at}`}
      >
        <pre className='bg-muted max-h-96 overflow-auto rounded-lg p-3 font-mono text-xs'>
          {JSON.stringify(detailEntry?.detail ?? {}, null, 2)}
        </pre>
      </Dialog>
    </>
  )
}
