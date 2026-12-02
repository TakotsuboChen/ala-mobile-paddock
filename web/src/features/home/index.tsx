import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import axios from 'axios'
import { ArrowRight, BookOpen, Flag, Gauge, Sparkles, Trophy, Users } from 'lucide-react'

import { PublicLayout } from '@/components/layout'
import { Avatar, AvatarFallback, AvatarImage } from '@/components/ui/avatar'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { useSystemConfig } from '@/hooks/use-system-config'
import { getUserAvatarFallback, getUserAvatarStyle } from '@/lib/avatar'
import { useAuthStore } from '@/stores/auth-store'

interface PublicTopDriver {
  rank: number
  user_id: string
  reg_seq: number
  username: string
  avatar_url: string
  points: number
  best_count: number
  zero_count: number
  gold: boolean
}

interface PublicOverview {
  drivers_count: number
  laps_count: number
  active_tracks: number
  total_tracks: number
  version: string
  top_drivers: PublicTopDriver[]
}

export function Home() {
  const { systemName, version } = useSystemConfig()
  const user = useAuthStore((s) => s.auth.user)

  const { data, isLoading } = useQuery<PublicOverview>({
    queryKey: ['public-overview'],
    queryFn: async () => {
      const res = await axios.get('/api/public/overview')
      return res.data?.data as PublicOverview
    },
    staleTime: 30_000,
  })

  return (
    <PublicLayout>
      <div className='mx-auto max-w-7xl space-y-10 pb-12'>
        <section className='relative overflow-hidden rounded-2xl border bg-gradient-to-br from-background via-muted/40 to-background px-6 py-12 sm:px-10'>
          <div className='flex flex-col justify-between gap-6 md:flex-row md:items-center'>
            <div className='max-w-2xl space-y-4'>
              <Badge variant='secondary' className='gap-1.5 px-3 py-1 text-xs'>
                <Sparkles className='size-3.5 text-amber-500' />
                Paddock {version} · 围场计时赛后端
              </Badge>
              <h1 className='text-foreground text-3xl font-bold tracking-tight sm:text-4xl'>
                {systemName} 围场计时赛与遥测中心
              </h1>
              <p className='text-muted-foreground text-sm leading-relaxed sm:text-base'>
                为 Ala Mobile Pro 模块提供 20 条官方赛道分版本赛季排行、辅助零加成校准、
                QQ 与 Telegram 双平台播报机器人，以及阿里云 OSS 全球头像加速。
              </p>
              <div className='flex flex-wrap items-center gap-3 pt-2'>
                {user ? (
                  <Button size='lg' render={<Link to='/dashboard/overview' />}>
                    进入控制台
                    <ArrowRight className='ms-2 size-4' />
                  </Button>
                ) : (
                  <Button size='lg' render={<Link to='/sign-in' />}>
                    管理员登录
                    <ArrowRight className='ms-2 size-4' />
                  </Button>
                )}
                <Button size='lg' variant='outline' render={<Link to='/docs' />}>
                  <BookOpen className='me-2 size-4' />
                  浏览文档
                </Button>
              </div>
            </div>

            <div className='grid grid-cols-3 gap-3 sm:gap-4'>
              <Card className='min-w-[110px] text-center'>
                <CardContent className='pt-5 pb-4'>
                  <Users className='text-muted-foreground mx-auto mb-1.5 size-4' />
                  <div className='text-2xl font-bold tabular-nums'>
                    {isLoading ? '—' : data?.drivers_count ?? 0}
                  </div>
                  <div className='text-muted-foreground text-xs'>注册车手</div>
                </CardContent>
              </Card>
              <Card className='min-w-[110px] text-center'>
                <CardContent className='pt-5 pb-4'>
                  <Flag className='text-muted-foreground mx-auto mb-1.5 size-4' />
                  <div className='text-2xl font-bold tabular-nums'>
                    {isLoading ? '—' : data?.laps_count ?? 0}
                  </div>
                  <div className='text-muted-foreground text-xs'>总记录圈速</div>
                </CardContent>
              </Card>
              <Card className='min-w-[110px] text-center'>
                <CardContent className='pt-5 pb-4'>
                  <Gauge className='text-muted-foreground mx-auto mb-1.5 size-4' />
                  <div className='text-2xl font-bold tabular-nums'>
                    {isLoading
                      ? '—'
                      : `${data?.active_tracks ?? 0}/${data?.total_tracks ?? 20}`}
                  </div>
                  <div className='text-muted-foreground text-xs'>活跃赛道</div>
                </CardContent>
              </Card>
            </div>
          </div>
        </section>

        <Card>
          <CardHeader>
            <div className='flex items-center justify-between'>
              <div>
                <CardTitle className='flex items-center gap-2 text-lg'>
                  <Trophy className='size-5 text-amber-500' />
                  围场总积分榜 TOP 10
                </CardTitle>
                <CardDescription>
                  所有版本赛季实时汇总 · 零辅助达半数以上自动获得金标认证
                </CardDescription>
              </div>
            </div>
          </CardHeader>
          <CardContent>
            {isLoading ? (
              <div className='space-y-3'>
                {['s1', 's2', 's3', 's4', 's5'].map((k) => (
                  <Skeleton key={k} className='h-12 w-full rounded-lg' />
                ))}
              </div>
            ) : (
              <div className='divide-y'>
                {(data?.top_drivers ?? []).length === 0 ? (
                  <div className='text-muted-foreground py-8 text-center text-sm'>
                    暂无榜单成绩数据
                  </div>
                ) : (
                  (data?.top_drivers ?? []).map((driver) => (
                    <div
                      key={driver.user_id}
                      className='flex items-center justify-between gap-4 py-3 first:pt-1 last:pb-1'
                    >
                      <div className='flex min-w-0 items-center gap-3'>
                        <span className='text-muted-foreground w-6 text-center font-mono text-sm font-semibold tabular-nums'>
                          #{driver.rank}
                        </span>
                        <Avatar className='size-8'>
                          {driver.avatar_url ? (
                            <AvatarImage src={driver.avatar_url} alt={driver.username} />
                          ) : null}
                          <AvatarFallback
                            className='text-xs font-semibold text-white'
                            style={getUserAvatarStyle(driver.username)}
                          >
                            {getUserAvatarFallback(driver.username)}
                          </AvatarFallback>
                        </Avatar>
                        <div className='min-w-0'>
                          <div className='flex items-center gap-2'>
                            <span
                              className={
                                driver.gold
                                  ? 'truncate font-semibold text-amber-600 dark:text-amber-400'
                                  : 'truncate font-medium'
                              }
                            >
                              {driver.username}
                            </span>
                            {driver.gold ? (
                              <Badge
                                variant='outline'
                                className='border-amber-500/40 bg-amber-500/10 text-[10px] text-amber-600 dark:text-amber-400'
                              >
                                金标
                              </Badge>
                            ) : null}
                          </div>
                          <div className='text-muted-foreground text-xs'>
                            #{driver.reg_seq} 号车手 · {driver.best_count} 条最快圈（零辅助 {driver.zero_count}）
                          </div>
                        </div>
                      </div>
                      <div className='shrink-0 text-right'>
                        <div className='font-mono text-base font-bold tabular-nums'>
                          {driver.points}
                        </div>
                        <div className='text-muted-foreground text-[11px]'>积分</div>
                      </div>
                    </div>
                  ))
                )}
              </div>
            )}
          </CardContent>
        </Card>
      </div>
    </PublicLayout>
  )
}
