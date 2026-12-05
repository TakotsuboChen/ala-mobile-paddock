import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { KeyRound, Pencil, RefreshCw, Search, ShieldAlert, ShieldCheck, Trash2, UserCheck } from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'

import { Dialog } from '@/components/dialog'
import { SectionPageLayout } from '@/components/layout'
import { Avatar, AvatarFallback, AvatarImage } from '@/components/ui/avatar'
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
import { useDebounce } from '@/hooks/use-debounce'
import { api } from '@/lib/api'
import { getUserAvatarFallback, getUserAvatarStyle } from '@/lib/avatar'

interface DriverUserRow {
  id: string
  reg_seq: number
  username: string
  member_openid: string | null
  telegram_id: number | null
  telegram_username: string | null
  has_avatar: boolean
  avatar_url: string
  hidden_missing: boolean
  is_livery_moderator: boolean
  livery_ban_status: 'active' | 'cooldown' | 'livery_banned' | 'paddock_banned'
  livery_ban_until: string | null
  livery_banned: boolean
  paddock_banned: boolean
  livery_ban_reason: string
  feedback_ban_status: 'active' | 'feedback_cooldown' | 'feedback_banned' | 'paddock_banned'
  feedback_ban_until: string | null
  feedback_banned: boolean
  feedback_ban_reason: string
  created_at: string
  lap_count: number
  best_count: number
}

export function UsersPage() {
  const queryClient = useQueryClient()
  const [searchInput, setSearchInput] = useState('')
  const debouncedQuery = useDebounce(searchInput, 300)
  const [page, setPage] = useState(0)
  const [pageSize, setPageSize] = useState(30)

  const [renameTarget, setRenameTarget] = useState<DriverUserRow | null>(null)
  const [newUsername, setNewUsername] = useState('')

  const [resetTarget, setResetTarget] = useState<DriverUserRow | null>(null)
  const [newPassword, setNewPassword] = useState('')
  const [issuedCode, setIssuedCode] = useState('')

  const [deleteTarget, setDeleteTarget] = useState<DriverUserRow | null>(null)
  const [confirmName, setConfirmName] = useState('')

  const [modTarget, setModTarget] = useState<DriverUserRow | null>(null)
  const [modAction, setModAction] = useState('clear_livery_ban')
  const [modDays, setModDays] = useState('3')
  const [modReason, setModReason] = useState('')

  const { data, isLoading, isFetching, refetch } = useQuery<{
    items: DriverUserRow[]
    total: number
  }>({
    queryKey: ['admin-users', debouncedQuery, page, pageSize],
    queryFn: async () => {
      const res = await api.get('/api/paddock/users', {
        params: {
          q: debouncedQuery || undefined,
          limit: pageSize,
          offset: page * pageSize,
        },
      })
      return res.data?.data as { items: DriverUserRow[]; total: number }
    },
  })

  const renameMutation = useMutation({
    mutationFn: async () => {
      await api.put(`/api/paddock/users/${renameTarget?.id}/username`, {
        username: newUsername,
      })
    },
    onSuccess: () => {
      toast.success('用户名已更新')
      setRenameTarget(null)
      void queryClient.invalidateQueries({ queryKey: ['admin-users'] })
    },
  })

  const resetPasswordMutation = useMutation({
    mutationFn: async () => {
      await api.post(`/api/paddock/users/${resetTarget?.id}/reset-password`, {
        new_password: newPassword,
      })
    },
    onSuccess: () => {
      toast.success('已重置密码并撤销该车手所有登录会话')
      setResetTarget(null)
      setNewPassword('')
    },
  })

  const issueCodeMutation = useMutation({
    mutationFn: async (userId: string) => {
      const res = await api.post(`/api/paddock/users/${userId}/reset-code`)
      return res.data?.data?.code as string
    },
    onSuccess: (code) => {
      setIssuedCode(code)
      toast.success('已生成 30 分钟有效重置码')
    },
  })

  const deleteMutation = useMutation({
    mutationFn: async (userId: string) => {
      await api.delete(`/api/paddock/users/${userId}`)
    },
    onSuccess: () => {
      toast.success('车手已删除并完成相关榜单重算')
      setDeleteTarget(null)
      setConfirmName('')
      void queryClient.invalidateQueries({ queryKey: ['admin-users'] })
    },
  })

  const toggleModeratorMutation = useMutation({
    mutationFn: async (u: DriverUserRow) => {
      await api.put(`/api/paddock/users/${u.id}/livery-role`, {
        is_livery_moderator: !u.is_livery_moderator,
      })
      return !u.is_livery_moderator
    },
    onSuccess: (nextVal) => {
      toast.success(nextVal ? '已设为涂装审核员' : '已取消涂装审核员权限')
      void queryClient.invalidateQueries({ queryKey: ['admin-users'] })
    },
  })

  const moderationMutation = useMutation({
    mutationFn: async () => {
      await api.put(`/api/paddock/users/${modTarget?.id}/moderation`, {
        action: modAction,
        days: Number(modDays) || 3,
        reason: modReason,
      })
    },
    onSuccess: () => {
      toast.success('账号权限/处罚状态已更新')
      setModTarget(null)
      void queryClient.invalidateQueries({ queryKey: ['admin-users'] })
    },
  })

  const total = data?.total ?? 0
  const totalPages = Math.max(1, Math.ceil(total / pageSize))

  return (
    <>
      <SectionPageLayout fixedContent>
        <SectionPageLayout.Title>车手管理</SectionPageLayout.Title>
        <SectionPageLayout.Description>
          搜索、重命名、重置密码或签发重置码，删除车手会自动重算受影响的赛道最佳与纪录。
        </SectionPageLayout.Description>
        <SectionPageLayout.Actions>
          <Button variant='outline' size='sm' onClick={() => void refetch()} disabled={isFetching}>
            <RefreshCw className={`mr-1.5 size-3.5 ${isFetching ? 'animate-spin' : ''}`} />
            刷新
          </Button>
        </SectionPageLayout.Actions>
        <SectionPageLayout.Content>
          <div className='flex h-full flex-col gap-4'>
            <div className='flex flex-wrap items-center justify-between gap-3'>
              <div className='relative w-full max-w-sm'>
                <Search className='text-muted-foreground absolute top-2.5 left-3 size-4' />
                <Input
                  value={searchInput}
                  onChange={(e) => {
                    setSearchInput(e.target.value)
                    setPage(0)
                  }}
                  placeholder='搜索用户名 / 车手号 / QQ openid / TG 用户名...'
                  className='pl-9'
                />
              </div>
              <div className='flex items-center gap-2 text-sm'>
                <span className='text-muted-foreground'>每页</span>
                <Select
                  value={String(pageSize)}
                  onValueChange={(v) => {
                    setPageSize(Number(v))
                    setPage(0)
                  }}
                >
                  <SelectTrigger className='w-20'>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='30'>30</SelectItem>
                    <SelectItem value='50'>50</SelectItem>
                    <SelectItem value='100'>100</SelectItem>
                  </SelectContent>
                </Select>
                <span className='text-muted-foreground'>共 {total} 位车手</span>
              </div>
            </div>

            <div className='min-h-0 flex-1 overflow-auto rounded-lg border'>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className='w-16'>ID</TableHead>
                    <TableHead>车手</TableHead>
                    <TableHead>绑定身份</TableHead>
                    <TableHead className='text-right'>圈速 / 最佳</TableHead>
                    <TableHead>注册时间</TableHead>
                    <TableHead className='text-right'>操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {isLoading ? (
                    <TableRow>
                      <TableCell colSpan={6} className='h-32 text-center text-sm'>
                        加载车手列表...
                      </TableCell>
                    </TableRow>
                  ) : (data?.items ?? []).length === 0 ? (
                    <TableRow>
                      <TableCell colSpan={6} className='text-muted-foreground h-32 text-center text-sm'>
                        没有匹配的车手记录
                      </TableCell>
                    </TableRow>
                  ) : (
                    (data?.items ?? []).map((u) => (
                      <TableRow key={u.id}>
                        <TableCell className='font-mono text-xs tabular-nums'>
                          #{u.reg_seq}
                        </TableCell>
                        <TableCell>
                          <div className='flex items-center gap-2.5'>
                            <Avatar className='size-8'>
                              {u.avatar_url ? (
                                <AvatarImage src={u.avatar_url} alt={u.username} />
                              ) : null}
                              <AvatarFallback
                                className='text-xs font-semibold text-white'
                                style={getUserAvatarStyle(u.username)}
                              >
                                {getUserAvatarFallback(u.username)}
                              </AvatarFallback>
                            </Avatar>
                            <div className='min-w-0'>
                              <div className='flex flex-wrap items-center gap-1.5 font-medium'>
                                <span>{u.username}</span>
                                {u.is_livery_moderator ? (
                                  <Badge variant='default' className='text-[10px]'>
                                    涂装审核员
                                  </Badge>
                                ) : null}
                                {u.paddock_banned ? (
                                  <Badge variant='destructive' className='text-[10px]'>
                                    全站封禁
                                  </Badge>
                                ) : u.livery_banned ? (
                                  <Badge variant='destructive' className='text-[10px]'>
                                    涂装永封
                                  </Badge>
                                ) : u.livery_ban_status === 'cooldown' ? (
                                  <Badge variant='outline' className='border-amber-500 text-amber-600 text-[10px]'>
                                    涂装冷却至 {u.livery_ban_until ?? ''}
                                  </Badge>
                                ) : null}
                                {!u.paddock_banned && u.feedback_banned ? (
                                  <Badge variant='destructive' className='text-[10px]'>
                                    反馈永封
                                  </Badge>
                                ) : !u.paddock_banned && u.feedback_ban_status === 'feedback_cooldown' ? (
                                  <Badge variant='outline' className='border-amber-500 text-amber-600 text-[10px]'>
                                    反馈冷却至 {u.feedback_ban_until ?? ''}
                                  </Badge>
                                ) : null}
                                {u.hidden_missing ? (
                                  <Badge variant='secondary' className='text-[10px]'>
                                    已启用缺失屏蔽
                                  </Badge>
                                ) : null}
                              </div>
                              <div className='text-muted-foreground font-mono text-[11px]'>
                                {u.id.slice(0, 8)}...
                              </div>
                            </div>
                          </div>
                        </TableCell>
                        <TableCell>
                          <div className='flex flex-wrap gap-1.5'>
                            {u.member_openid ? (
                              <Badge variant='outline' className='font-mono text-[11px]'>
                                QQ {u.member_openid.slice(0, 8)}...
                              </Badge>
                            ) : null}
                            {u.telegram_id ? (
                              <Badge variant='outline' className='font-mono text-[11px]'>
                                TG {u.telegram_username ? `@${u.telegram_username}` : u.telegram_id}
                              </Badge>
                            ) : null}
                            {!u.member_openid && !u.telegram_id ? (
                              <span className='text-muted-foreground text-xs'>未绑定</span>
                            ) : null}
                          </div>
                        </TableCell>
                        <TableCell className='text-right font-mono text-sm tabular-nums'>
                          {u.lap_count} / <span className='font-semibold'>{u.best_count}</span>
                        </TableCell>
                        <TableCell className='text-muted-foreground text-xs tabular-nums'>
                          {u.created_at}
                        </TableCell>
                        <TableCell className='text-right'>
                          <div className='inline-flex items-center gap-1'>
                            <Button
                              variant='ghost'
                              size='icon'
                              title={u.is_livery_moderator ? '取消涂装审核员' : '设为涂装审核员'}
                              onClick={() => toggleModeratorMutation.mutate(u)}
                              disabled={toggleModeratorMutation.isPending}
                            >
                              <ShieldCheck
                                className={`size-4 ${u.is_livery_moderator ? 'text-primary' : 'text-muted-foreground'}`}
                              />
                            </Button>
                            <Button
                              variant='ghost'
                              size='icon'
                              title='涂装处罚 / 解封管理'
                              onClick={() => {
                                setModTarget(u)
                                setModAction(
                                  u.paddock_banned ||
                                    u.livery_banned ||
                                    u.livery_ban_status === 'cooldown' ||
                                    u.feedback_banned ||
                                    u.feedback_ban_status === 'feedback_cooldown'
                                    ? 'clear_all_bans'
                                    : 'cooldown',
                                )
                                setModDays('3')
                                setModReason(u.livery_ban_reason || u.feedback_ban_reason || '')
                              }}
                            >
                              <ShieldAlert
                                className={`size-4 ${
                                  u.livery_ban_status !== 'active' || u.feedback_ban_status !== 'active' ? 'text-destructive' : ''
                                }`}
                              />
                            </Button>
                            <Button
                              variant='ghost'
                              size='icon'
                              title='重命名'
                              onClick={() => {
                                setRenameTarget(u)
                                setNewUsername(u.username)
                              }}
                            >
                              <Pencil className='size-4' />
                            </Button>
                            <Button
                              variant='ghost'
                              size='icon'
                              title='密码管理 / 生成重置码'
                              onClick={() => {
                                setResetTarget(u)
                                setNewPassword('')
                                setIssuedCode('')
                              }}
                            >
                              <KeyRound className='size-4' />
                            </Button>
                            <Button
                              variant='ghost'
                              size='icon'
                              className='text-destructive hover:text-destructive'
                              title='删除车手'
                              onClick={() => {
                                setDeleteTarget(u)
                                setConfirmName('')
                              }}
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
        open={!!renameTarget}
        onOpenChange={(open) => !open && setRenameTarget(null)}
        title='重命名车手'
        description={`将 #${renameTarget?.reg_seq} 号车手「${renameTarget?.username}」更改为新用户名`}
        footer={
          <>
            <Button variant='outline' onClick={() => setRenameTarget(null)}>
              取消
            </Button>
            <Button
              disabled={renameMutation.isPending || !newUsername.trim()}
              onClick={() => renameMutation.mutate()}
            >
              确认更改
            </Button>
          </>
        }
      >
        <div className='space-y-2 py-2'>
          <Label>新用户名（1~24 字符）</Label>
          <Input
            value={newUsername}
            onChange={(e) => setNewUsername(e.target.value)}
            placeholder='输入新用户名'
          />
        </div>
      </Dialog>

      <Dialog
        open={!!resetTarget}
        onOpenChange={(open) => !open && setResetTarget(null)}
        title={`重置密码 · ${resetTarget?.username}`}
        description='可直接设置新密码（立即吊销旧会话），或签发 8 位一次性重置码给车手自行设置。'
      >
        <div className='space-y-5 py-2'>
          <div className='space-y-2 rounded-lg border p-3.5'>
            <div className='text-sm font-medium'>方式一：直接覆盖新密码</div>
            <Input
              type='password'
              value={newPassword}
              onChange={(e) => setNewPassword(e.target.value)}
              placeholder='至少 6 位新密码'
            />
            <Button
              size='sm'
              disabled={resetPasswordMutation.isPending || newPassword.length < 6}
              onClick={() => resetPasswordMutation.mutate()}
            >
              <UserCheck className='mr-1.5 size-3.5' />
              直接重置并踢出旧会话
            </Button>
          </div>

          <div className='space-y-2 rounded-lg border p-3.5'>
            <div className='text-sm font-medium'>方式二：生成一次性重置码（30 分钟有效）</div>
            {issuedCode ? (
              <div className='bg-muted rounded-md p-2.5 text-center font-mono text-lg font-bold tracking-widest'>
                {issuedCode}
              </div>
            ) : null}
            <Button
              variant='secondary'
              size='sm'
              disabled={issueCodeMutation.isPending}
              onClick={() => resetTarget && issueCodeMutation.mutate(resetTarget.id)}
            >
              生成重置码
            </Button>
          </div>
        </div>
      </Dialog>

      <Dialog
        open={!!modTarget}
        onOpenChange={(open) => !open && setModTarget(null)}
        title={`涂装与通行证处罚管理 · ${modTarget?.username}`}
        description='可解除涂装冷却/封禁，解除全站封号，或对违规账号施加冷却/永久封禁（全站封号会踢出活跃登录会话）。'
        footer={
          <>
            <Button variant='outline' onClick={() => setModTarget(null)}>
              取消
            </Button>
            <Button
              variant={modAction.includes('ban') || modAction === 'cooldown' ? 'destructive' : 'default'}
              disabled={moderationMutation.isPending}
              onClick={() => moderationMutation.mutate()}
            >
              确认执行
            </Button>
          </>
        }
      >
        <div className='space-y-4 py-2'>
          <div className='space-y-1.5'>
            <Label>操作类型</Label>
            <Select value={modAction} onValueChange={(v) => v && setModAction(v)}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='clear_livery_ban'>仅解除涂装冷却 / 涂装永封</SelectItem>
                <SelectItem value='clear_feedback_ban'>仅解除反馈冷却 / 反馈永封</SelectItem>
                <SelectItem value='clear_all_bans'>解除全部封禁（含全站封号）</SelectItem>
                <SelectItem value='cooldown'>施加涂装上传冷却</SelectItem>
                <SelectItem value='livery_ban'>永久封禁涂装上传/审核权限</SelectItem>
                <SelectItem value='feedback_cooldown'>施加反馈冷却期</SelectItem>
                <SelectItem value='feedback_ban'>永久封禁文字反馈功能</SelectItem>
                <SelectItem value='paddock_ban'>全站封号（禁止登录与所有围场功能）</SelectItem>
              </SelectContent>
            </Select>
          </div>
          {modAction === 'cooldown' || modAction === 'feedback_cooldown' ? (
            <div className='space-y-1.5'>
              <Label>冷却天数</Label>
              <Select value={modDays} onValueChange={(v) => v && setModDays(v)}>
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
          <div className='space-y-1.5'>
            <Label>原因说明（解封可留空）</Label>
            <Input
              value={modReason}
              onChange={(e) => setModReason(e.target.value)}
              placeholder='例如：违规搬运他人涂装 / 申诉已解除'
            />
          </div>
        </div>
      </Dialog>

      <Dialog
        open={!!deleteTarget}
        onOpenChange={(open) => !open && setDeleteTarget(null)}
        title='危险操作：删除车手'
        description={`此操作将级联删除「${deleteTarget?.username}」的全部成绩、会话并重算相关排行榜，不可恢复！`}
        footer={
          <>
            <Button variant='outline' onClick={() => setDeleteTarget(null)}>
              取消
            </Button>
            <Button
              variant='destructive'
              disabled={deleteMutation.isPending || confirmName !== deleteTarget?.username}
              onClick={() => deleteTarget && deleteMutation.mutate(deleteTarget.id)}
            >
              永久删除
            </Button>
          </>
        }
      >
        <div className='space-y-2 py-2'>
          <Label>
            请输入完整用户名 <span className='font-mono font-bold'>{deleteTarget?.username}</span> 以确认删除
          </Label>
          <Input
            value={confirmName}
            onChange={(e) => setConfirmName(e.target.value)}
            placeholder={deleteTarget?.username}
          />
        </div>
      </Dialog>
    </>
  )
}
