import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  CheckCircle2,
  CloudUpload,
  Globe,
  HardDrive,
  Save,
  ShieldCheck,
  Trash2,
  XCircle,
  Zap,
} from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'

import { SectionPageLayout } from '@/components/layout'
import { PasswordInput } from '@/components/password-input'
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Progress } from '@/components/ui/progress'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { api } from '@/lib/api'

interface LiveryR2Stats {
  packs_total: number
  packs_r2: number
  packs_pending: number
  items_total: number
  items_r2: number
  items_pending: number
  r2_blob_bytes: number
  all_blob_bytes: number
  estimated_r2_bytes: number
  free_tier_limit_bytes: number
}

interface LiveryStorageConfigData {
  livery_storage_mode: string
  livery_r2_endpoint: string
  livery_r2_bucket: string
  livery_r2_key_id: string
  livery_r2_key_secret_set: boolean
  livery_r2_use_proxy: boolean
  r2_configured: boolean
  livery_public_base: string
  livery_blob_public_base: string
  effective_preview_base: string
  effective_blob_base: string
  livery_cdn_auth_type: string
  livery_cdn_auth_key_set: boolean
  livery_cdn_auth_param: string
  livery_cdn_auth_ttl: number
  livery_cdn_auto_warm: boolean
  livery_monthly_base_quota_mb: number
  livery_contrib_bonus_mb: number
  livery_sponsor_bonus_mb_per_yuan: number
  stats: LiveryR2Stats
}

interface R2TransportCheck {
  configured: boolean
  ok: boolean
  rtt_ms: number
  error?: string
}

interface R2CDNProbeCheck {
  configured: boolean
  url?: string
  signed?: boolean
  ok: boolean
  http_status?: number
  rtt_ms: number
  cache_header?: string
  error?: string
}

interface R2SelfTestReport {
  direct: R2TransportCheck
  proxy: R2TransportCheck
  recommended_path: string
  preview_cdn: R2CDNProbeCheck
  blob_cdn: R2CDNProbeCheck
  summary: string
}

interface LiveryTaskStatus {
  running: boolean
  phase: string
  total: number
  done: number
  skipped: number
  failed: number
  deleted?: number
  started_at?: string
  ended_at?: string
  logs: string[]
}

function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let idx = 0
  let v = bytes
  while (v >= 1000 && idx < units.length - 1) {
    v /= 1000
    idx++
  }
  return `${v.toFixed(idx === 0 ? 0 : 2)} ${units[idx]}`
}

function LiveryTaskPanel({
  title,
  description,
  icon,
  status,
  actionLabel,
  runningLabel,
  skippedLabel = '跳过',
  disabled,
  destructive,
  onTrigger,
}: {
  title: string
  description: string
  icon: React.ReactNode
  status?: LiveryTaskStatus
  actionLabel: string
  runningLabel: string
  skippedLabel?: string
  disabled?: boolean
  destructive?: boolean
  onTrigger: () => void
}) {
  const pct = status && status.total > 0 ? Math.round((status.done / status.total) * 100) : 0
  return (
    <Card>
      <CardHeader>
        <CardTitle className='flex items-center gap-2 text-base'>
          {icon}
          {title}
        </CardTitle>
        <CardDescription>{description}</CardDescription>
      </CardHeader>
      <CardContent className='space-y-4'>
        <div className='flex flex-wrap items-center justify-between gap-2'>
          <div className='text-sm'>
            状态：<span className='font-medium'>{status?.phase || 'idle'}</span> · 进度{' '}
            {status?.done ?? 0} / {status?.total ?? 0}
            {typeof status?.deleted === 'number' ? `（已释放 ${status.deleted}，` : '（'}
            {skippedLabel} {status?.skipped ?? 0}，失败 {status?.failed ?? 0}）
          </div>
          <Button
            size='sm'
            variant={destructive ? 'destructive' : 'default'}
            disabled={disabled || status?.running}
            onClick={onTrigger}
          >
            {status?.running ? runningLabel : actionLabel}
          </Button>
        </div>
        <Progress value={pct} />
        {(status?.logs ?? []).length > 0 ? (
          <pre className='bg-muted max-h-56 overflow-auto rounded-lg p-3 font-mono text-xs'>
            {(status?.logs ?? []).join('\n')}
          </pre>
        ) : null}
      </CardContent>
    </Card>
  )
}

function ProbeResultRow({
  label,
  configured,
  ok,
  detail,
  error,
}: {
  label: string
  configured: boolean
  ok: boolean
  detail: string
  error?: string
}) {
  if (!configured) {
    return (
      <div className='flex items-center justify-between rounded-md border px-3 py-2 text-xs'>
        <span className='font-medium'>{label}</span>
        <Badge variant='secondary'>未配置 / 已跳过</Badge>
      </div>
    )
  }
  return (
    <div className='space-y-1 rounded-md border px-3 py-2 text-xs'>
      <div className='flex items-center justify-between gap-2'>
        <span className='flex items-center gap-1.5 font-medium'>
          {ok ? (
            <CheckCircle2 className='size-3.5 text-emerald-500' />
          ) : (
            <XCircle className='size-3.5 text-destructive' />
          )}
          {label}
        </span>
        <span className='text-muted-foreground'>{detail}</span>
      </div>
      {error ? <p className='text-destructive font-mono break-all'>{error}</p> : null}
    </div>
  )
}

export function SettingsLiveryStoragePage() {
  const queryClient = useQueryClient()
  const [modeDraft, setModeDraft] = useState<string | null>(null)
  const [endpointDraft, setEndpointDraft] = useState<string | null>(null)
  const [bucketDraft, setBucketDraft] = useState<string | null>(null)
  const [keyIDDraft, setKeyIDDraft] = useState<string | null>(null)
  const [keySecret, setKeySecret] = useState('')
  const [useProxyDraft, setUseProxyDraft] = useState<boolean | null>(null)
  const [publicBaseDraft, setPublicBaseDraft] = useState<string | null>(null)
  const [blobBaseDraft, setBlobBaseDraft] = useState<string | null>(null)
  const [authTypeDraft, setAuthTypeDraft] = useState<string | null>(null)
  const [authKey, setAuthKey] = useState('')
  const [clearAuthKey, setClearAuthKey] = useState(false)
  const [authParamDraft, setAuthParamDraft] = useState<string | null>(null)
  const [authTTLDraft, setAuthTTLDraft] = useState<string | null>(null)
  const [autoWarmDraft, setAutoWarmDraft] = useState<boolean | null>(null)
  const [baseQuotaMbDraft, setBaseQuotaMbDraft] = useState<string | null>(null)
  const [contribBonusMbDraft, setContribBonusMbDraft] = useState<string | null>(null)
  const [sponsorBonusMbDraft, setSponsorBonusMbDraft] = useState<string | null>(null)
  const [testReport, setTestReport] = useState<R2SelfTestReport | null>(null)
  const [cleanupDialogOpen, setCleanupDialogOpen] = useState(false)

  const { data } = useQuery<LiveryStorageConfigData>({
    queryKey: ['settings-livery-storage'],
    queryFn: async () => {
      const res = await api.get('/api/paddock/settings/livery-storage')
      return res.data?.data as LiveryStorageConfigData
    },
  })

  const { data: migrateStatus, refetch: refetchMigrate } = useQuery<LiveryTaskStatus>({
    queryKey: ['livery-r2-migrate-status'],
    queryFn: async () => {
      const res = await api.get('/api/paddock/livery-storage/migrate/status')
      return res.data?.data as LiveryTaskStatus
    },
    refetchInterval: (query) => (query.state.data?.running ? 1000 : false),
  })

  const { data: cleanupStatus, refetch: refetchCleanup } = useQuery<LiveryTaskStatus>({
    queryKey: ['livery-garage-cleanup-status'],
    queryFn: async () => {
      const res = await api.get('/api/paddock/livery-storage/cleanup-garage/status')
      return res.data?.data as LiveryTaskStatus
    },
    refetchInterval: (query) => (query.state.data?.running ? 1000 : false),
  })

  const { data: warmupStatus, refetch: refetchWarmup } = useQuery<LiveryTaskStatus>({
    queryKey: ['livery-cdn-warmup-status'],
    queryFn: async () => {
      const res = await api.get('/api/paddock/livery-storage/warmup/status')
      return res.data?.data as LiveryTaskStatus
    },
    refetchInterval: (query) => (query.state.data?.running ? 1000 : false),
  })

  const mode = modeDraft ?? data?.livery_storage_mode ?? 'garage_oss'
  const endpoint = endpointDraft ?? data?.livery_r2_endpoint ?? ''
  const bucket = bucketDraft ?? data?.livery_r2_bucket ?? ''
  const keyID = keyIDDraft ?? data?.livery_r2_key_id ?? ''
  const useProxy = useProxyDraft ?? data?.livery_r2_use_proxy ?? false
  const autoWarm = autoWarmDraft ?? data?.livery_cdn_auto_warm ?? true
  const publicBase = publicBaseDraft ?? data?.livery_public_base ?? ''
  const blobBase = blobBaseDraft ?? data?.livery_blob_public_base ?? ''
  const authType = authTypeDraft ?? data?.livery_cdn_auth_type ?? 'none'
  const authParam = authParamDraft ?? data?.livery_cdn_auth_param ?? ''
  const authTTLStr = authTTLDraft ?? String(data?.livery_cdn_auth_ttl ?? 600)
  const baseQuotaMbStr = baseQuotaMbDraft ?? String(data?.livery_monthly_base_quota_mb ?? 200)
  const contribBonusMbStr = contribBonusMbDraft ?? String(data?.livery_contrib_bonus_mb ?? 20)
  const sponsorBonusMbStr = sponsorBonusMbDraft ?? String(data?.livery_sponsor_bonus_mb_per_yuan ?? 20)

  const hasUnsaved =
    modeDraft !== null ||
    endpointDraft !== null ||
    bucketDraft !== null ||
    keyIDDraft !== null ||
    keySecret !== '' ||
    useProxyDraft !== null ||
    autoWarmDraft !== null ||
    publicBaseDraft !== null ||
    blobBaseDraft !== null ||
    authTypeDraft !== null ||
    authKey !== '' ||
    clearAuthKey ||
    authParamDraft !== null ||
    authTTLDraft !== null ||
    baseQuotaMbDraft !== null ||
    contribBonusMbDraft !== null ||
    sponsorBonusMbDraft !== null

  const saveMutation = useMutation({
    mutationFn: async () => {
      const ttlParsed = Number.parseInt(authTTLStr.trim(), 10)
      const baseQuotaParsed = Number.parseInt(baseQuotaMbStr.trim(), 10)
      const contribParsed = Number.parseInt(contribBonusMbStr.trim(), 10)
      const sponsorParsed = Number.parseInt(sponsorBonusMbStr.trim(), 10)
      await api.put('/api/paddock/settings/livery-storage', {
        livery_storage_mode: mode,
        livery_r2_endpoint: endpoint,
        livery_r2_bucket: bucket,
        livery_r2_key_id: keyID,
        livery_r2_key_secret: keySecret,
        livery_r2_use_proxy: useProxy,
        livery_cdn_auto_warm: autoWarm,
        livery_public_base: publicBase,
        livery_blob_public_base: blobBase,
        livery_cdn_auth_type: authType,
        livery_cdn_auth_key: authKey,
        clear_cdn_auth_key: clearAuthKey,
        livery_cdn_auth_param: authParam,
        livery_cdn_auth_ttl: Number.isFinite(ttlParsed) ? ttlParsed : 600,
        livery_monthly_base_quota_mb: Number.isFinite(baseQuotaParsed) ? baseQuotaParsed : 200,
        livery_contrib_bonus_mb: Number.isFinite(contribParsed) ? contribParsed : 20,
        livery_sponsor_bonus_mb_per_yuan: Number.isFinite(sponsorParsed) ? sponsorParsed : 20,
      })
    },
    onSuccess: () => {
      toast.success('涂装 R2 与 CDN 配置已保存')
      setModeDraft(null)
      setEndpointDraft(null)
      setBucketDraft(null)
      setKeyIDDraft(null)
      setKeySecret('')
      setUseProxyDraft(null)
      setAutoWarmDraft(null)
      setPublicBaseDraft(null)
      setBlobBaseDraft(null)
      setAuthTypeDraft(null)
      setAuthKey('')
      setClearAuthKey(false)
      setAuthParamDraft(null)
      setAuthTTLDraft(null)
      setBaseQuotaMbDraft(null)
      setContribBonusMbDraft(null)
      setSponsorBonusMbDraft(null)
      void queryClient.invalidateQueries({ queryKey: ['settings-livery-storage'] })
    },
  })

  const testMutation = useMutation({
    mutationFn: async () => {
      const res = await api.post('/api/paddock/livery-storage/test')
      return res.data as { message?: string; data: R2SelfTestReport }
    },
    onSuccess: (res) => {
      setTestReport(res.data)
      toast.success(res.message || 'R2 链路自检完成')
    },
  })

  const migrateMutation = useMutation({
    mutationFn: async () => {
      await api.post('/api/paddock/livery-storage/migrate')
    },
    onSuccess: () => {
      toast.success('存量涂装迁移任务已启动')
      void refetchMigrate()
    },
  })

  const cleanupMutation = useMutation({
    mutationFn: async () => {
      await api.post('/api/paddock/livery-storage/cleanup-garage')
    },
    onSuccess: () => {
      setCleanupDialogOpen(false)
      toast.success('Garage 旧副本核验与释放任务已启动')
      void refetchCleanup()
    },
  })

  const warmupMutation = useMutation({
    mutationFn: async () => {
      await api.post('/api/paddock/livery-storage/warmup')
    },
    onSuccess: () => {
      toast.success('全网多节点主动预热任务已启动')
      void refetchWarmup()
    },
  })

  const stats = data?.stats
  const r2UsedPct =
    stats && stats.free_tier_limit_bytes > 0
      ? Math.min(100, Math.round((stats.estimated_r2_bytes / stats.free_tier_limit_bytes) * 100))
      : 0

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>涂装存储与 CDN (Cloudflare R2)</SectionPageLayout.Title>
      <SectionPageLayout.Description>
        与头像/文档存储完全隔离：草稿暂存留在本地 Garage，仅正式发布写入 Cloudflare R2 私有桶；支持主域与 .aliv 分域热切、Type-A 防盗刷与安全两阶段迁徙。
      </SectionPageLayout.Description>
      <SectionPageLayout.Content>
        <div className='max-w-4xl space-y-6'>
          {/* 1. 现状概览 */}
          <Card>
            <CardHeader>
              <div className='flex flex-wrap items-center justify-between gap-2'>
                <div>
                  <CardTitle className='text-base'>当前涂装发布与分发状态</CardTitle>
                  <CardDescription>
                    预览图生效域：{data?.effective_preview_base || '服务端代理回退'} · .aliv 生效域：
                    {data?.effective_blob_base || '服务端代理回退'}
                  </CardDescription>
                </div>
                <Badge variant={data?.livery_storage_mode === 'r2' ? 'default' : 'secondary'}>
                  {data?.livery_storage_mode === 'r2'
                    ? 'R2 + CDN 模式已启用'
                    : '传统 OSS / Garage 模式'}
                </Badge>
              </div>
            </CardHeader>
            <CardContent className='space-y-3'>
              <div className='grid gap-3 text-sm sm:grid-cols-3'>
                <div className='rounded-lg border p-3'>
                  <div className='text-muted-foreground text-xs'>主包封面（R2 / 合计）</div>
                  <div className='mt-1 font-mono text-base font-semibold'>
                    {stats?.packs_r2 ?? 0} / {stats?.packs_total ?? 0}
                  </div>
                </div>
                <div className='rounded-lg border p-3'>
                  <div className='text-muted-foreground text-xs'>涂装槽位（R2 / 合计）</div>
                  <div className='mt-1 font-mono text-base font-semibold'>
                    {stats?.items_r2 ?? 0} / {stats?.items_total ?? 0}
                  </div>
                </div>
                <div className='rounded-lg border p-3'>
                  <div className='text-muted-foreground text-xs'>估算 R2 占用 vs 10 GB 免费额</div>
                  <div className='mt-1 font-mono text-base font-semibold'>
                    {formatBytes(stats?.estimated_r2_bytes ?? 0)} ({r2UsedPct}%)
                  </div>
                </div>
              </div>
              <Progress value={r2UsedPct} />
            </CardContent>
          </Card>

          {/* 2. R2 凭据与传输模式 */}
          <Card>
            <CardHeader>
              <CardTitle className='flex items-center gap-2 text-base'>
                <HardDrive className='size-4' />
                Cloudflare R2 私有桶凭据与链路通路
              </CardTitle>
              <CardDescription>
                使用专用涂装桶并关闭 r2.dev 公网访问；服务端写入仅用读写 Token，EdgeOne 回源使用独立只读 Token。
              </CardDescription>
            </CardHeader>
            <CardContent className='space-y-4'>
              <div className='grid gap-4 sm:grid-cols-2'>
                <div className='space-y-1.5'>
                  <Label>R2 S3 Endpoint</Label>
                  <Input
                    value={endpoint}
                    onChange={(e) => setEndpointDraft(e.target.value)}
                    placeholder='https://<account_id>.r2.cloudflarestorage.com'
                  />
                </div>
                <div className='space-y-1.5'>
                  <Label>Bucket 名称（建议 APAC 区域）</Label>
                  <Input
                    value={bucket}
                    onChange={(e) => setBucketDraft(e.target.value)}
                    placeholder='alamobile-liveries'
                  />
                </div>
              </div>

              <div className='grid gap-4 sm:grid-cols-2'>
                <div className='space-y-1.5'>
                  <Label>Access Key ID</Label>
                  <Input value={keyID} onChange={(e) => setKeyIDDraft(e.target.value)} />
                </div>
                <div className='space-y-1.5'>
                  <Label>
                    Secret Access Key{' '}
                    {data?.livery_r2_key_secret_set ? (
                      <Badge variant='secondary' className='ms-1 text-[10px]'>
                        已配置
                      </Badge>
                    ) : null}
                  </Label>
                  <PasswordInput
                    value={keySecret}
                    onChange={(e) => setKeySecret(e.target.value)}
                    placeholder={
                      data?.livery_r2_key_secret_set
                        ? '留空保持原 Secret 不变'
                        : '输入 R2 Secret Access Key'
                    }
                  />
                </div>
              </div>

              <div className='flex items-center justify-between rounded-lg border p-3'>
                <div>
                  <div className='text-sm font-medium'>经容器代理（mihomo）写入 R2</div>
                  <div className='text-muted-foreground text-xs'>
                    默认关闭（VPS 直连 R2 节省代理流量并带 3 次幂等重试）；直连跨境丢包时可免重启秒切代理。
                  </div>
                </div>
                <Switch checked={useProxy} onCheckedChange={setUseProxyDraft} />
              </div>

              <div className='flex items-center justify-between rounded-lg border p-3'>
                <div>
                  <div className='text-sm font-medium'>启用 R2 作为正式涂装存储模式</div>
                  <div className='text-muted-foreground text-xs'>
                    开启后：投稿草稿/实机图仍留本地 Garage；审核通过发布时严格 Fail-Closed 写入 R2（不双写 Garage）。
                  </div>
                </div>
                <Switch
                  checked={mode === 'r2'}
                  onCheckedChange={(checked) => setModeDraft(checked ? 'r2' : 'garage_oss')}
                />
              </div>
            </CardContent>
          </Card>

          {/* 3. CDN 热切域名与 Type-A 鉴权 */}
          <Card>
            <CardHeader>
              <CardTitle className='flex items-center gap-2 text-base'>
                <Globe className='size-4' />
                CDN 双域名热切与 .aliv 防盗刷鉴权
              </CardTitle>
              <CardDescription>
                改完域名 5 秒生效且无需新版客户端；两项均留空则自动安全退回服务端流式代理。
              </CardDescription>
            </CardHeader>
            <CardContent className='space-y-4'>
              <div className='grid gap-4 sm:grid-cols-2'>
                <div className='space-y-1.5'>
                  <Label>主力分发域名（封面 + 默认 .aliv）</Label>
                  <Input
                    value={publicBase}
                    onChange={(e) => setPublicBaseDraft(e.target.value)}
                    placeholder='https://livery.takotsubo.cloud'
                  />
                </div>
                <div className='space-y-1.5'>
                  <Label>.aliv 独立覆写域名（可选，留空继承主域）</Label>
                  <Input
                    value={blobBase}
                    onChange={(e) => setBlobBaseDraft(e.target.value)}
                    placeholder='https://livery-bak.takotsubo.cloud'
                  />
                </div>
              </div>

              <div className='grid gap-4 sm:grid-cols-3'>
                <div className='space-y-1.5 sm:col-span-1'>
                  <Label className='flex items-center gap-1'>
                    <ShieldCheck className='size-3.5' />
                    .aliv 302 鉴权模式
                  </Label>
                  <Select
                    value={authType}
                    onValueChange={(v) => setAuthTypeDraft(v ?? 'none')}
                  >
                    <SelectTrigger className='w-full'>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value='none'>不启用（EdgeOne 免费版选此项）</SelectItem>
                      <SelectItem value='tencent_type_a'>腾讯云 CDN Type-A (sign)</SelectItem>
                      <SelectItem value='aliyun_type_a'>阿里云 CDN Type-A (auth_key)</SelectItem>
                      <SelectItem value='doge_type_a'>多吉云融合 CDN Type-A (auth_key)</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
                <div className='space-y-1.5'>
                  <Label>参数名覆盖（可选）</Label>
                  <Input
                    value={authParam}
                    onChange={(e) => setAuthParamDraft(e.target.value)}
                    placeholder={authType === 'tencent_type_a' ? '默认 sign' : '默认 auth_key'}
                  />
                </div>
                <div className='space-y-1.5'>
                  <Label>有效时长 TTL（秒，30–86400）</Label>
                  <Input
                    type='number'
                    min={30}
                    max={86400}
                    value={authTTLStr}
                    onChange={(e) => setAuthTTLDraft(e.target.value)}
                  />
                </div>
              </div>

              {authType !== 'none' ? (
                <div className='space-y-1.5'>
                  <div className='flex items-center justify-between'>
                    <Label>
                      Type-A 鉴权密钥{' '}
                      {data?.livery_cdn_auth_key_set && !clearAuthKey ? (
                        <Badge variant='secondary' className='ms-1 text-[10px]'>
                          已配置
                        </Badge>
                      ) : null}
                    </Label>
                    {data?.livery_cdn_auth_key_set ? (
                      <Button
                        type='button'
                        size='sm'
                        variant='ghost'
                        className='h-6 px-2 text-xs'
                        onClick={() => {
                          setClearAuthKey(!clearAuthKey)
                          setAuthKey('')
                        }}
                      >
                        {clearAuthKey ? '撤销清空' : '清空原密钥'}
                      </Button>
                    ) : null}
                  </div>
                  <PasswordInput
                    disabled={clearAuthKey}
                    value={authKey}
                    onChange={(e) => setAuthKey(e.target.value)}
                    placeholder={
                      clearAuthKey
                        ? '保存后将清空密钥'
                        : data?.livery_cdn_auth_key_set
                          ? '留空保持原密钥不变'
                          : '输入与 CDN 控制台一致的 Type-A Primary Key'
                    }
                  />
                </div>
              ) : null}

              <div className='flex items-center justify-between rounded-lg border p-3'>
                <div>
                  <div className='text-sm font-medium'>发布自动预热与每 6 小时缩略图全网保活</div>
                  <div className='text-muted-foreground text-xs'>
                    开启后，审核上架/迁移新涂装会自动遍历全国 20+ 省网 EdgeOne VIP 预热全套；并每 6 小时巡检一次封面缩略图（HIT 时不消耗 R2 读取）。
                  </div>
                </div>
                <Switch checked={autoWarm} onCheckedChange={setAutoWarmDraft} />
              </div>

              <div className='space-y-3 rounded-lg border p-3'>
                <div>
                  <div className='text-sm font-medium'>下载流量配额与提额规则（每月 1 日 00:00 CST 自动刷新）</div>
                  <div className='text-muted-foreground text-xs'>
                    审核员自动享无限下载流量；普通用户按基础配额 + 每次含文件过审涂装贡献 + 赞助永久加成计算月度上限。
                  </div>
                </div>
                <div className='grid gap-4 sm:grid-cols-3'>
                  <div className='space-y-1.5'>
                    <Label>每月基础流量（MB）</Label>
                    <Input
                      type='number'
                      min={1}
                      max={102400}
                      value={baseQuotaMbStr}
                      onChange={(e) => setBaseQuotaMbDraft(e.target.value)}
                    />
                  </div>
                  <div className='space-y-1.5'>
                    <Label>每次贡献涂装加成（MB/月）</Label>
                    <Input
                      type='number'
                      min={0}
                      max={10240}
                      value={contribBonusMbStr}
                      onChange={(e) => setContribBonusMbDraft(e.target.value)}
                    />
                  </div>
                  <div className='space-y-1.5'>
                    <Label>每赞助 1 元加成（MB/月）</Label>
                    <Input
                      type='number'
                      min={0}
                      max={10240}
                      value={sponsorBonusMbStr}
                      onChange={(e) => setSponsorBonusMbDraft(e.target.value)}
                    />
                  </div>
                </div>
              </div>

              <div className='flex flex-wrap items-center gap-2 pt-2'>
                <Button disabled={saveMutation.isPending} onClick={() => saveMutation.mutate()}>
                  <Save className='mr-1.5 size-4' />
                  保存配置
                </Button>
                <Button
                  variant='outline'
                  disabled={testMutation.isPending || hasUnsaved}
                  onClick={() => testMutation.mutate()}
                >
                  <Activity className='mr-1.5 size-4' />
                  {testMutation.isPending
                    ? '双链路与 CDN 穿透自检中...'
                    : '全链路双路自检 (RTT + CDN 穿透)'}
                </Button>
                {hasUnsaved ? (
                  <span className='text-xs text-amber-600 dark:text-amber-400'>
                    有未保存修改，请先保存后再跑自检
                  </span>
                ) : null}
              </div>

              {testReport ? (
                <div className='bg-muted/40 space-y-2 rounded-lg border p-3'>
                  <div className='flex items-center justify-between text-xs'>
                    <span className='font-medium'>自检结果：{testReport.summary}</span>
                    {testReport.recommended_path !== 'none' ? (
                      <Badge variant='outline'>
                        建议通路：{testReport.recommended_path === 'proxy' ? '容器代理' : 'VPS 直连'}
                      </Badge>
                    ) : null}
                  </div>
                  <ProbeResultRow
                    label='VPS 直连 R2（读写删）'
                    configured={testReport.direct.configured}
                    ok={testReport.direct.ok}
                    detail={`${testReport.direct.rtt_ms} ms`}
                    error={testReport.direct.error}
                  />
                  <ProbeResultRow
                    label='容器代理（mihomo）写读 R2'
                    configured={testReport.proxy.configured}
                    ok={testReport.proxy.ok}
                    detail={`${testReport.proxy.rtt_ms} ms`}
                    error={testReport.proxy.error}
                  />
                  <ProbeResultRow
                    label='主力域 CDN 公网穿透回源（预览图路径）'
                    configured={testReport.preview_cdn.configured}
                    ok={testReport.preview_cdn.ok}
                    detail={`HTTP ${testReport.preview_cdn.http_status ?? '-'} · ${testReport.preview_cdn.rtt_ms} ms${testReport.preview_cdn.cache_header ? ` · ${testReport.preview_cdn.cache_header}` : ''}`}
                    error={testReport.preview_cdn.error}
                  />
                  <ProbeResultRow
                    label='.aliv 分域 / 鉴权 CDN 穿透回源'
                    configured={testReport.blob_cdn.configured}
                    ok={testReport.blob_cdn.ok}
                    detail={`HTTP ${testReport.blob_cdn.http_status ?? '-'} · ${testReport.blob_cdn.rtt_ms} ms${testReport.blob_cdn.signed ? ' · 已带 Type-A 签名' : ''}`}
                    error={testReport.blob_cdn.error}
                  />
                </div>
              ) : null}
            </CardContent>
          </Card>

          {/* 4. 全网多节点主动预热 & 安全两阶段迁徙 */}
          <LiveryTaskPanel
            title='全网 CDN 多边缘节点主动预热（20+ 省网 VIP）'
            description='通过 ECS 动态探测全国电信/联通/移动 EdgeOne 节点 VIP，限速低并发逐个拉热（256px 缩略图最优先，再拉 .aliv），让全国首个访客也直接命中边缘 HIT。'
            icon={<Zap className='size-4' />}
            status={warmupStatus}
            actionLabel='立即全网多节点预热'
            runningLabel='多节点预热中...'
            skippedLabel='已命中 HIT'
            disabled={data?.livery_storage_mode !== 'r2' || !data?.effective_preview_base}
            onTrigger={() => warmupMutation.mutate()}
          />

          <LiveryTaskPanel
            title='阶段一：存量已发布涂装迁移（OSS / Garage → R2）'
            description='严格只从旧后端读取并写入 R2，经 HeadObject 二次确认存在后逐行把数据库切换为 r2；绝不删除任何 OSS 与 Garage 旧文件。'
            icon={<CloudUpload className='size-4' />}
            status={migrateStatus}
            actionLabel='启动一键迁移（只增不删）'
            runningLabel='迁移运行中...'
            disabled={!data?.r2_configured || cleanupStatus?.running}
            onTrigger={() => migrateMutation.mutate()}
          />

          <LiveryTaskPanel
            title='阶段二：确认释放已迁 R2 的本地 Garage 旧副本'
            description='仅清理数据库已标为 r2 且实时经 R2 HeadObject 核验确实存在的正式文件；待审草稿与阿里云 OSS 备份绝不触碰。'
            icon={<Trash2 className='size-4 text-destructive' />}
            status={cleanupStatus}
            actionLabel='核验并释放 Garage 旧副本'
            runningLabel='核验清理中...'
            destructive
            disabled={!data?.r2_configured || migrateStatus?.running}
            onTrigger={() => setCleanupDialogOpen(true)}
          />
        </div>

        <AlertDialog open={cleanupDialogOpen} onOpenChange={setCleanupDialogOpen}>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>确认释放已迁移涂装的本地 Garage 副本？</AlertDialogTitle>
              <AlertDialogDescription>
                系统将仅删除数据库中已标记为 r2 且实时经过 R2 HeadObject 校验存在的正式封面/槽位文件，用于释放 VPS 磁盘。待审草稿与阿里云 OSS 上的旧文件均不受影响。建议在 R2 + CDN 稳定运行 1–2 周后再执行。
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>取消</AlertDialogCancel>
              <AlertDialogAction
                onClick={() => cleanupMutation.mutate()}
                disabled={cleanupMutation.isPending}
              >
                确认释放 Garage 副本
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
