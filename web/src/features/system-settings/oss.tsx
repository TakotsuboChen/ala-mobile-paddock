import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { CheckCircle, CloudUpload, Play, Save } from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'

import { SectionPageLayout } from '@/components/layout'
import { PasswordInput } from '@/components/password-input'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Progress } from '@/components/ui/progress'
import { Switch } from '@/components/ui/switch'
import { api } from '@/lib/api'

interface OSSConfigData {
  oss_endpoint: string
  oss_bucket: string
  oss_region: string
  oss_key_id: string
  oss_key_secret_set: boolean
  oss_public_base: string
  effective_base: string
  oss_migrated: boolean
}

interface MigrationStatus {
  running: boolean
  phase: string
  total: number
  done: number
  skipped: number
  failed: number
  migrated: boolean
  started_at?: string
  ended_at?: string
  logs: string[]
}

export function SettingsOSSPage() {
  const queryClient = useQueryClient()
  const [endpointDraft, setEndpointDraft] = useState<string | null>(null)
  const [bucketDraft, setBucketDraft] = useState<string | null>(null)
  const [regionDraft, setRegionDraft] = useState<string | null>(null)
  const [keyIDDraft, setKeyIDDraft] = useState<string | null>(null)
  const [keySecret, setKeySecret] = useState('')
  const [publicBaseDraft, setPublicBaseDraft] = useState<string | null>(null)
  const [migratedDraft, setMigratedDraft] = useState<boolean | null>(null)

  const { data } = useQuery<OSSConfigData>({
    queryKey: ['settings-oss'],
    queryFn: async () => {
      const res = await api.get('/api/paddock/settings/oss')
      return res.data?.data as OSSConfigData
    },
  })

  const endpoint = endpointDraft ?? data?.oss_endpoint ?? ''
  const bucket = bucketDraft ?? data?.oss_bucket ?? ''
  const region = regionDraft ?? data?.oss_region ?? ''
  const keyID = keyIDDraft ?? data?.oss_key_id ?? ''
  const publicBase = publicBaseDraft ?? data?.oss_public_base ?? ''
  const migrated = migratedDraft ?? data?.oss_migrated ?? false

  const { data: migStatus, refetch: refetchStatus } = useQuery<MigrationStatus>({
    queryKey: ['oss-migrate-status'],
    queryFn: async () => {
      const res = await api.get('/api/paddock/oss/migrate/status')
      return res.data?.data as MigrationStatus
    },
    refetchInterval: (query) => (query.state.data?.running ? 1000 : false),
  })

  const saveMutation = useMutation({
    mutationFn: async () => {
      await api.put('/api/paddock/settings/oss', {
        oss_endpoint: endpoint,
        oss_bucket: bucket,
        oss_region: region,
        oss_key_id: keyID,
        oss_key_secret: keySecret,
        oss_public_base: publicBase,
        oss_migrated: migrated,
      })
    },
    onSuccess: () => {
      toast.success('OSS 配置已保存')
      setKeySecret('')
      setEndpointDraft(null)
      setBucketDraft(null)
      setRegionDraft(null)
      setKeyIDDraft(null)
      setPublicBaseDraft(null)
      setMigratedDraft(null)
      void queryClient.invalidateQueries({ queryKey: ['settings-oss'] })
    },
  })

  const testMutation = useMutation({
    mutationFn: async () => {
      const res = await api.post('/api/paddock/oss/test')
      return res.data
    },
    onSuccess: (res) => {
      toast.success(res?.message || 'OSS 读写删测试全部通过')
    },
  })

  const migrateMutation = useMutation({
    mutationFn: async () => {
      await api.post('/api/paddock/oss/migrate')
    },
    onSuccess: () => {
      toast.success('头像迁移任务已启动')
      void refetchStatus()
    },
  })

  const pct =
    migStatus && migStatus.total > 0
      ? Math.round((migStatus.done / migStatus.total) * 100)
      : 0

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>对象存储与头像直连 (Aliyun OSS)</SectionPageLayout.Title>
      <SectionPageLayout.Description>
        采用 OSS4-HMAC-SHA256 签名直传；启用已迁移开关后，客户端头像 URL 将直连 OSS，节省服务器出口流量。
      </SectionPageLayout.Description>
      <SectionPageLayout.Content>
        <div className='max-w-3xl space-y-6'>
          <Card>
            <CardHeader>
              <div className='flex items-center justify-between'>
                <div>
                  <CardTitle className='text-base'>阿里云 OSS 凭据配置</CardTitle>
                  <CardDescription>
                    当前有效直连域名：{data?.effective_base || '未配置'}
                  </CardDescription>
                </div>
                <Badge variant={migrated ? 'default' : 'secondary'}>
                  {migrated ? '已启用 OSS 直连' : '本地 Garage 代理中'}
                </Badge>
              </div>
            </CardHeader>
            <CardContent className='space-y-4'>
              <div className='grid gap-4 sm:grid-cols-3'>
                <div className='space-y-1.5'>
                  <Label>Endpoint</Label>
                  <Input
                    value={endpoint}
                    onChange={(e) => setEndpointDraft(e.target.value)}
                    placeholder='oss-cn-hangzhou.aliyuncs.com'
                  />
                </div>
                <div className='space-y-1.5'>
                  <Label>Bucket</Label>
                  <Input
                    value={bucket}
                    onChange={(e) => setBucketDraft(e.target.value)}
                    placeholder='ala-mobile-paddock'
                  />
                </div>
                <div className='space-y-1.5'>
                  <Label>Region</Label>
                  <Input
                    value={region}
                    onChange={(e) => setRegionDraft(e.target.value)}
                    placeholder='cn-hangzhou'
                  />
                </div>
              </div>

              <div className='grid gap-4 sm:grid-cols-2'>
                <div className='space-y-1.5'>
                  <Label>AccessKey ID</Label>
                  <Input value={keyID} onChange={(e) => setKeyIDDraft(e.target.value)} />
                </div>
                <div className='space-y-1.5'>
                  <Label>
                    AccessKey Secret{' '}
                    {data?.oss_key_secret_set ? (
                      <Badge variant='secondary' className='ms-1 text-[10px]'>已配置</Badge>
                    ) : null}
                  </Label>
                  <PasswordInput
                    value={keySecret}
                    onChange={(e) => setKeySecret(e.target.value)}
                    placeholder={data?.oss_key_secret_set ? '留空保持原 Secret 不变' : '输入 AccessKey Secret'}
                  />
                </div>
              </div>

              <div className='space-y-1.5'>
                <Label>自定义公网 CDN / 访问域名（可选，留空自动使用 Bucket.Endpoint）</Label>
                <Input
                  value={publicBase}
                  onChange={(e) => setPublicBaseDraft(e.target.value)}
                  placeholder='https://cdn.example.com'
                />
              </div>

              <div className='flex items-center justify-between rounded-lg border p-3'>
                <div>
                  <div className='text-sm font-medium'>开启客户端直连 (oss_migrated)</div>
                  <div className='text-muted-foreground text-xs'>
                    全部存量头像迁移完成后自动置位；也可手动切换
                  </div>
                </div>
                <Switch checked={migrated} onCheckedChange={setMigratedDraft} />
              </div>

              <div className='flex flex-wrap gap-2'>
                <Button disabled={saveMutation.isPending} onClick={() => saveMutation.mutate()}>
                  <Save className='mr-1.5 size-4' />
                  保存配置
                </Button>
                <Button
                  variant='outline'
                  disabled={testMutation.isPending}
                  onClick={() => testMutation.mutate()}
                >
                  <CheckCircle className='mr-1.5 size-4' />
                  测试 OSS 连通性 (PUT/GET/HEAD/DEL)
                </Button>
              </div>
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className='flex items-center gap-2 text-base'>
                <CloudUpload className='size-4' />
                存量头像批量迁移（Garage → 阿里云 OSS）
              </CardTitle>
              <CardDescription>
                原图备份至 Garage avatars_orig/，压缩为 256×256 JPEG 上传至 OSS
              </CardDescription>
            </CardHeader>
            <CardContent className='space-y-4'>
              <div className='flex items-center justify-between'>
                <div className='text-sm'>
                  状态：<span className='font-medium'>{migStatus?.phase || 'idle'}</span> ·{' '}
                  进度 {migStatus?.done ?? 0} / {migStatus?.total ?? 0}（跳过{' '}
                  {migStatus?.skipped ?? 0}，失败 {migStatus?.failed ?? 0}）
                </div>
                <Button
                  size='sm'
                  disabled={migrateMutation.isPending || migStatus?.running}
                  onClick={() => migrateMutation.mutate()}
                >
                  <Play className='mr-1.5 size-3.5' />
                  {migStatus?.running ? '迁移运行中...' : '启动一键迁移'}
                </Button>
              </div>
              <Progress value={pct} />
              {(migStatus?.logs ?? []).length > 0 ? (
                <pre className='bg-muted max-h-52 overflow-auto rounded-lg p-3 font-mono text-xs'>
                  {(migStatus?.logs ?? []).join('\n')}
                </pre>
              ) : null}
            </CardContent>
          </Card>
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
