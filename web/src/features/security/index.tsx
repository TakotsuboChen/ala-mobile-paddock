import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Laptop, LogOut, ShieldCheck } from 'lucide-react'
import { toast } from 'sonner'

import { SectionPageLayout } from '@/components/layout'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { api, type LoginSession } from '@/lib/api'

function fmtUnix(ts: number): string {
  if (!ts) return '—'
  return new Date(ts * 1000).toLocaleString('zh-CN', { hour12: false })
}

export function SecurityPage() {
  const queryClient = useQueryClient()

  const { data: sessions, isLoading } = useQuery<LoginSession[]>({
    queryKey: ['admin-sessions'],
    queryFn: async () => {
      const res = await api.get('/api/user/sessions')
      return (res.data?.data ?? []) as LoginSession[]
    },
  })

  const revokeOne = useMutation({
    mutationFn: async (sid: string) => {
      await api.delete(`/api/user/sessions/${sid}`)
    },
    onSuccess: () => {
      toast.success('已吊销目标会话')
      void queryClient.invalidateQueries({ queryKey: ['admin-sessions'] })
    },
  })

  const revokeOthers = useMutation({
    mutationFn: async () => {
      await api.post('/api/user/sessions/revoke-others')
    },
    onSuccess: () => {
      toast.success('已注销除当前设备外的所有其他会话')
      void queryClient.invalidateQueries({ queryKey: ['admin-sessions'] })
    },
  })

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>会话与安全</SectionPageLayout.Title>
      <SectionPageLayout.Description>
        查看与管理管理员控制台多端刷新令牌会话，支持一键下线其他设备。
      </SectionPageLayout.Description>
      <SectionPageLayout.Actions>
        <Button
          variant='outline'
          size='sm'
          disabled={revokeOthers.isPending || (sessions?.length ?? 0) <= 1}
          onClick={() => revokeOthers.mutate()}
        >
          <LogOut className='mr-1.5 size-3.5' />
          注销其他所有会话
        </Button>
      </SectionPageLayout.Actions>
      <SectionPageLayout.Content>
        <div className='max-w-3xl space-y-3'>
          {isLoading ? (
            <div className='text-muted-foreground py-8 text-sm'>加载会话列表...</div>
          ) : (sessions ?? []).length === 0 ? (
            <div className='text-muted-foreground py-8 text-sm'>暂无活跃会话</div>
          ) : (
            (sessions ?? []).map((sess) => (
              <Card key={sess.sid}>
                <CardHeader className='flex flex-row items-center justify-between pb-2'>
                  <div className='flex items-center gap-2'>
                    <Laptop className='text-muted-foreground size-4' />
                    <CardTitle className='text-sm font-medium'>
                      {sess.ip || '未知 IP'} · {sess.login_method}
                    </CardTitle>
                    {sess.current ? (
                      <Badge className='gap-1 text-[10px]'>
                        <ShieldCheck className='size-3' />
                        当前会话
                      </Badge>
                    ) : null}
                  </div>
                  {!sess.current ? (
                    <Button
                      variant='outline'
                      size='sm'
                      disabled={revokeOne.isPending}
                      onClick={() => revokeOne.mutate(sess.sid)}
                    >
                      下线
                    </Button>
                  ) : null}
                </CardHeader>
                <CardContent className='text-muted-foreground space-y-1 text-xs'>
                  <CardDescription className='truncate font-mono text-[11px]'>
                    {sess.user_agent}
                  </CardDescription>
                  <div>
                    创建时间：{fmtUnix(sess.created_at)} · 最近刷新：{fmtUnix(sess.last_active_at)} ·
                    版本 v{sess.version}
                  </div>
                </CardContent>
              </Card>
            ))
          )}
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
