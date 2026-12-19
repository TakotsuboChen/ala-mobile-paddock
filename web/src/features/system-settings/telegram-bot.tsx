import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { CheckCircle2, RefreshCw, Save, Send, Users } from 'lucide-react'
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

interface TGSettingsData {
  token_set: boolean
  secret_set: boolean
  known_chats: string[]
  broadcast_chats: string[]
  welcome_chats: string[]
  chat_names: Record<string, string>
}

function formatChatLabel(raw: string | undefined, fallback: string): { name: string; count: string | null } {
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

export function SettingsTelegramBotPage() {
  const queryClient = useQueryClient()
  const [token, setToken] = useState('')
  const [secret, setSecret] = useState('')
  const [knownChatsDraft, setKnownChatsDraft] = useState<string[] | null>(null)
  const [broadcastChatsDraft, setBroadcastChatsDraft] = useState<string[] | null>(null)
  const [welcomeChatsDraft, setWelcomeChatsDraft] = useState<string[] | null>(null)
  const [chatNamesDraft, setChatNamesDraft] = useState<Record<string, string> | null>(null)
  const [manualChat, setManualChat] = useState('')
  const [webhookURLInput, setWebhookURLInput] = useState(() =>
    typeof window !== 'undefined' ? `${window.location.origin}/tg/webhook` : ''
  )
  const [statusInfo, setStatusInfo] = useState<unknown>(null)

  const { data } = useQuery<TGSettingsData>({
    queryKey: ['settings-tg'],
    queryFn: async () => {
      const res = await api.get('/api/paddock/settings/telegram')
      return res.data?.data as TGSettingsData
    },
  })

  const knownChats = knownChatsDraft ?? data?.known_chats ?? []
  const broadcastChats = broadcastChatsDraft ?? data?.broadcast_chats ?? []
  const welcomeChats = welcomeChatsDraft ?? data?.welcome_chats ?? []
  const chatNames = chatNamesDraft ?? data?.chat_names ?? {}

  const saveMutation = useMutation({
    mutationFn: async () => {
      await api.put('/api/paddock/settings/telegram', {
        tg_bot_token: token,
        tg_webhook_secret: secret,
        known_chats: knownChats,
        broadcast_chats: broadcastChats,
        welcome_chats: welcomeChats,
        chat_names: chatNames,
      })
    },
    onSuccess: () => {
      toast.success('Telegram Bot 配置已保存')
      setToken('')
      setSecret('')
      setKnownChatsDraft(null)
      setBroadcastChatsDraft(null)
      setWelcomeChatsDraft(null)
      setChatNamesDraft(null)
      void queryClient.invalidateQueries({ queryKey: ['settings-tg'] })
    },
  })

  const refreshChatsMutation = useMutation({
    mutationFn: async () => {
      const res = await api.post('/api/paddock/settings/telegram/refresh-chats')
      return res.data?.data as { chat_names: Record<string, string>; errors: Record<string, string> }
    },
    onSuccess: (res) => {
      setChatNamesDraft(res.chat_names ?? {})
      const errCount = Object.keys(res.errors ?? {}).length
      if (errCount > 0) {
        toast.warning(`已刷新群信息，${errCount} 个群获取失败`)
      } else {
        toast.success('已刷新全部 Telegram 群名称与人数')
      }
      void queryClient.invalidateQueries({ queryKey: ['settings-tg'] })
    },
  })

  const checkMutation = useMutation({
    mutationFn: async () => {
      const res = await api.post('/api/paddock/settings/telegram/check')
      return res.data?.data
    },
    onSuccess: (d) => {
      setStatusInfo(d)
      toast.success('Telegram API 状态检测成功')
    },
  })

  const setWebhookMutation = useMutation({
    mutationFn: async () => {
      await api.post('/api/paddock/settings/telegram/set-webhook', {
        webhook_url: webhookURLInput,
      })
    },
    onSuccess: () => {
      toast.success('已向 Telegram 注册 Webhook URL')
      void checkMutation.mutate()
    },
  })

  const backfillMutation = useMutation({
    mutationFn: async () => {
      const res = await api.post('/api/paddock/settings/telegram/backfill')
      return res.data?.data as { scanned: number; updated: number }
    },
    onSuccess: (d) => {
      toast.success(`存量 @username 补查完成：扫描 ${d.scanned} 人，更新 ${d.updated} 人`)
    },
  })

  const defaultWebhookURL =
    typeof window !== 'undefined' ? `${window.location.origin}/tg/webhook` : '/tg/webhook'

  const toggleChatFlag = (
    list: string[],
    setter: (next: string[]) => void,
    cid: string,
    checked: boolean,
  ) => {
    if (checked) {
      setter(Array.from(new Set([...list, cid])))
    } else {
      setter(list.filter((x) => x !== cid))
    }
  }

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>Telegram 机器人设置</SectionPageLayout.Title>
      <SectionPageLayout.Description>
        与 QQ 机器人共享同一规则引擎；配置 Bot Token、Webhook Secret、一键注册回调与存量 @username 补查。
      </SectionPageLayout.Description>
      <SectionPageLayout.Content>
        <div className='max-w-3xl space-y-6'>
          <Card>
            <CardHeader>
              <CardTitle className='text-base'>Bot 凭据与 Webhook 绑定</CardTitle>
              <CardDescription>
                出站请求遵循容器代理设置（HTTPS_PROXY / NO_PROXY）并自动切换超级群 migrate_to_chat_id
              </CardDescription>
            </CardHeader>
            <CardContent className='space-y-4'>
              <div className='space-y-1.5'>
                <Label>默认回调地址</Label>
                <div className='flex items-center gap-2'>
                  <Input readOnly value={defaultWebhookURL} className='font-mono text-xs' />
                  <CopyButton value={defaultWebhookURL} />
                </div>
              </div>
              <div className='grid gap-4 sm:grid-cols-2'>
                <div className='space-y-1.5'>
                  <Label>
                    Bot Token{' '}
                    {data?.token_set ? (
                      <Badge variant='secondary' className='ms-1 text-[10px]'>已配置</Badge>
                    ) : null}
                  </Label>
                  <PasswordInput
                    autoComplete='new-password'
                    name='tg_bot_token'
                    value={token}
                    onChange={(e) => setToken(e.target.value)}
                    placeholder={data?.token_set ? '留空保持原 Token 不变' : '123456:ABC...'}
                  />
                </div>
                <div className='space-y-1.5'>
                  <Label>
                    Webhook Secret Token{' '}
                    {data?.secret_set ? (
                      <Badge variant='secondary' className='ms-1 text-[10px]'>已配置</Badge>
                    ) : null}
                  </Label>
                  <PasswordInput
                    autoComplete='new-password'
                    name='tg_webhook_secret'
                    value={secret}
                    onChange={(e) => setSecret(e.target.value)}
                    placeholder={data?.secret_set ? '留空保持原 Secret 不变' : '用于验签 X-Telegram-Bot-Api-Secret-Token'}
                  />
                </div>
              </div>

              <div className='flex flex-wrap items-center gap-2 pt-1'>
                <Button variant='outline' size='sm' disabled={checkMutation.isPending} onClick={() => checkMutation.mutate()}>
                  <CheckCircle2 className='mr-1.5 size-3.5' />
                  检测 Bot & Webhook 状态
                </Button>
                <Button variant='outline' size='sm' disabled={backfillMutation.isPending} onClick={() => backfillMutation.mutate()}>
                  <Users className='mr-1.5 size-3.5' />
                  补查存量用户 @username
                </Button>
              </div>

              <div className='flex flex-col gap-2 rounded-lg border p-3 sm:flex-row'>
                <Input
                  value={webhookURLInput}
                  onChange={(e) => setWebhookURLInput(e.target.value)}
                  placeholder='https://paddock.example.com/tg/webhook'
                  className='font-mono text-xs'
                />
                <Button
                  variant='secondary'
                  disabled={setWebhookMutation.isPending}
                  onClick={() => setWebhookMutation.mutate()}
                >
                  <Send className='mr-1.5 size-3.5' />
                  一键注册 setWebhook
                </Button>
              </div>

              {statusInfo ? (
                <pre className='bg-muted max-h-56 overflow-auto rounded-lg p-3 font-mono text-xs'>
                  {JSON.stringify(statusInfo, null, 2)}
                </pre>
              ) : null}
            </CardContent>
          </Card>

          <Card>
            <CardHeader className='flex flex-row items-start justify-between gap-3 space-y-0'>
              <div>
                <CardTitle className='text-base'>群组广播与新人提醒目标</CardTitle>
                <CardDescription>分别勾选「账户/纪录播报」与「新人提醒」目标群（涂装审核提醒仅推送 QQ 群）</CardDescription>
              </div>
              <Button
                variant='outline'
                size='sm'
                disabled={refreshChatsMutation.isPending || knownChats.length === 0}
                onClick={() => refreshChatsMutation.mutate()}
              >
                <RefreshCw className={`mr-1.5 size-3.5 ${refreshChatsMutation.isPending ? 'animate-spin' : ''}`} />
                刷新群聊信息
              </Button>
            </CardHeader>
            <CardContent className='space-y-4'>
              <div className='flex gap-2'>
                <Input
                  value={manualChat}
                  onChange={(e) => setManualChat(e.target.value)}
                  placeholder='手动添加 Telegram chat_id（例如 -1001234567890）'
                  className='font-mono text-xs'
                />
                <Button
                  variant='outline'
                  onClick={() => {
                    const v = manualChat.trim()
                    if (!v) return
                    setKnownChatsDraft(Array.from(new Set([...knownChats, v])))
                    setManualChat('')
                  }}
                >
                  添加
                </Button>
              </div>

              <div className='divide-y rounded-lg border'>
                {knownChats.length === 0 ? (
                  <div className='text-muted-foreground p-4 text-center text-sm'>
                    暂无已知 Telegram 群组
                  </div>
                ) : (
                  knownChats.map((cid) => {
                    const parsed = formatChatLabel(chatNames[cid], cid)
                    return (
                      <div key={cid} className='space-y-2.5 p-3'>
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
                            <div className='text-muted-foreground font-mono text-[11px]'>{cid}</div>
                          </div>
                          <Input
                            className='sm:w-56'
                            placeholder='备注群名称（格式 名称|人数）'
                            value={chatNames[cid] || ''}
                            onChange={(e) =>
                              setChatNamesDraft({ ...chatNames, [cid]: e.target.value })
                            }
                          />
                        </div>
                        <div className='flex flex-wrap items-center gap-4 text-xs'>
                          <label className='flex cursor-pointer items-center gap-1.5'>
                            <Checkbox
                              checked={broadcastChats.includes(cid)}
                              onCheckedChange={(v) =>
                                toggleChatFlag(broadcastChats, setBroadcastChatsDraft, cid, v === true)
                              }
                            />
                            <span>账户/纪录播报</span>
                          </label>
                          <label className='flex cursor-pointer items-center gap-1.5'>
                            <Checkbox
                              checked={welcomeChats.includes(cid)}
                              onCheckedChange={(v) =>
                                toggleChatFlag(welcomeChats, setWelcomeChatsDraft, cid, v === true)
                              }
                            />
                            <span>新人提醒</span>
                          </label>
                        </div>
                      </div>
                    )
                  })
                )}
              </div>

              <Button disabled={saveMutation.isPending} onClick={() => saveMutation.mutate()}>
                <Save className='mr-1.5 size-4' />
                保存 Telegram 设置
              </Button>
            </CardContent>
          </Card>
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
