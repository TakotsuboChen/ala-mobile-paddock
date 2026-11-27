import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Eye, Pencil, Plus, RefreshCw, Search, Trash2 } from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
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
import { Switch } from '@/components/ui/switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { useDebounce } from '@/hooks/use-debounce'
import { useStatus } from '@/hooks/use-status'
import { api } from '@/lib/api'

interface CarSetup {
  front_wing_aero: number
  rear_wing_aero: number
  front_ride_height: number
  rear_ride_height: number
  brake_bias: number
  front_stiffness: number
  rear_stiffness: number
  front_rollbar: number
  rear_rollbar: number
  front_camber: number
  rear_camber: number
  front_toe: number
  rear_toe: number
}

interface AdminLapRow {
  id: string
  user_id: string
  reg_seq: number
  username: string
  gp_index: number
  track_name: string
  version_code: number
  version_name: string
  lap_ms: number
  lap_display: string
  is_best: boolean
  hidden: boolean
  pedal_mode: string | null
  tc_mode: string | null
  tc_strength: string | null
  abs_mode: string | null
  abs_strength: string | null
  pedal_label: string
  tc_label: string
  abs_label: string
  zero_assist: boolean
  car_id: number | null
  car_era: number | null
  setup: CarSetup | null
  created_at: string
}

function parseLapInput(raw: string): number | null {
  const s = raw.trim()
  if (/^\d+$/.test(s)) {
    const ms = Number(s)
    return ms > 0 ? ms : null
  }
  const m = /^(\d+):(\d{1,2})\.(\d{1,3})$/.exec(s)
  if (!m) return null
  const mins = Number(m[1])
  const secs = Number(m[2])
  const ms = Number(m[3].padEnd(3, '0'))
  if (secs >= 60) return null
  const total = mins * 60_000 + secs * 1000 + ms
  return total > 0 ? total : null
}

const PEDAL_OPTIONS = [
  { value: '__null__', label: '缺失 (null)' },
  { value: 'off', label: '原生按键 (off)' },
  { value: 'single', label: '单线性 (single)' },
  { value: 'dual', label: '双踏板 (dual)' },
  { value: 'invalid', label: '无效 (invalid)' },
]

const MODE_OPTIONS = [
  { value: '__null__', label: '缺失 (null)' },
  { value: 'default', label: '游戏默认 (default -> 最高)' },
  { value: 'custom', label: '自定义 (custom)' },
  { value: 'invalid', label: '无效 (invalid)' },
]

const STRENGTH_OPTIONS = [
  { value: '__null__', label: '缺失 (null)' },
  { value: 'off', label: '关 (off)' },
  { value: 'weak', label: '低 (weak)' },
  { value: 'medium', label: '中 (medium)' },
  { value: 'strong', label: '高 (strong)' },
  { value: 'stock', label: '最高 (stock)' },
  { value: 'invalid', label: '无效 (invalid)' },
]

export function LapsPage() {
  const queryClient = useQueryClient()
  const { status } = useStatus()
  const tracks = status?.tracks ?? []
  const versions = status?.versions ?? []

  const [searchInput, setSearchInput] = useState('')
  const debouncedQuery = useDebounce(searchInput, 300)
  const [gpIndex, setGpIndex] = useState<string>('all')
  const [version, setVersion] = useState<string>('all')
  const [bestOnly, setBestOnly] = useState(false)
  const [missingOnly, setMissingOnly] = useState(false)
  const [page, setPage] = useState(0)
  const pageSize = 50

  const [inspectRow, setInspectRow] = useState<AdminLapRow | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<AdminLapRow | null>(null)

  const [editTarget, setEditTarget] = useState<AdminLapRow | null>(null)
  const [editLapStr, setEditLapStr] = useState('')
  const [editPedal, setEditPedal] = useState('__null__')
  const [editTcMode, setEditTcMode] = useState('__null__')
  const [editTcStr, setEditTcStr] = useState('__null__')
  const [editAbsMode, setEditAbsMode] = useState('__null__')
  const [editAbsStr, setEditAbsStr] = useState('__null__')

  const [addOpen, setAddOpen] = useState(false)
  const [addUserSearch, setAddUserSearch] = useState('')
  const [addUserID, setAddUserID] = useState('')
  const [addGP, setAddGP] = useState('0')
  const [addVersion, setAddVersion] = useState('200150')
  const [addLapStr, setAddLapStr] = useState('')

  const { data, isLoading, isFetching, refetch } = useQuery<{
    items: AdminLapRow[]
    total: number
  }>({
    queryKey: ['admin-laps', debouncedQuery, gpIndex, version, bestOnly, missingOnly, page],
    queryFn: async () => {
      const res = await api.get('/api/paddock/laps', {
        params: {
          q: debouncedQuery || undefined,
          gp_index: gpIndex === 'all' ? undefined : gpIndex,
          version: version === 'all' ? undefined : version,
          best: bestOnly ? '1' : undefined,
          missing_assist: missingOnly ? '1' : undefined,
          limit: pageSize,
          offset: page * pageSize,
        },
      })
      return res.data?.data as { items: AdminLapRow[]; total: number }
    },
  })

  const { data: userCandidates } = useQuery<{
    items: { id: string; username: string; reg_seq: number }[]
  }>({
    queryKey: ['admin-users-picker', addUserSearch],
    enabled: addOpen,
    queryFn: async () => {
      const res = await api.get('/api/paddock/users', {
        params: { q: addUserSearch || undefined, limit: 30, offset: 0 },
      })
      return res.data?.data
    },
  })

  const createMutation = useMutation({
    mutationFn: async () => {
      const ms = parseLapInput(addLapStr)
      if (!ms) throw new Error('圈速格式无效，请输入如 1:12.345 或 72345')
      await api.post('/api/paddock/laps', {
        user_id: addUserID,
        gp_index: Number(addGP),
        version_code: Number(addVersion),
        lap_ms: ms,
      })
    },
    onSuccess: () => {
      toast.success('补录成功并已完成榜单重算')
      setAddOpen(false)
      setAddLapStr('')
      void queryClient.invalidateQueries({ queryKey: ['admin-laps'] })
    },
  })

  const updateMutation = useMutation({
    mutationFn: async () => {
      const ms = parseLapInput(editLapStr)
      if (!ms) throw new Error('圈速格式无效（示例：1:05.432 或 65432）')
      const norm = (v: string) => (v === '__null__' ? '' : v)
      await api.put(`/api/paddock/laps/${editTarget?.id}`, {
        lap_ms: ms,
        pedal_mode: norm(editPedal),
        tc_mode: norm(editTcMode),
        tc_strength: norm(editTcStr),
        abs_mode: norm(editAbsMode),
        abs_strength: norm(editAbsStr),
      })
    },
    onSuccess: () => {
      toast.success('成绩已更新并重算榜单')
      setEditTarget(null)
      void queryClient.invalidateQueries({ queryKey: ['admin-laps'] })
    },
  })

  const deleteMutation = useMutation({
    mutationFn: async (id: string) => {
      await api.delete(`/api/paddock/laps/${id}`)
    },
    onSuccess: () => {
      toast.success('成绩已删除并触发重算')
      setDeleteTarget(null)
      void queryClient.invalidateQueries({ queryKey: ['admin-laps'] })
    },
  })

  const openEdit = (row: AdminLapRow) => {
    setEditTarget(row)
    setEditLapStr(row.lap_display)
    setEditPedal(row.pedal_mode || '__null__')
    setEditTcMode(row.tc_mode || '__null__')
    setEditTcStr(row.tc_strength || '__null__')
    setEditAbsMode(row.abs_mode || '__null__')
    setEditAbsStr(row.abs_strength || '__null__')
  }

  const total = data?.total ?? 0
  const totalPages = Math.max(1, Math.ceil(total / pageSize))

  return (
    <>
      <SectionPageLayout fixedContent>
        <SectionPageLayout.Title>成绩管理</SectionPageLayout.Title>
        <SectionPageLayout.Description>
          按车手、赛道、游戏版本与最佳状态多维筛选，支持编辑辅助状态、查看 13 项调教与补录删除。
        </SectionPageLayout.Description>
        <SectionPageLayout.Actions>
          <div className='flex items-center gap-2'>
            <Button size='sm' onClick={() => setAddOpen(true)}>
              <Plus className='mr-1.5 size-3.5' />
              补录成绩
            </Button>
            <Button variant='outline' size='sm' onClick={() => void refetch()} disabled={isFetching}>
              <RefreshCw className={`mr-1.5 size-3.5 ${isFetching ? 'animate-spin' : ''}`} />
              刷新
            </Button>
          </div>
        </SectionPageLayout.Actions>
        <SectionPageLayout.Content>
          <div className='flex h-full flex-col gap-4'>
            <div className='flex flex-wrap items-center gap-3'>
              <div className='relative w-full max-w-xs'>
                <Search className='text-muted-foreground absolute top-2.5 left-3 size-4' />
                <Input
                  value={searchInput}
                  onChange={(e) => {
                    setSearchInput(e.target.value)
                    setPage(0)
                  }}
                  placeholder='搜索车手名或 ID...'
                  className='pl-9'
                />
              </div>

              <Select
                value={gpIndex}
                onValueChange={(v) => {
                  setGpIndex(v || 'all')
                  setPage(0)
                }}
              >
                <SelectTrigger className='w-48'>
                  <SelectValue placeholder='全部赛道' />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='all'>全部赛道</SelectItem>
                  {tracks.map((name, idx) => (
                    <SelectItem key={name} value={String(idx)}>
                      {name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>

              <Select
                value={version}
                onValueChange={(v) => {
                  setVersion(v || 'all')
                  setPage(0)
                }}
              >
                <SelectTrigger className='w-36'>
                  <SelectValue placeholder='全部版本' />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='all'>全部版本</SelectItem>
                  {versions.map((ver) => (
                    <SelectItem key={ver.code} value={String(ver.code)}>
                      {ver.name} ({ver.code})
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>

              <div className='flex items-center gap-2 rounded-md border px-3 py-1.5 text-sm'>
                <Switch
                  checked={bestOnly}
                  onCheckedChange={(v) => {
                    setBestOnly(v)
                    setPage(0)
                  }}
                />
                <span>仅看个人最佳</span>
              </div>

              <div className='flex items-center gap-2 rounded-md border px-3 py-1.5 text-sm'>
                <Switch
                  checked={missingOnly}
                  onCheckedChange={(v) => {
                    setMissingOnly(v)
                    setPage(0)
                  }}
                />
                <span>仅看缺失辅助</span>
              </div>

              <span className='text-muted-foreground ms-auto text-sm'>
                共 {total} 条记录
              </span>
            </div>

            <div className='min-h-0 flex-1 overflow-auto rounded-lg border'>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>车手</TableHead>
                    <TableHead>赛道</TableHead>
                    <TableHead>版本</TableHead>
                    <TableHead className='text-right'>圈速</TableHead>
                    <TableHead>辅助状态</TableHead>
                    <TableHead>时间</TableHead>
                    <TableHead className='text-right'>操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {isLoading ? (
                    <TableRow>
                      <TableCell colSpan={7} className='h-32 text-center text-sm'>
                        加载成绩列表...
                      </TableCell>
                    </TableRow>
                  ) : (data?.items ?? []).length === 0 ? (
                    <TableRow>
                      <TableCell colSpan={7} className='text-muted-foreground h-32 text-center text-sm'>
                        没有符合筛选条件的成绩
                      </TableCell>
                    </TableRow>
                  ) : (
                    (data?.items ?? []).map((row) => (
                      <TableRow key={row.id}>
                        <TableCell>
                          <div className='font-medium'>{row.username}</div>
                          <div className='text-muted-foreground font-mono text-xs'>
                            #{row.reg_seq}
                          </div>
                        </TableCell>
                        <TableCell>{row.track_name}</TableCell>
                        <TableCell className='text-xs'>
                          {row.version_name || row.version_code}
                        </TableCell>
                        <TableCell className='text-right font-mono font-semibold tabular-nums'>
                          <div className='inline-flex items-center gap-1.5'>
                            {row.zero_assist ? (
                              <span className='text-amber-600 dark:text-amber-400'>
                                {row.lap_display}
                              </span>
                            ) : (
                              <span>{row.lap_display}</span>
                            )}
                            {row.hidden ? (
                              <Badge variant='destructive' className='text-[10px]'>
                                屏蔽
                              </Badge>
                            ) : row.is_best ? (
                              <Badge variant='default' className='text-[10px]'>
                                最佳
                              </Badge>
                            ) : null}
                          </div>
                        </TableCell>
                        <TableCell>
                          <div className='flex flex-wrap gap-1 text-xs'>
                            <Badge variant='outline'>踏板: {row.pedal_label}</Badge>
                            <Badge variant='outline'>TC: {row.tc_label}</Badge>
                            <Badge variant='outline'>ABS: {row.abs_label}</Badge>
                          </div>
                        </TableCell>
                        <TableCell className='text-muted-foreground text-xs tabular-nums'>
                          {row.created_at}
                        </TableCell>
                        <TableCell className='text-right'>
                          <div className='inline-flex items-center gap-1'>
                            <Button
                              variant='ghost'
                              size='icon'
                              title='调教详情'
                              onClick={() => setInspectRow(row)}
                            >
                              <Eye className='size-4' />
                            </Button>
                            <Button
                              variant='ghost'
                              size='icon'
                              title='编辑成绩与辅助'
                              onClick={() => openEdit(row)}
                            >
                              <Pencil className='size-4' />
                            </Button>
                            <Button
                              variant='ghost'
                              size='icon'
                              className='text-destructive hover:text-destructive'
                              title='删除成绩'
                              onClick={() => setDeleteTarget(row)}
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

            <div className='flex items-center justify-between text-sm'>
              <span className='text-muted-foreground'>
                第 {page + 1} / {totalPages} 页
              </span>
              <div className='flex items-center gap-2'>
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
          </div>
        </SectionPageLayout.Content>
      </SectionPageLayout>

      <Dialog
        open={!!inspectRow}
        onOpenChange={(o) => !o && setInspectRow(null)}
        title={`圈速详情 · ${inspectRow?.username}`}
        description={`${inspectRow?.track_name} · ${inspectRow?.lap_display} (${inspectRow?.lap_ms} ms)`}
      >
        {inspectRow ? (
          <div className='space-y-4 text-sm'>
            <div className='grid grid-cols-2 gap-2 rounded-lg border p-3'>
              <div>
                <span className='text-muted-foreground'>车型 ID：</span>
                {inspectRow.car_id !== null ? inspectRow.car_id : '缺失'}
              </div>
              <div>
                <span className='text-muted-foreground'>规则时代：</span>
                {inspectRow.car_era !== null
                  ? inspectRow.car_era === 1
                    ? '主动空力 (1)'
                    : '地效规则 (0)'
                  : '缺失'}
              </div>
            </div>
            {inspectRow.setup ? (
              <div className='grid grid-cols-2 gap-2 rounded-lg border p-3 font-mono text-xs'>
                <div>前翼下压力: {inspectRow.setup.front_wing_aero.toFixed(2)}</div>
                <div>后翼下压力: {inspectRow.setup.rear_wing_aero.toFixed(2)}</div>
                <div>前底盘高度: {inspectRow.setup.front_ride_height.toFixed(2)}</div>
                <div>后底盘高度: {inspectRow.setup.rear_ride_height.toFixed(2)}</div>
                <div>前刹车平衡: {inspectRow.setup.brake_bias.toFixed(2)}%</div>
                <div>后刹车平衡: {(100 - inspectRow.setup.brake_bias).toFixed(2)}%</div>
                <div>前悬架刚度: {inspectRow.setup.front_stiffness.toFixed(2)}</div>
                <div>后悬架刚度: {inspectRow.setup.rear_stiffness.toFixed(2)}</div>
                <div>前防倾杆: {inspectRow.setup.front_rollbar.toFixed(2)}</div>
                <div>后防倾杆: {inspectRow.setup.rear_rollbar.toFixed(2)}</div>
                <div>前外倾角: {inspectRow.setup.front_camber.toFixed(3)}°</div>
                <div>后外倾角: {inspectRow.setup.rear_camber.toFixed(3)}°</div>
                <div>前束角: {inspectRow.setup.front_toe.toFixed(4)}°</div>
                <div>后束角: {inspectRow.setup.rear_toe.toFixed(4)}°</div>
              </div>
            ) : (
              <div className='text-muted-foreground rounded-lg border p-4 text-center'>
                本圈未采集完整 13 项调教数据
              </div>
            )}
          </div>
        ) : null}
      </Dialog>

      <Dialog
        open={!!editTarget}
        onOpenChange={(o) => !o && setEditTarget(null)}
        title={`编辑成绩 · ${editTarget?.username}`}
        description='补全或修正缺失的辅助配置会自动重算最佳榜并解除缺失屏蔽（如已补齐）。'
        footer={
          <>
            <Button variant='outline' onClick={() => setEditTarget(null)}>
              取消
            </Button>
            <Button disabled={updateMutation.isPending} onClick={() => updateMutation.mutate()}>
              保存并重算
            </Button>
          </>
        }
      >
        <div className='grid gap-4 py-2'>
          <div className='space-y-1.5'>
            <Label>圈速（支持 M:SS.mmm 或纯毫秒）</Label>
            <Input value={editLapStr} onChange={(e) => setEditLapStr(e.target.value)} />
          </div>
          <div className='space-y-1.5'>
            <Label>踏板模式</Label>
            <Select value={editPedal} onValueChange={(v) => setEditPedal(v ?? '__null__')}>
              <SelectTrigger><SelectValue /></SelectTrigger>
              <SelectContent>
                {PEDAL_OPTIONS.map((o) => (
                  <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className='grid grid-cols-2 gap-3'>
            <div className='space-y-1.5'>
              <Label>TC 模式</Label>
              <Select value={editTcMode} onValueChange={(v) => setEditTcMode(v ?? '__null__')}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  {MODE_OPTIONS.map((o) => (
                    <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1.5'>
              <Label>TC 强度</Label>
              <Select value={editTcStr} onValueChange={(v) => setEditTcStr(v ?? '__null__')}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  {STRENGTH_OPTIONS.map((o) => (
                    <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>
          <div className='grid grid-cols-2 gap-3'>
            <div className='space-y-1.5'>
              <Label>ABS 模式</Label>
              <Select value={editAbsMode} onValueChange={(v) => setEditAbsMode(v ?? '__null__')}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  {MODE_OPTIONS.map((o) => (
                    <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1.5'>
              <Label>ABS 强度</Label>
              <Select value={editAbsStr} onValueChange={(v) => setEditAbsStr(v ?? '__null__')}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  {STRENGTH_OPTIONS.map((o) => (
                    <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>
        </div>
      </Dialog>

      <Dialog
        open={addOpen}
        onOpenChange={setAddOpen}
        title='手动补录成绩'
        description='为指定车手补录历史圈速并重算赛道积分与纪录。'
        footer={
          <>
            <Button variant='outline' onClick={() => setAddOpen(false)}>
              取消
            </Button>
            <Button
              disabled={createMutation.isPending || !addUserID || !addLapStr.trim()}
              onClick={() => createMutation.mutate()}
            >
              确认补录
            </Button>
          </>
        }
      >
        <div className='grid gap-4 py-2'>
          <div className='space-y-1.5'>
            <Label>筛选车手</Label>
            <Input
              value={addUserSearch}
              onChange={(e) => setAddUserSearch(e.target.value)}
              placeholder='输入关键词过滤车手列表...'
            />
            <Select value={addUserID} onValueChange={(v) => setAddUserID(v ?? '')}>
              <SelectTrigger>
                <SelectValue placeholder='选择车手' />
              </SelectTrigger>
              <SelectContent>
                {(userCandidates?.items ?? []).map((u) => (
                  <SelectItem key={u.id} value={u.id}>
                    #{u.reg_seq} {u.username}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className='grid grid-cols-2 gap-3'>
            <div className='space-y-1.5'>
              <Label>赛道</Label>
              <Select value={addGP} onValueChange={(v) => setAddGP(v ?? '0')}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  {tracks.map((name, idx) => (
                    <SelectItem key={name} value={String(idx)}>{name}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1.5'>
              <Label>游戏版本</Label>
              <Select value={addVersion} onValueChange={(v) => setAddVersion(v ?? '200150')}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  {versions.map((ver) => (
                    <SelectItem key={ver.code} value={String(ver.code)}>
                      {ver.name} ({ver.code})
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>
          <div className='space-y-1.5'>
            <Label>圈速（支持 1:05.432 或 65432）</Label>
            <Input
              value={addLapStr}
              onChange={(e) => setAddLapStr(e.target.value)}
              placeholder='1:08.500'
            />
          </div>
        </div>
      </Dialog>

      <ConfirmDialog
        open={!!deleteTarget}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
        title='删除成绩'
        desc={`确认永久删除 ${deleteTarget?.username} 在 ${deleteTarget?.track_name} 的 ${deleteTarget?.lap_display} 吗？删除后将重算最佳榜和全服纪录。`}
        destructive
        isLoading={deleteMutation.isPending}
        confirmText='确认删除'
        handleConfirm={() => deleteTarget && deleteMutation.mutate(deleteTarget.id)}
      />
    </>
  )
}
