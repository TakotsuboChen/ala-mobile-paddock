import { useQuery } from '@tanstack/react-query'
import { Activity, Award, Flag, Flame, Trophy, Users } from 'lucide-react'
import {
  Area,
  AreaChart,
  Bar,
  BarChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'

import { SectionPageLayout } from '@/components/layout'
import { Badge } from '@/components/ui/badge'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { api } from '@/lib/api'

interface OverviewData {
  total_users: number
  total_laps: number
  total_best_laps: number
  zero_assist_best: number
  today_laps: number
  active_drivers_7d: number
  latest_version: number | null
  daily_laps: { date: string; laps: number; drivers: number }[]
  track_stats: { gp_index: number; track_name: string; laps: number; best_count: number }[]
  version_stats: { version_code: number; version_name: string; count: number }[]
  recent_records: {
    gp_index: number
    track_name: string
    lap_display: string
    username: string
    updated_at: string
  }[]
}

export function DashboardOverview() {
  const { data, isLoading } = useQuery<OverviewData>({
    queryKey: ['dashboard-overview'],
    queryFn: async () => {
      const res = await api.get('/api/dashboard/overview')
      return res.data?.data as OverviewData
    },
    staleTime: 15_000,
  })

  const stats = [
    {
      label: '注册车手',
      value: data?.total_users ?? 0,
      hint: `近 7 天活跃 ${data?.active_drivers_7d ?? 0} 人`,
      icon: Users,
    },
    {
      label: '全量圈速记录',
      value: data?.total_laps ?? 0,
      hint: `今日新增 ${data?.today_laps ?? 0} 圈`,
      icon: Flag,
    },
    {
      label: '上榜个人最佳',
      value: data?.total_best_laps ?? 0,
      hint: `零辅助最佳 ${data?.zero_assist_best ?? 0} 条`,
      icon: Award,
    },
    {
      label: '近 7 天活跃车手',
      value: data?.active_drivers_7d ?? 0,
      hint: data?.latest_version ? `当前最新赛季 ${data.latest_version}` : '暂无版本数据',
      icon: Flame,
    },
  ]

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>控制台概览</SectionPageLayout.Title>
      <SectionPageLayout.Description>
        实时查看围场车手活跃度、赛道热度分布、赛季版本占比与全服历史纪录。
      </SectionPageLayout.Description>
      <SectionPageLayout.Content>
        <div className='space-y-6'>
          <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-4'>
            {stats.map((item) => {
              const Icon = item.icon
              return (
                <Card key={item.label}>
                  <CardHeader className='flex flex-row items-center justify-between pb-2'>
                    <CardTitle className='text-muted-foreground text-sm font-medium'>
                      {item.label}
                    </CardTitle>
                    <Icon className='text-muted-foreground size-4' />
                  </CardHeader>
                  <CardContent>
                    {isLoading ? (
                      <Skeleton className='h-8 w-24' />
                    ) : (
                      <div className='text-2xl font-bold tabular-nums'>
                        {item.value.toLocaleString()}
                      </div>
                    )}
                    <p className='text-muted-foreground mt-1 text-xs'>{item.hint}</p>
                  </CardContent>
                </Card>
              )
            })}
          </div>

          <div className='grid gap-4 lg:grid-cols-7'>
            <Card className='lg:col-span-4'>
              <CardHeader>
                <CardTitle className='flex items-center gap-2 text-base'>
                  <Activity className='size-4' />
                  近 30 天圈速上传趋势
                </CardTitle>
                <CardDescription>按北京时间每日统计有效圈速数量</CardDescription>
              </CardHeader>
              <CardContent className='h-72'>
                {isLoading ? (
                  <Skeleton className='h-full w-full' />
                ) : (
                  <ResponsiveContainer width='100%' height='100%'>
                    <AreaChart data={data?.daily_laps ?? []}>
                      <CartesianGrid strokeDasharray='3 3' className='stroke-border/60' />
                      <XAxis
                        dataKey='date'
                        tickFormatter={(v: string) => v.slice(5)}
                        tick={{ fontSize: 11 }}
                      />
                      <YAxis tick={{ fontSize: 11 }} allowDecimals={false} />
                      <Tooltip />
                      <Area
                        type='monotone'
                        dataKey='laps'
                        name='上传圈数'
                        stroke='var(--chart-1)'
                        fill='var(--chart-1)'
                        fillOpacity={0.2}
                        strokeWidth={2}
                      />
                    </AreaChart>
                  </ResponsiveContainer>
                )}
              </CardContent>
            </Card>

            <Card className='lg:col-span-3'>
              <CardHeader>
                <CardTitle className='flex items-center gap-2 text-base'>
                  <Trophy className='size-4 text-amber-500' />
                  最新刷新的全服历史纪录
                </CardTitle>
                <CardDescription>各赛道 alltime 最快成绩一览</CardDescription>
              </CardHeader>
              <CardContent>
                <div className='divide-y'>
                  {(data?.recent_records ?? []).map((rec) => (
                    <div
                      key={`${rec.gp_index}-${rec.updated_at}`}
                      className='flex items-center justify-between gap-2 py-2.5 text-sm first:pt-0 last:pb-0'
                    >
                      <div className='min-w-0'>
                        <div className='truncate font-medium'>{rec.track_name}</div>
                        <div className='text-muted-foreground text-xs'>
                          {rec.username} · {rec.updated_at}
                        </div>
                      </div>
                      <Badge variant='secondary' className='shrink-0 font-mono tabular-nums'>
                        {rec.lap_display}
                      </Badge>
                    </div>
                  ))}
                  {!isLoading && (data?.recent_records ?? []).length === 0 ? (
                    <div className='text-muted-foreground py-8 text-center text-sm'>
                      暂无全服纪录
                    </div>
                  ) : null}
                </div>
              </CardContent>
            </Card>
          </div>

          <div className='grid gap-4 lg:grid-cols-7'>
            <Card className='lg:col-span-5'>
              <CardHeader>
                <CardTitle className='text-base'>20 条赛道上传分布</CardTitle>
                <CardDescription>按赛道索引聚合的历史累计上传量</CardDescription>
              </CardHeader>
              <CardContent className='h-72'>
                {isLoading ? (
                  <Skeleton className='h-full w-full' />
                ) : (
                  <ResponsiveContainer width='100%' height='100%'>
                    <BarChart data={data?.track_stats ?? []}>
                      <CartesianGrid strokeDasharray='3 3' className='stroke-border/60' />
                      <XAxis
                        dataKey='track_name'
                        tickFormatter={(v: string) => {
                          const name = v.replace(/^\S+\s*/, '')
                          const m = name.match(/（(旧|新)）$/)
                          return m ? `${name.slice(0, 2)}(${m[1]})` : name.slice(0, 4)
                        }}
                        tick={{ fontSize: 11 }}
                      />
                      <YAxis tick={{ fontSize: 11 }} allowDecimals={false} />
                      <Tooltip />
                      <Bar dataKey='laps' name='圈速数量' fill='var(--chart-2)' radius={[4, 4, 0, 0]} />
                    </BarChart>
                  </ResponsiveContainer>
                )}
              </CardContent>
            </Card>

            <Card className='lg:col-span-2'>
              <CardHeader>
                <CardTitle className='text-base'>游戏版本分布</CardTitle>
                <CardDescription>独立赛季样本量</CardDescription>
              </CardHeader>
              <CardContent className='space-y-3'>
                {(data?.version_stats ?? []).map((v) => (
                  <div key={v.version_code} className='space-y-1'>
                    <div className='flex items-center justify-between text-sm'>
                      <span className='font-medium'>
                        {v.version_name} ({v.version_code})
                      </span>
                      <span className='font-mono tabular-nums'>{v.count}</span>
                    </div>
                    <div className='bg-muted h-2 w-full overflow-hidden rounded-full'>
                      <div
                        className='bg-primary h-full rounded-full'
                        style={{
                          width: `${Math.min(
                            100,
                            Math.round(
                              (v.count / Math.max(1, data?.total_laps ?? 1)) * 100
                            )
                          )}%`,
                        }}
                      />
                    </div>
                  </div>
                ))}
              </CardContent>
            </Card>
          </div>
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
