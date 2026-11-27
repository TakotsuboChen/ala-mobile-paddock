import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Save } from 'lucide-react'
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
  group_names: Record<string, string>
}

export function SettingsQQBotPage() {
  const queryClient = useQueryClient()
  const [appIDDraft, setAppIDDraft] = useState<string | null>(null)
  const [appSecret, setAppSecret] = useState('')
  const [knownGroupsDraft, setKnownGroupsDraft] = useState<string[] | null>(null)
  const [broadcastGroupsDraft, setBroadcastGroupsDraft] = useState<string[] | null>(null)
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
  const groupNames = groupNamesDraft ?? data?.group_names ?? {}

  const saveMutation = useMutation({
    mutationFn: async () => {
      await api.put('/api/paddock/settings/qq', {
        bot_app_id: appID,
        bot_app_secret: appSecret,
        known_groups: knownGroups,
        broadcast_groups: broadcastGroups,
        group_names: groupNames,
      })
    },
    onSuccess: () => {
      toast.success('QQ Bot 配置已保存')
      setAppSecret('')
      setAppIDDraft(null)
      setKnownGroupsDraft(null)
      setBroadcastGroupsDraft(null)
      setGroupNamesDraft(null)
      void queryClient.invalidateQueries({ queryKey: ['settings-qq'] })
    },
  })

  const webhookURL =
    typeof window !== 'undefined' ? `${window.location.origin}/qq/webhook` : '/qq/webhook'

  const toggleBroadcast = (gid: string, checked: boolean) => {
    if (checked) {
      setBroadcastGroupsDraft(Array.from(new Set([...broadcastGroups, gid])))
    } else {
      setBroadcastGroupsDraft(broadcastGroups.filter((x) => x !== gid))
    }
  }

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>QQ 机器人设置</SectionPageLayout.Title>
      <SectionPageLayout.Description>
        配置 QQ 官方开放平台 Webhook AppID / Secret 与破纪录播报群列表（留空密钥保持原值不变）。
      </SectionPageLayout.Description>
      <SectionPageLayout.Content>
        <div className='max-w-3xl space-y-6'>
          <Card>
            <CardHeader>
              <CardTitle className='text-base'>开放平台凭据与回调</CardTitle>
              <CardDescription>Ed25519 验签及 op=13 验证自动启用</CardDescription>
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
                    value={appSecret}
                    onChange={(e) => setAppSecret(e.target.value)}
                    placeholder={data?.bot_secret_set ? '留空保持原 Secret 不变' : '输入 AppSecret'}
                  />
                </div>
              </div>
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className='text-base'>已知群与主动播报</CardTitle>
              <CardDescription>群内发消息时会自动发现登记，勾选的群会收到全服纪录播报</CardDescription>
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
                  knownGroups.map((gid) => (
                    <div key={gid} className='flex flex-col gap-2 p-3 sm:flex-row sm:items-center'>
                      <label className='flex flex-1 cursor-pointer items-center gap-2.5'>
                        <Checkbox
                          checked={broadcastGroups.includes(gid)}
                          onCheckedChange={(v) => toggleBroadcast(gid, v === true)}
                        />
                        <div>
                          <div className='text-sm font-medium'>{groupNames[gid] || gid}</div>
                          <div className='text-muted-foreground font-mono text-[11px]'>{gid}</div>
                        </div>
                      </label>
                      <Input
                        className='sm:w-56'
                        placeholder='备注群名（格式 名称|人数）'
                        value={groupNames[gid] || ''}
                        onChange={(e) =>
                          setGroupNamesDraft({ ...groupNames, [gid]: e.target.value })
                        }
                      />
                    </div>
                  ))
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
