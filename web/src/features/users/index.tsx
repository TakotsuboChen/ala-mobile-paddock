import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { KeyRound, Pencil, RefreshCw, Search, Trash2, UserCheck } from 'lucide-react'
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
                              <div className='flex items-center gap-1.5 font-medium'>
                                <span>{u.username}</span>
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
