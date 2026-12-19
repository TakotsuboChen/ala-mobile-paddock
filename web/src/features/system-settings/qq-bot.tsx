import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { RefreshCw, Save } from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'

import { CopyButton } from '@/components/copy-button'
import { SectionPageLayout } from '@/components/layout'
import { PasswordInput } from '@/components/password-input'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { api } from '@/lib/api'

interface QQSettingsData {
  bot_app_id: string
  bot_secret_set: boolean
  known_groups: string[]
  broadcast_groups: string[]
  welcome_groups: string[]
  audit_groups: string[]
  group_names: Record<string, string>
}

function formatGroupLabel(raw: string | undefined, fallback: string): { name: string; count: string | null } {
  if (!raw?.trim()) return { name: fallback, count: null }
  const idx = raw.lastIndexOf('|')
  if (idx > 0) {
    const cnt = raw.slice(idx + 1).trim()
    if (/^\d+$/.test(cnt)) {
      return { name: raw.slice(0, idx).trim() || fallback, count: cnt }
    }
  }
  return { name: raw.trim(), count: null }
}

export function SettingsQQBotPage() {
  const queryClient = useQueryClient()
  const [appIDDraft, setAppIDDraft] = useState<string | null>(null)
  const [appSecret, setAppSecret] = useState('')
  const [knownGroupsDraft, setKnownGroupsDraft] = useState<string[] | null>(null)
  const [broadcastGroupsDraft, setBroadcastGroupsDraft] = useState<string[] | null>(null)
  const [welcomeGroupsDraft, setWelcomeGroupsDraft] = useState<string[] | null>(null)
  const [auditGroupsDraft, setAuditGroupsDraft] = useState<string[] | null>(null)
  const [groupNamesDraft, setGroupNamesDraft] = useState<Record<string, string> | null>(null)
  const [manualGroup, setManualGroup] = useState('')

  const { data } = useQuery<QQSettingsData>({
    queryKey: ['settings-qq'],
    queryFn: async () => {
      const res = await api.get('/api/paddock/settings/qq')
      return res.data?.data as QQSettingsData
    },
  })

  const appID = appIDDraft ?? data?.bot_app_id ?? ''
  const knownGroups = knownGroupsDraft ?? data?.known_groups ?? []
  const broadcastGroups = broadcastGroupsDraft ?? data?.broadcast_groups ?? []
  const welcomeGroups = welcomeGroupsDraft ?? data?.welcome_groups ?? []
  const auditGroups = auditGroupsDraft ?? data?.audit_groups ?? []
  const groupNames = groupNamesDraft ?? data?.group_names ?? {}

  const saveMutation = useMutation({
    mutationFn: async () => {
      await api.put('/api/paddock/settings/qq', {
        bot_app_id: appID,
        bot_app_secret: appSecret,
        known_groups: knownGroups,
        broadcast_groups: broadcastGroups,
        welcome_groups: welcomeGroups,
        audit_groups: auditGroups,
        group_names: groupNames,
      })
    },
    onSuccess: () => {
      toast.success('QQ Bot 配置已保存')
      setAppSecret('')
      setAppIDDraft(null)
      setKnownGroupsDraft(null)
      setBroadcastGroupsDraft(null)
      setWelcomeGroupsDraft(null)
      setAuditGroupsDraft(null)
      setGroupNamesDraft(null)
      void queryClient.invalidateQueries({ queryKey: ['settings-qq'] })
    },
  })

  const refreshMutation = useMutation({
    mutationFn: async () => {
      const res = await api.post('/api/paddock/settings/qq/refresh-groups')
      return res.data?.data as { group_names: Record<string, string>; errors: Record<string, string> }
    },
    onSuccess: (res) => {
      setGroupNamesDraft(res.group_names ?? {})
      const errCount = Object.keys(res.errors ?? {}).length
      if (errCount > 0) {
        toast.warning(`已刷新群信息，${errCount} 个群获取失败`)
      } else {
        toast.success('已刷新全部 QQ 群名称与人数')
      }
      void queryClient.invalidateQueries({ queryKey: ['settings-qq'] })
    },
  })

  const webhookURL =
    typeof window !== 'undefined' ? `${window.location.origin}/qq/webhook` : '/qq/webhook'

  const toggleGroupFlag = (
    list: string[],
    setter: (next: string[]) => void,
    gid: string,
    checked: boolean,
  ) => {
    if (checked) {
      setter(Array.from(new Set([...list, gid])))
    } else {
      setter(list.filter((x) => x !== gid))
    }
  }

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>QQ 机器人设置</SectionPageLayout.Title>
      <SectionPageLayout.Description>
        配置 QQ 官方开放平台 Webhook AppID / Secret 与三类独立通知目标群（留空密钥保持原值不变）。
      </SectionPageLayout.Description>
      <SectionPageLayout.Content>
        <div className='max-w-3xl space-y-6'>
          <Card>
            <CardHeader>
              <CardTitle className='text-base'>开放平台凭据与回调</CardTitle>
              <CardDescription>Ed25519 验签、op=13 验证及 GROUP_MEMBER_ADD 新人入群事件</CardDescription>
            </CardHeader>
            <CardContent className='space-y-4'>
              <div className='space-y-1.5'>
                <Label>Webhook URL</Label>
                <div className='flex items-center gap-2'>
                  <Input readOnly value={webhookURL} className='font-mono text-xs' />
                  <CopyButton value={webhookURL} />
                </div>
              </div>
              <div className='grid gap-4 sm:grid-cols-2'>
                <div className='space-y-1.5'>
                  <Label>Bot AppID</Label>
                  <Input value={appID} onChange={(e) => setAppIDDraft(e.target.value)} />
                </div>
                <div className='space-y-1.5'>
                  <Label>
                    Bot AppSecret{' '}
                    {data?.bot_secret_set ? (
                      <Badge variant='secondary' className='ms-1 text-[10px]'>已配置</Badge>
                    ) : null}
                  </Label>
                  <PasswordInput
                    autoComplete='new-password'
                    name='qq_bot_app_secret'
                    value={appSecret}
                    onChange={(e) => setAppSecret(e.target.value)}
                    placeholder={data?.bot_secret_set ? '留空保持原 Secret 不变' : '输入 AppSecret'}
                  />
                </div>
              </div>
            </CardContent>
          </Card>

          <Card>
            <CardHeader className='flex flex-row items-start justify-between gap-3 space-y-0'>
              <div>
                <CardTitle className='text-base'>已知群与分流目标</CardTitle>
                <CardDescription>
                  分别勾选「账户/纪录播报」「新人提醒」「涂装审核提醒」目标群
                </CardDescription>
              </div>
              <Button
                variant='outline'
                size='sm'
                disabled={refreshMutation.isPending || knownGroups.length === 0}
                onClick={() => refreshMutation.mutate()}
              >
                <RefreshCw className={`mr-1.5 size-3.5 ${refreshMutation.isPending ? 'animate-spin' : ''}`} />
                刷新群聊信息
              </Button>
            </CardHeader>
            <CardContent className='space-y-4'>
              <div className='flex gap-2'>
                <Input
                  value={manualGroup}
                  onChange={(e) => setManualGroup(e.target.value)}
                  placeholder='手动添加 group_openid...'
                  className='font-mono text-xs'
                />
                <Button
                  variant='outline'
                  onClick={() => {
                    const v = manualGroup.trim()
                    if (!v) return
                    setKnownGroupsDraft(Array.from(new Set([...knownGroups, v])))
                    setManualGroup('')
                  }}
                >
                  添加
                </Button>
              </div>

              <div className='divide-y rounded-lg border'>
                {knownGroups.length === 0 ? (
                  <div className='text-muted-foreground p-4 text-center text-sm'>
                    暂无已知 QQ 群
                  </div>
                ) : (
                  knownGroups.map((gid) => {
                    const parsed = formatGroupLabel(groupNames[gid], gid)
                    return (
                      <div key={gid} className='space-y-2.5 p-3'>
                        <div className='flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between'>
                          <div>
                            <div className='flex items-center gap-2 text-sm font-medium'>
                              <span>{parsed.name}</span>
                              {parsed.count ? (
                                <Badge variant='secondary' className='text-[10px]'>
                                  {parsed.count} 人
                                </Badge>
                              ) : null}
                            </div>
                            <div className='text-muted-foreground font-mono text-[11px]'>{gid}</div>
                          </div>
                          <Input
                            className='sm:w-56'
                            placeholder='备注群名（格式 名称|人数）'
                            value={groupNames[gid] || ''}
                            onChange={(e) =>
                              setGroupNamesDraft({ ...groupNames, [gid]: e.target.value })
                            }
                          />
                        </div>
                        <div className='flex flex-wrap items-center gap-4 text-xs'>
                          <label className='flex cursor-pointer items-center gap-1.5'>
                            <Checkbox
                              checked={broadcastGroups.includes(gid)}
                              onCheckedChange={(v) =>
                                toggleGroupFlag(broadcastGroups, setBroadcastGroupsDraft, gid, v === true)
                              }
                            />
                            <span>账户/纪录播报</span>
                          </label>
                          <label className='flex cursor-pointer items-center gap-1.5'>
                            <Checkbox
                              checked={welcomeGroups.includes(gid)}
                              onCheckedChange={(v) =>
                                toggleGroupFlag(welcomeGroups, setWelcomeGroupsDraft, gid, v === true)
                              }
                            />
                            <span>新人提醒</span>
                          </label>
                          <label className='flex cursor-pointer items-center gap-1.5'>
                            <Checkbox
                              checked={auditGroups.includes(gid)}
                              onCheckedChange={(v) =>
                                toggleGroupFlag(auditGroups, setAuditGroupsDraft, gid, v === true)
                              }
                            />
                            <span>涂装审核提醒</span>
                          </label>
                        </div>
                      </div>
                    )
                  })
                )}
              </div>

              <Button disabled={saveMutation.isPending} onClick={() => saveMutation.mutate()}>
                <Save className='mr-1.5 size-4' />
                保存 QQ Bot 设置
              </Button>
            </CardContent>
          </Card>
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
