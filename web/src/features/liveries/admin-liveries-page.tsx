import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Ban, Check, Eye, Plus, RefreshCw, Search, Send, ShieldAlert, Trash2, X } from 'lucide-react'
import { useEffect, useState } from 'react'
import { toast } from 'sonner'

import { Dialog } from '@/components/dialog'
import { SectionPageLayout } from '@/components/layout'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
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

interface AdminPackRow {
  id: string
  category: 'real_regular' | 'real_special' | 'fictional'
  pack_kind: 'pack' | 'single' | 'full_set'
  era: number | null
  season_year: number | null
  gp_id: number | null
  gp_name: string
  title: string
  cover_url: string
  bundle_version: number
  download_count: number
  owner_username: string
  item_count: number
  updated_at: string
}

interface AdminPackItem {
  id: string
  era: number
  era_name: string
  team_id: number
  team_name: string
  slot_type: string
  slot_label: string
  paint_metallic: number
  finish_matte: number
  canonical_name: string
  preview_url: string
  item_version: number
  author_username: string
  updated_at: string
}

interface AdminSubmissionRow {
  id: string
  submitter_id: string
  submitter_username: string
  action_type: string
  target_pack_id: string | null
  status: string
  meta: {
    category: string
    pack_kind: string
    era?: number | null
    season_year?: number | null
    gp_name?: string
    title: string
    description?: string
    review_note?: string
  }
  is_original?: boolean
  item_count: number
  slots: Array<{
    slot_key: string
    era: number
    team_id: number
    team_name: string
    slot_type: string
    slot_label: string
    preview_url: string
  }>
  proofs?: Array<{
    id: string
    thumb_url: string
    full_url: string
    width: number
    height: number
  }>
  claimed_username: string
  reviewed_username: string
  review_reason: string
  penalty_kind: string
  penalty_days: number
  created_at: string
  updated_at: string
  reviewed_at: string | null
}

interface CatalogGPRow {
  id: number
  season_year: number
  round_order: number
  gp_slug: string
  gp_name: string
}

interface AdminFeedbackRow {
  id: string
  pack_id: string | null
  pack_title: string
  pack_is_original: boolean
  source: string
  reporter_id: string
  reporter_username: string
  content: string
  status: string
  handle_note: string
  handled_username: string
  author_reply: string
  penalty_kind: string
  penalty_days: number
  created_at: string
  updated_at: string
  handled_at: string | null
}

function AuthBlobImg({
  src,
  alt,
  onClick,
  className = 'size-24 rounded border object-cover',
}: {
  src: string
  alt: string
  onClick?: () => void
  className?: string
}) {
  const [blobUrl, setBlobUrl] = useState<string>('')
  useEffect(() => {
    let active = true
    let created = ''
    if (!src) return
    void api
      .get(src, { responseType: 'blob' })
      .then((res) => {
        if (!active) return
        created = URL.createObjectURL(res.data as Blob)
        setBlobUrl(created)
      })
      .catch(() => {})
    return () => {
      active = false
      if (created) URL.revokeObjectURL(created)
    }
  }, [src])

  if (!blobUrl) {
    return (
      <div className='bg-muted text-muted-foreground flex size-24 items-center justify-center rounded border text-[11px]'>
        预览加载中
      </div>
    )
  }
  return (
    <img
      src={blobUrl}
      alt={alt}
      onClick={onClick}
      className={`${className}${onClick ? ' cursor-pointer hover:opacity-90' : ''}`}
    />
  )
}

const categoryText: Record<string, string> = {
  real_regular: '现实常规',
  real_special: '现实特涂',
  fictional: '虚构创作',
}

const subStatusText: Record<string, string> = {
  draft_expired: '草稿已失效',
  pending: '待认领',
  claimed: '审核中',
  publishing: '审核通过，正在缓存',
  approved: '已上架',
  rejected_editable: '打回待改',
  deleted_violation: '违规已删',
  withdrawn: '已撤回',
}

const fbStatusText: Record<string, string> = {
  pending: '待处理',
  resolved: '核实并已处理',
  rejected: '不予受理',
  invalid_punished: '已处罚反馈人',
  forwarded_to_author: '已反馈给作者',
  author_resolved: '作者已核实处理',
  author_rejected: '作者不予受理',
  author_punished: '已处罚作者',
}

const penaltyKindText: Record<string, string> = {
  cooldown: '上传冷却期',
  livery_ban: '永久封禁涂装功能',
  paddock_ban: '全站封号',
  feedback_cooldown: '反馈冷却期',
  feedback_ban: '永久封禁反馈功能',
}

export function AdminLiveriesManagePage() {
  const queryClient = useQueryClient()
  const [tab, setTab] = useState('packs')
  const [packQuery, setPackQuery] = useState('')
  const debouncedPackQuery = useDebounce(packQuery, 300)
  const [packCategory, setPackCategory] = useState('all')
  const [subStatus, setSubStatus] = useState('pending')

  const [detailPackId, setDetailPackId] = useState<string | null>(null)
  const [inspectSub, setInspectSub] = useState<AdminSubmissionRow | null>(null)
  const [decideTarget, setDecideTarget] = useState<{
    sub: AdminSubmissionRow
    decision: 'approve' | 'reject_editable' | 'delete_violation'
  } | null>(null)
  const [decideReason, setDecideReason] = useState('')
  const [penaltyKind, setPenaltyKind] = useState('cooldown')
  const [penaltyDays, setPenaltyDays] = useState('3')

  const [catalogOpen, setCatalogOpen] = useState(false)
  const [gpYear, setGpYear] = useState('2027')
  const [gpRound, setGpRound] = useState('1')
  const [gpSlug, setGpSlug] = useState('')
  const [gpName, setGpName] = useState('')

  const [inspectProofUrl, setInspectProofUrl] = useState<string | null>(null)
  const [fbStatus, setFbStatus] = useState('pending')
  const [fbHandleTarget, setFbHandleTarget] = useState<{
    fb: AdminFeedbackRow
    status: 'resolved' | 'rejected' | 'invalid_punished' | 'forwarded_to_author' | 'author_punished'
  } | null>(null)
  const [fbHandleNote, setFbHandleNote] = useState('')
  const [fbPenaltyKind, setFbPenaltyKind] = useState('feedback_cooldown')
  const [fbPenaltyDays, setFbPenaltyDays] = useState('3')
  const [fbDeletePack, setFbDeletePack] = useState(true)

  const packsQuery = useQuery<{ total: number; items: AdminPackRow[] }>({
    queryKey: ['admin-livery-packs', debouncedPackQuery, packCategory],
    queryFn: async () => {
      const res = await api.get('/api/paddock/liveries/packs', {
        params: { q: debouncedPackQuery || undefined, category: packCategory, limit: 50 },
      })
      return res.data?.data as { total: number; items: AdminPackRow[] }
    },
  })

  const packDetailQuery = useQuery<{ pack: AdminPackRow; items: AdminPackItem[] }>({
    queryKey: ['admin-livery-pack-detail', detailPackId],
    enabled: !!detailPackId,
    queryFn: async () => {
      const res = await api.get(`/api/paddock/liveries/packs/${detailPackId}`)
      return res.data?.data as { pack: AdminPackRow; items: AdminPackItem[] }
    },
  })

  const submissionsQuery = useQuery<{ total: number; items: AdminSubmissionRow[] }>({
    queryKey: ['admin-livery-submissions', subStatus],
    queryFn: async () => {
      const res = await api.get('/api/paddock/liveries/submissions', {
        params: { status: subStatus, limit: 50 },
      })
      return res.data?.data as { total: number; items: AdminSubmissionRow[] }
    },
  })

  const catalogQuery = useQuery<{ items: CatalogGPRow[] }>({
    queryKey: ['admin-livery-catalog'],
    queryFn: async () => {
      const res = await api.get('/api/paddock/liveries/catalog')
      return res.data?.data as { items: CatalogGPRow[] }
    },
  })

  const feedbacksQuery = useQuery<{ total: number; items: AdminFeedbackRow[] }>({
    queryKey: ['admin-livery-feedbacks', fbStatus],
    queryFn: async () => {
      const res = await api.get('/api/paddock/liveries/feedbacks', {
        params: { status: fbStatus, limit: 50 },
      })
      return res.data?.data as { total: number; items: AdminFeedbackRow[] }
    },
  })

  const deletePackMutation = useMutation({
    mutationFn: async (packId: string) => {
      await api.delete(`/api/paddock/liveries/packs/${packId}`)
    },
    onSuccess: () => {
      toast.success('涂装已下架')
      setDetailPackId(null)
      void queryClient.invalidateQueries({ queryKey: ['admin-livery-packs'] })
    },
  })

  const deleteItemMutation = useMutation({
    mutationFn: async ({ packId, itemId }: { packId: string; itemId: string }) => {
      await api.delete(`/api/paddock/liveries/packs/${packId}/items/${itemId}`)
    },
    onSuccess: () => {
      toast.success('已移除该涂装槽位')
      void queryClient.invalidateQueries({ queryKey: ['admin-livery-pack-detail'] })
      void queryClient.invalidateQueries({ queryKey: ['admin-livery-packs'] })
    },
  })

  const decideMutation = useMutation({
    mutationFn: async () => {
      if (!decideTarget) return
      await api.post(`/api/paddock/liveries/submissions/${decideTarget.sub.id}/decide`, {
        decision: decideTarget.decision,
        reason: decideReason,
        penalty_kind: penaltyKind,
        penalty_days: Number(penaltyDays) || 3,
        force_merge: true,
      })
    },
    onSuccess: () => {
      toast.success('审核裁决已提交')
      setDecideTarget(null)
      setInspectSub(null)
      setDecideReason('')
      void queryClient.invalidateQueries({ queryKey: ['admin-livery-submissions'] })
      void queryClient.invalidateQueries({ queryKey: ['admin-livery-packs'] })
    },
  })

  const addCatalogMutation = useMutation({
    mutationFn: async () => {
      await api.post('/api/paddock/liveries/catalog', {
        season_year: Number(gpYear),
        round_order: Number(gpRound),
        gp_slug: gpSlug,
        gp_name: gpName,
      })
    },
    onSuccess: () => {
      toast.success('已新增官方大奖赛记录')
      setCatalogOpen(false)
      setGpSlug('')
      setGpName('')
      void queryClient.invalidateQueries({ queryKey: ['admin-livery-catalog'] })
    },
  })

  const deleteCatalogMutation = useMutation({
    mutationFn: async (id: number) => {
      await api.delete(`/api/paddock/liveries/catalog/${id}`)
    },
    onSuccess: () => {
      toast.success('已删除赛历条目')
      void queryClient.invalidateQueries({ queryKey: ['admin-livery-catalog'] })
    },
  })

  const handleFeedbackMutation = useMutation({
    mutationFn: async () => {
      if (!fbHandleTarget) return
      await api.post(`/api/paddock/liveries/feedbacks/${fbHandleTarget.fb.id}/handle`, {
        status: fbHandleTarget.status,
        handle_note: fbHandleNote,
        penalty_kind: fbPenaltyKind,
        penalty_days: Number(fbPenaltyDays) || 3,
        delete_pack: fbHandleTarget.status === 'author_punished' ? fbDeletePack : undefined,
      })
    },
    onSuccess: () => {
      toast.success('反馈已处理')
      setFbHandleTarget(null)
      setFbHandleNote('')
      void queryClient.invalidateQueries({ queryKey: ['admin-livery-feedbacks'] })
      void queryClient.invalidateQueries({ queryKey: ['admin-livery-packs'] })
    },
  })

  return (
    <>
      <SectionPageLayout fixedContent>
        <SectionPageLayout.Title>涂装管理</SectionPageLayout.Title>
        <SectionPageLayout.Description>
          管理在架涂装与槽位、查看与裁决涂装审核队列、热维护 F1 官方大奖赛赛历字典。
        </SectionPageLayout.Description>
        <SectionPageLayout.Actions>
          <Button
            variant='outline'
            size='sm'
            onClick={() => {
              void packsQuery.refetch()
              void submissionsQuery.refetch()
              void feedbacksQuery.refetch()
              void catalogQuery.refetch()
            }}
          >
            <RefreshCw className='mr-1.5 size-4' />
            刷新全部
          </Button>
        </SectionPageLayout.Actions>

        <SectionPageLayout.Content>
          <Tabs value={tab} onValueChange={setTab} className='flex h-full flex-col gap-3'>
            <TabsList className='w-fit'>
              <TabsTrigger value='packs'>在架涂装</TabsTrigger>
              <TabsTrigger value='submissions'>审核队列与日志</TabsTrigger>
              <TabsTrigger value='feedbacks'>问题反馈</TabsTrigger>
              <TabsTrigger value='catalog'>官方赛历字典</TabsTrigger>
            </TabsList>

            <TabsContent value='packs' className='flex min-h-0 flex-1 flex-col gap-3'>
              <div className='flex flex-wrap items-center gap-2'>
                <div className='relative min-w-60 flex-1'>
                  <Search className='text-muted-foreground absolute top-2.5 left-3 size-4' />
                  <Input
                    value={packQuery}
                    onChange={(e) => setPackQuery(e.target.value)}
                    placeholder='搜索套装标题、车队、年份、作者...'
                    className='pl-9'
                  />
                </div>
                <Select value={packCategory} onValueChange={(v) => v && setPackCategory(v)}>
                  <SelectTrigger className='w-40'>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='all'>全部分类</SelectItem>
                    <SelectItem value='real_regular'>现实常规涂装</SelectItem>
                    <SelectItem value='real_special'>现实特殊涂装</SelectItem>
                    <SelectItem value='fictional'>虚构涂装</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              <div className='min-h-0 flex-1 overflow-auto rounded-lg border'>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>封面</TableHead>
                      <TableHead>标题与分类</TableHead>
                      <TableHead>建档作者</TableHead>
                      <TableHead className='text-right'>件数 / 版本 / 下载</TableHead>
                      <TableHead>更新时间</TableHead>
                      <TableHead className='text-right'>操作</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {(packsQuery.data?.items ?? []).length === 0 ? (
                      <TableRow>
                        <TableCell colSpan={6} className='text-muted-foreground h-32 text-center text-sm'>
                          暂无符合条件的在架涂装
                        </TableCell>
                      </TableRow>
                    ) : (
                      (packsQuery.data?.items ?? []).map((p) => (
                        <TableRow key={p.id}>
                          <TableCell>
                            <img
                              src={p.cover_url}
                              alt={p.title}
                              className='size-12 rounded border object-cover'
                            />
                          </TableCell>
                          <TableCell>
                            <div className='font-medium'>{p.title}</div>
                            <div className='mt-0.5 flex flex-wrap gap-1'>
                              <Badge variant='secondary' className='text-[10px]'>
                                {categoryText[p.category] ?? p.category}
                              </Badge>
                              {p.era !== null ? (
                                <Badge variant='outline' className='text-[10px]'>
                                  {p.era === 1 ? '主动空力' : '地面效应'}
                                </Badge>
                              ) : (
                                <Badge variant='outline' className='text-[10px]'>
                                  跨代套装
                                </Badge>
                              )}
                            </div>
                          </TableCell>
                          <TableCell className='text-sm'>{p.owner_username}</TableCell>
                          <TableCell className='text-right font-mono text-xs tabular-nums'>
                            {p.item_count} 件 · v{p.bundle_version} · {p.download_count} 次下载
                          </TableCell>
                          <TableCell className='text-muted-foreground text-xs tabular-nums'>
                            {p.updated_at}
                          </TableCell>
                          <TableCell className='text-right'>
                            <div className='inline-flex items-center gap-1'>
                              <Button
                                variant='ghost'
                                size='icon'
                                title='查看子项槽位'
                                onClick={() => setDetailPackId(p.id)}
                              >
                                <Eye className='size-4' />
                              </Button>
                              <Button
                                variant='ghost'
                                size='icon'
                                className='text-destructive hover:text-destructive'
                                title='下架整套'
                                onClick={() => deletePackMutation.mutate(p.id)}
                              >
                                <Trash2 className='size-4' />
                              </Button>
                            </div>
                          </TableCell>
                        </TableRow>
                      ))
                    )}
                  </TableBody>
                </Table>
              </div>
            </TabsContent>

            <TabsContent value='submissions' className='flex min-h-0 flex-1 flex-col gap-3'>
              <div className='flex items-center gap-2'>
                <Select value={subStatus} onValueChange={(v) => v && setSubStatus(v)}>
                  <SelectTrigger className='w-44'>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='all'>全部非草稿提交</SelectItem>
                    <SelectItem value='pending'>待认领 (pending)</SelectItem>
                    <SelectItem value='claimed'>审核中 (claimed)</SelectItem>
                    <SelectItem value='publishing'>审核通过，正在缓存</SelectItem>
                    <SelectItem value='approved'>已上架 (approved)</SelectItem>
                    <SelectItem value='rejected_editable'>打回待改</SelectItem>
                    <SelectItem value='deleted_violation'>违规已删除</SelectItem>
                    <SelectItem value='withdrawn'>已撤回</SelectItem>
                    <SelectItem value='draft_expired'>草稿已失效</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              <div className='min-h-0 flex-1 overflow-auto rounded-lg border'>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>提交人</TableHead>
                      <TableHead>标题与动作</TableHead>
                      <TableHead>状态与审核员</TableHead>
                      <TableHead>理由 / 处罚</TableHead>
                      <TableHead>更新时间</TableHead>
                      <TableHead className='text-right'>操作</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {(submissionsQuery.data?.items ?? []).length === 0 ? (
                      <TableRow>
                        <TableCell colSpan={6} className='text-muted-foreground h-32 text-center text-sm'>
                          当前筛选下暂无审核记录
                        </TableCell>
                      </TableRow>
                    ) : (
                      (submissionsQuery.data?.items ?? []).map((s) => (
                        <TableRow key={s.id}>
                          <TableCell className='font-medium'>{s.submitter_username}</TableCell>
                          <TableCell>
                            <div className='font-medium'>{s.meta?.title || '未命名'}</div>
                            <div className='text-muted-foreground text-xs'>
                              {s.action_type} · {s.item_count} 件
                            </div>
                            {s.meta?.review_note ? (
                              <div className='mt-0.5 text-xs text-amber-700 dark:text-amber-400'>
                                审核备注：{s.meta.review_note}
                              </div>
                            ) : null}
                          </TableCell>
                          <TableCell>
                            <Badge variant={s.status === 'deleted_violation' ? 'destructive' : 'secondary'}>
                              {subStatusText[s.status] ?? s.status}
                            </Badge>
                            {s.claimed_username ? (
                              <div className='text-muted-foreground mt-0.5 text-[11px]'>
                                认领：{s.claimed_username}
                              </div>
                            ) : null}
                            {s.reviewed_username ? (
                              <div className='text-muted-foreground mt-0.5 text-[11px]'>
                                终审：{s.reviewed_username}
                              </div>
                            ) : null}
                          </TableCell>
                          <TableCell className='max-w-60 text-xs'>
                            {s.review_reason || '—'}
                            {s.penalty_kind !== 'none' ? (
                              <div className='text-destructive font-medium'>
                                处罚：{s.penalty_kind} {s.penalty_days > 0 ? `(${s.penalty_days}天)` : ''}
                              </div>
                            ) : null}
                          </TableCell>
                          <TableCell className='text-muted-foreground text-xs tabular-nums'>
                            {s.updated_at}
                          </TableCell>
                          <TableCell className='text-right'>
                            <div className='inline-flex items-center gap-1'>
                              <Button
                                variant='ghost'
                                size='icon'
                                title='查看待审预览图'
                                onClick={() => setInspectSub(s)}
                              >
                                <Eye className='size-4' />
                              </Button>
                              {s.status === 'pending' || s.status === 'claimed' || s.status === 'rejected_editable' ? (
                                <>
                                  <Button
                                    variant='ghost'
                                    size='icon'
                                    title='通过上架'
                                    onClick={() => {
                                      setDecideTarget({ sub: s, decision: 'approve' })
                                      setDecideReason('管理员直接通过上架')
                                    }}
                                  >
                                    <Check className='size-4 text-emerald-600' />
                                  </Button>
                                  <Button
                                    variant='ghost'
                                    size='icon'
                                    title='打回编辑'
                                    onClick={() => {
                                      setDecideTarget({ sub: s, decision: 'reject_editable' })
                                      setDecideReason('')
                                    }}
                                  >
                                    <X className='size-4 text-amber-600' />
                                  </Button>
                                  <Button
                                    variant='ghost'
                                    size='icon'
                                    title='违规删除并处罚'
                                    onClick={() => {
                                      setDecideTarget({ sub: s, decision: 'delete_violation' })
                                      setPenaltyKind('cooldown')
                                      setPenaltyDays('3')
                                      setDecideReason('')
                                    }}
                                  >
                                    <ShieldAlert className='text-destructive size-4' />
                                  </Button>
                                </>
                              ) : null}
                            </div>
                          </TableCell>
                        </TableRow>
                      ))
                    )}
                  </TableBody>
                </Table>
              </div>
            </TabsContent>

            <TabsContent value='feedbacks' className='flex min-h-0 flex-1 flex-col gap-3'>
              <div className='flex items-center gap-2'>
                <Select value={fbStatus} onValueChange={(v) => v && setFbStatus(v)}>
                  <SelectTrigger className='w-44'>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='all'>全部反馈</SelectItem>
                    <SelectItem value='pending'>待处理 (pending)</SelectItem>
                    <SelectItem value='forwarded_to_author'>已反馈给作者</SelectItem>
                    <SelectItem value='author_resolved'>作者已核实处理</SelectItem>
                    <SelectItem value='author_rejected'>作者不予受理</SelectItem>
                    <SelectItem value='resolved'>核实并已处理</SelectItem>
                    <SelectItem value='rejected'>不予受理</SelectItem>
                    <SelectItem value='invalid_punished'>已处罚反馈人</SelectItem>
                    <SelectItem value='author_punished'>已处罚作者</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              <div className='min-h-0 flex-1 overflow-auto rounded-lg border'>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>反馈人</TableHead>
                      <TableHead>目标涂装</TableHead>
                      <TableHead>问题描述</TableHead>
                      <TableHead>状态与处理结果</TableHead>
                      <TableHead>提交时间</TableHead>
                      <TableHead className='text-right'>操作</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {(feedbacksQuery.data?.items ?? []).length === 0 ? (
                      <TableRow>
                        <TableCell colSpan={6} className='text-muted-foreground h-32 text-center text-sm'>
                          当前筛选下暂无问题反馈
                        </TableCell>
                      </TableRow>
                    ) : (
                      (feedbacksQuery.data?.items ?? []).map((f) => (
                        <TableRow key={f.id}>
                          <TableCell className='font-medium'>{f.reporter_username}</TableCell>
                          <TableCell>
                            <div className='font-medium'>{f.pack_title || '已下架涂装'}</div>
                            {f.pack_id ? (
                              <Button
                                variant='link'
                                size='sm'
                                className='h-auto p-0 text-xs'
                                onClick={() => setDetailPackId(f.pack_id)}
                              >
                                查看涂装槽位
                              </Button>
                            ) : null}
                          </TableCell>
                          <TableCell className='max-w-72 text-xs whitespace-pre-wrap'>{f.content}</TableCell>
                          <TableCell className='max-w-60 text-xs'>
                            <Badge variant={f.status === 'invalid_punished' || f.status === 'author_punished' ? 'destructive' : f.status === 'resolved' || f.status === 'author_resolved' ? 'secondary' : 'outline'}>
                              {fbStatusText[f.status] ?? f.status}
                            </Badge>
                            {f.handle_note ? <div className='mt-1'>{f.handle_note}</div> : null}
                            {f.author_reply ? <div className='mt-1 text-blue-700 dark:text-blue-400'>作者答复：{f.author_reply}</div> : null}
                            {f.handled_username ? <div className='text-muted-foreground text-[11px]'>处理：{f.handled_username}</div> : null}
                            {f.penalty_kind !== 'none' ? (
                              <div className='text-destructive font-medium'>
                                处罚：{penaltyKindText[f.penalty_kind] ?? f.penalty_kind} {f.penalty_days > 0 ? `(${f.penalty_days}天)` : ''}
                              </div>
                            ) : null}
                          </TableCell>
                          <TableCell className='text-muted-foreground text-xs tabular-nums'>{f.created_at}</TableCell>
                          <TableCell className='text-right'>
                            {f.status === 'pending' ? (
                              <div className='inline-flex items-center gap-1'>
                                {f.pack_is_original ? (
                                  <Button
                                    variant='ghost'
                                    size='icon'
                                    title='反馈给作者'
                                    onClick={() => {
                                      setFbHandleTarget({ fb: f, status: 'forwarded_to_author' })
                                      setFbHandleNote('')
                                    }}
                                  >
                                    <Send className='size-4 text-blue-600' />
                                  </Button>
                                ) : (
                                  <Button
                                    variant='ghost'
                                    size='icon'
                                    title='核实并已处理'
                                    onClick={() => {
                                      setFbHandleTarget({ fb: f, status: 'resolved' })
                                      setFbHandleNote('')
                                    }}
                                  >
                                    <Check className='size-4 text-emerald-600' />
                                  </Button>
                                )}
                                <Button
                                  variant='ghost'
                                  size='icon'
                                  title='不予受理'
                                  onClick={() => {
                                    setFbHandleTarget({ fb: f, status: 'rejected' })
                                    setFbHandleNote('')
                                  }}
                                >
                                  <Ban className='size-4 text-amber-600' />
                                </Button>
                                {f.pack_is_original ? (
                                  <Button
                                    variant='ghost'
                                    size='icon'
                                    title='处罚作者'
                                    onClick={() => {
                                      setFbHandleTarget({ fb: f, status: 'author_punished' })
                                      setFbPenaltyKind('cooldown')
                                      setFbPenaltyDays('3')
                                      setFbDeletePack(true)
                                      setFbHandleNote('')
                                    }}
                                  >
                                    <Trash2 className='text-destructive size-4' />
                                  </Button>
                                ) : null}
                                <Button
                                  variant='ghost'
                                  size='icon'
                                  title='处罚反馈人'
                                  onClick={() => {
                                    setFbHandleTarget({ fb: f, status: 'invalid_punished' })
                                    setFbPenaltyKind('feedback_cooldown')
                                    setFbPenaltyDays('3')
                                    setFbHandleNote('')
                                  }}
                                >
                                  <ShieldAlert className='text-destructive size-4' />
                                </Button>
                              </div>
                            ) : (
                              <span className='text-muted-foreground text-xs'>已完结</span>
                            )}
                          </TableCell>
                        </TableRow>
                      ))
                    )}
                  </TableBody>
                </Table>
              </div>
            </TabsContent>

            <TabsContent value='catalog' className='flex min-h-0 flex-1 flex-col gap-3'>
              <div className='flex justify-end'>
                <Button size='sm' onClick={() => setCatalogOpen(true)}>
                  <Plus className='mr-1.5 size-4' />
                  新增赛季分站
                </Button>
              </div>
              <div className='min-h-0 flex-1 overflow-auto rounded-lg border'>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead className='w-24'>年份</TableHead>
                      <TableHead className='w-24'>场序</TableHead>
                      <TableHead>唯一官方名称</TableHead>
                      <TableHead>Slug</TableHead>
                      <TableHead className='text-right'>操作</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {(catalogQuery.data?.items ?? []).map((g) => (
                      <TableRow key={g.id}>
                        <TableCell className='font-mono text-xs'>{g.season_year}</TableCell>
                        <TableCell className='font-mono text-xs'>
                          {g.round_order === 0 ? '季前' : `R${g.round_order}`}
                        </TableCell>
                        <TableCell className='font-medium'>{g.gp_name}</TableCell>
                        <TableCell className='text-muted-foreground font-mono text-xs'>{g.gp_slug}</TableCell>
                        <TableCell className='text-right'>
                          <Button
                            variant='ghost'
                            size='icon'
                            className='text-destructive hover:text-destructive'
                            onClick={() => deleteCatalogMutation.mutate(g.id)}
                          >
                            <Trash2 className='size-4' />
                          </Button>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            </TabsContent>
          </Tabs>
        </SectionPageLayout.Content>
      </SectionPageLayout>

      <Dialog
        open={!!detailPackId}
        onOpenChange={(open) => !open && setDetailPackId(null)}
        title={packDetailQuery.data?.pack.title ?? '涂装子项明细'}
        description='点击单件右侧删除按钮可单独移除错误槽位（移除最后一件时自动删除主套装）。'
      >
        <div className='grid max-h-[60vh] grid-cols-1 gap-2 overflow-auto py-2 sm:grid-cols-2'>
          {(packDetailQuery.data?.items ?? []).map((it) => (
            <div key={it.id} className='flex items-center gap-3 rounded-lg border p-2.5'>
              <img src={it.preview_url} alt={it.canonical_name} className='size-14 rounded border object-cover' />
              <div className='min-w-0 flex-1 text-xs'>
                <div className='truncate font-medium'>
                  {it.team_name} · {it.slot_label}
                </div>
                <div className='text-muted-foreground'>
                  {it.era_name} · v{it.item_version} · {it.author_username}
                </div>
                <div className='text-muted-foreground truncate font-mono text-[10px]'>
                  {it.canonical_name}
                </div>
              </div>
              <Button
                variant='ghost'
                size='icon'
                className='text-destructive hover:text-destructive shrink-0'
                onClick={() =>
                  detailPackId && deleteItemMutation.mutate({ packId: detailPackId, itemId: it.id })
                }
              >
                <Trash2 className='size-4' />
              </Button>
            </div>
          ))}
        </div>
      </Dialog>

      <Dialog
        open={!!inspectSub}
        onOpenChange={(open) => !open && setInspectSub(null)}
        title={`待审预览 · ${inspectSub?.meta?.title ?? ''}`}
        description={`提交人：${inspectSub?.submitter_username ?? ''} · ${inspectSub?.item_count ?? 0} 件（256×256 安全预览）`}
      >
        {inspectSub?.is_original || inspectSub?.meta?.description || inspectSub?.meta?.review_note ? (
          <div className='bg-muted/50 space-y-1 rounded-md border p-2.5 text-xs'>
            {inspectSub?.is_original ? (
              <div>
                <Badge variant='secondary' className='border-emerald-600/30 bg-emerald-600/15 text-emerald-700 dark:text-emerald-400'>
                  原创虚构涂装
                </Badge>
              </div>
            ) : null}
            {inspectSub.meta.description ? (
              <div>
                <span className='font-medium'>作品简介：</span>
                {inspectSub.meta.description}
              </div>
            ) : null}
            {inspectSub.meta.review_note ? (
              <div className='text-amber-700 dark:text-amber-400'>
                <span className='font-medium'>审核备注：</span>
                {inspectSub.meta.review_note}
              </div>
            ) : null}
          </div>
        ) : null}
        {(inspectSub?.proofs ?? []).length > 0 ? (
          <div className='space-y-1.5 pt-2'>
            <div className='text-xs font-medium'>原创作品证明（点击查看大图）</div>
            <div className='flex flex-wrap gap-2'>
              {(inspectSub?.proofs ?? []).map((pr) => (
                <AuthBlobImg
                  key={pr.id}
                  src={pr.thumb_url}
                  alt='原创证明'
                  onClick={() => setInspectProofUrl(pr.full_url)}
                  className='size-20 rounded border object-cover'
                />
              ))}
            </div>
          </div>
        ) : null}
        <div className='grid max-h-[60vh] grid-cols-2 gap-3 overflow-auto py-2 sm:grid-cols-3'>
          {(inspectSub?.slots ?? []).map((sl) => (
            <div key={sl.slot_key} className='flex flex-col items-center gap-1.5 rounded-lg border p-2 text-center'>
              <AuthBlobImg src={sl.preview_url} alt={sl.slot_label} />
              <div className='text-xs font-medium'>{sl.team_name}</div>
              <div className='text-muted-foreground text-[11px]'>{sl.slot_label}</div>
            </div>
          ))}
        </div>
      </Dialog>

      <Dialog
        open={!!inspectProofUrl}
        onOpenChange={(open) => !open && setInspectProofUrl(null)}
        title='原创作品证明大图'
      >
        {inspectProofUrl ? (
          <div className='flex max-h-[75vh] items-center justify-center overflow-auto py-2'>
            <AuthBlobImg
              src={inspectProofUrl}
              alt='原创作品证明大图'
              className='max-h-[70vh] w-auto max-w-full rounded border object-contain'
            />
          </div>
        ) : null}
      </Dialog>

      <Dialog
        open={!!decideTarget}
        onOpenChange={(open) => !open && setDecideTarget(null)}
        title={
          decideTarget?.decision === 'approve'
            ? '确认直接通过上架'
            : decideTarget?.decision === 'reject_editable'
              ? '打回编辑'
              : '违规删除并处罚'
        }
        description={decideTarget?.sub.meta?.title ?? ''}
        footer={
          <>
            <Button variant='outline' onClick={() => setDecideTarget(null)}>
              取消
            </Button>
            <Button
              variant={decideTarget?.decision === 'delete_violation' ? 'destructive' : 'default'}
              disabled={decideMutation.isPending || (decideTarget?.decision !== 'approve' && !decideReason.trim())}
              onClick={() => decideMutation.mutate()}
            >
              确认提交
            </Button>
          </>
        }
      >
        <div className='space-y-3 py-2'>
          {decideTarget?.decision === 'delete_violation' ? (
            <>
              <div className='space-y-1.5'>
                <Label>处罚档位</Label>
                <Select value={penaltyKind} onValueChange={(v) => v && setPenaltyKind(v)}>
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='none'>仅删除不处罚</SelectItem>
                    <SelectItem value='cooldown'>涂装权限冷却</SelectItem>
                    <SelectItem value='livery_ban'>永久封禁涂装权限</SelectItem>
                    <SelectItem value='paddock_ban'>全站封号</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              {penaltyKind === 'cooldown' ? (
                <div className='space-y-1.5'>
                  <Label>冷却天数</Label>
                  <Select value={penaltyDays} onValueChange={(v) => v && setPenaltyDays(v)}>
                    <SelectTrigger>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value='3'>3 天</SelectItem>
                      <SelectItem value='7'>7 天</SelectItem>
                      <SelectItem value='15'>15 天</SelectItem>
                      <SelectItem value='30'>30 天</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
              ) : null}
            </>
          ) : null}
          <div className='space-y-1.5'>
            <Label>裁决理由{decideTarget?.decision === 'approve' ? '（可选）' : '（必填）'}</Label>
            <Input
              value={decideReason}
              onChange={(e) => setDecideReason(e.target.value)}
              placeholder='请输入清晰明确的反馈原因'
            />
          </div>
        </div>
      </Dialog>

      <Dialog
        open={!!fbHandleTarget}
        onOpenChange={(open) => !open && setFbHandleTarget(null)}
        title={
          fbHandleTarget?.status === 'resolved'
            ? '核实并已处理'
            : fbHandleTarget?.status === 'forwarded_to_author'
              ? '反馈给原创作者'
              : fbHandleTarget?.status === 'rejected'
                ? '不予受理反馈'
                : fbHandleTarget?.status === 'author_punished'
                  ? '处罚原创作者'
                  : '处罚反馈人'
        }
        footer={
          <>
            <Button variant='outline' onClick={() => setFbHandleTarget(null)}>
              取消
            </Button>
            <Button
              variant={fbHandleTarget?.status === 'invalid_punished' || fbHandleTarget?.status === 'author_punished' ? 'destructive' : 'default'}
              disabled={handleFeedbackMutation.isPending || (fbHandleTarget?.status !== 'resolved' && !fbHandleNote.trim())}
              onClick={() => handleFeedbackMutation.mutate()}
            >
              确认提交
            </Button>
          </>
        }
      >
        <div className='space-y-3 py-2'>
          {fbHandleTarget?.status === 'invalid_punished' || fbHandleTarget?.status === 'author_punished' ? (
            <>
              <div className='space-y-1.5'>
                <Label>处罚方式</Label>
                <Select value={fbPenaltyKind} onValueChange={(v) => v && setFbPenaltyKind(v)}>
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {fbHandleTarget?.status === 'author_punished' ? (
                      <>
                        <SelectItem value='none'>不施加额外账号处罚</SelectItem>
                        <SelectItem value='cooldown'>涂装上传冷却</SelectItem>
                        <SelectItem value='livery_ban'>永久封禁涂装功能</SelectItem>
                        <SelectItem value='paddock_ban'>全站封号</SelectItem>
                      </>
                    ) : (
                      <>
                        <SelectItem value='feedback_cooldown'>反馈冷却期</SelectItem>
                        <SelectItem value='feedback_ban'>永久封禁反馈功能</SelectItem>
                      </>
                    )}
                  </SelectContent>
                </Select>
              </div>
              {fbPenaltyKind === 'feedback_cooldown' || fbPenaltyKind === 'cooldown' ? (
                <div className='space-y-1.5'>
                  <Label>冷却天数</Label>
                  <Select value={fbPenaltyDays} onValueChange={(v) => v && setFbPenaltyDays(v)}>
                    <SelectTrigger>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value='3'>3 天</SelectItem>
                      <SelectItem value='7'>7 天</SelectItem>
                      <SelectItem value='15'>15 天</SelectItem>
                      <SelectItem value='30'>30 天</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
              ) : null}
              {fbHandleTarget?.status === 'author_punished' ? (
                <label className='flex cursor-pointer items-center gap-2 text-sm'>
                  <input
                    type='checkbox'
                    checked={fbDeletePack}
                    onChange={(e) => setFbDeletePack(e.target.checked)}
                    className='size-4 accent-red-600'
                  />
                  同时下架该涂装
                </label>
              ) : null}
            </>
          ) : null}
          <div className='space-y-1.5'>
            <Label>
              {fbHandleTarget?.status === 'resolved'
                ? '处理说明（可选）'
                : fbHandleTarget?.status === 'forwarded_to_author'
                  ? '给作者的说明（必填）'
                  : fbHandleTarget?.status === 'rejected'
                    ? '不予受理原因（必填）'
                    : fbHandleTarget?.status === 'author_punished'
                      ? '处罚作者原因（必填）'
                      : '处罚原因（必填）'}
            </Label>
            <Input
              value={fbHandleNote}
              onChange={(e) => setFbHandleNote(e.target.value)}
              placeholder='请输入清晰明确的处理答复或原因'
            />
          </div>
        </div>
      </Dialog>

      <Dialog
        open={catalogOpen}
        onOpenChange={setCatalogOpen}
        title='新增官方大奖赛赛历'
        description='仅填写官方大奖赛唯一标准名称（严禁带括号别名），保存后客户端打开上传页自动拉取生效。'
        footer={
          <>
            <Button variant='outline' onClick={() => setCatalogOpen(false)}>
              取消
            </Button>
            <Button
              disabled={addCatalogMutation.isPending || !gpSlug.trim() || !gpName.trim()}
              onClick={() => addCatalogMutation.mutate()}
            >
              保存
            </Button>
          </>
        }
      >
        <div className='space-y-3 py-2'>
          <div className='grid grid-cols-2 gap-3'>
            <div className='space-y-1.5'>
              <Label>年份</Label>
              <Input value={gpYear} onChange={(e) => setGpYear(e.target.value)} />
            </div>
            <div className='space-y-1.5'>
              <Label>分站序（0=季前）</Label>
              <Input value={gpRound} onChange={(e) => setGpRound(e.target.value)} />
            </div>
          </div>
          <div className='space-y-1.5'>
            <Label>Slug（英文小写下划线）</Label>
            <Input value={gpSlug} onChange={(e) => setGpSlug(e.target.value)} placeholder='例如 south_africa' />
          </div>
          <div className='space-y-1.5'>
            <Label>官方大奖赛唯一标准名称</Label>
            <Input value={gpName} onChange={(e) => setGpName(e.target.value)} placeholder='例如 南非大奖赛' />
          </div>
        </div>
      </Dialog>
    </>
  )
}
