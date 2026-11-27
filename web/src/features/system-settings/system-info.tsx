import { useQuery } from '@tanstack/react-query'
import { CheckCircle2, XCircle } from 'lucide-react'

import { SectionPageLayout } from '@/components/layout'
import { Badge } from '@/components/ui/badge'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { api } from '@/lib/api'

interface SystemInfoData {
  version: string
  go_version: string
  uptime_seconds: number
  postgres_ok: boolean
  garage_ready: boolean
  oss_configured: boolean
  oss_migrated: boolean
  users_count: number
  laps_count: number
  app_logs_count: number
}

function fmtUptime(secs: number): string {
  const d = Math.floor(secs / 86400)
  const h = Math.floor((secs % 86400) / 3600)
  const m = Math.floor((secs % 3600) / 60)
  return `${d} 天 ${h} 小时 ${m} 分钟`
}

export function SettingsSystemInfoPage() {
  const { data } = useQuery<SystemInfoData>({
    queryKey: ['system-info'],
    queryFn: async () => {
      const res = await api.get('/api/system/info')
      return res.data?.data as SystemInfoData
    },
    refetchInterval: 10_000,
  })

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>系统运行信息</SectionPageLayout.Title>
      <SectionPageLayout.Description>
        查看 Paddock 2.0 后端服务运行状态、存储引擎就绪度与数据库规模。
      </SectionPageLayout.Description>
      <SectionPageLayout.Content>
        <div className='grid max-w-3xl gap-4 sm:grid-cols-2'>
          <Card>
            <CardHeader>
              <CardTitle className='text-base'>服务运行时</CardTitle>
              <CardDescription>Go 1.26 原生静态构建</CardDescription>
            </CardHeader>
            <CardContent className='space-y-2 text-sm'>
              <div className='flex justify-between'>
                <span className='text-muted-foreground'>Paddock 版本</span>
                <Badge>{data?.version || '2.0.0'}</Badge>
              </div>
              <div className='flex justify-between'>
                <span className='text-muted-foreground'>Go 版本</span>
                <span className='font-mono text-xs'>{data?.go_version || '—'}</span>
              </div>
              <div className='flex justify-between'>
                <span className='text-muted-foreground'>已连续运行</span>
                <span>{data ? fmtUptime(data.uptime_seconds) : '—'}</span>
              </div>
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className='text-base'>基础设施组件</CardTitle>
              <CardDescription>数据库与对象存储检查</CardDescription>
            </CardHeader>
            <CardContent className='space-y-2 text-sm'>
              <div className='flex items-center justify-between'>
                <span className='text-muted-foreground'>PostgreSQL 17</span>
                {data?.postgres_ok ? (
                  <Badge variant='outline' className='gap-1 text-emerald-600'>
                    <CheckCircle2 className='size-3.5' /> 正常
                  </Badge>
                ) : (
                  <Badge variant='destructive' className='gap-1'>
                    <XCircle className='size-3.5' /> 异常
                  </Badge>
                )}
              </div>
              <div className='flex items-center justify-between'>
                <span className='text-muted-foreground'>Garage S3</span>
                <Badge variant='secondary'>{data?.garage_ready ? '已配置' : '未配置'}</Badge>
              </div>
              <div className='flex items-center justify-between'>
                <span className='text-muted-foreground'>Aliyun OSS 直连</span>
                <Badge variant={data?.oss_migrated ? 'default' : 'secondary'}>
                  {data?.oss_migrated ? '已启用' : data?.oss_configured ? '已配置未迁移' : '未配置'}
                </Badge>
              </div>
            </CardContent>
          </Card>

          <Card className='sm:col-span-2'>
            <CardHeader>
              <CardTitle className='text-base'>数据规模</CardTitle>
            </CardHeader>
            <CardContent className='grid grid-cols-3 gap-4 text-center'>
              <div>
                <div className='text-2xl font-bold tabular-nums'>{data?.users_count ?? 0}</div>
                <div className='text-muted-foreground text-xs'>注册车手</div>
              </div>
              <div>
                <div className='text-2xl font-bold tabular-nums'>{data?.laps_count ?? 0}</div>
                <div className='text-muted-foreground text-xs'>圈速记录</div>
              </div>
              <div>
                <div className='text-2xl font-bold tabular-nums'>{data?.app_logs_count ?? 0}</div>
                <div className='text-muted-foreground text-xs'>审计日志条数</div>
              </div>
            </CardContent>
          </Card>
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
