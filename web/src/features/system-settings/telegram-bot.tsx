import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { CheckCircle2, Save, Send, Users } from 'lucide-react'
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
  chat_names: Record<string, string>
}

export function SettingsTelegramBotPage() {
  const queryClient = useQueryClient()
  const [token, setToken] = useState('')
  const [secret, setSecret] = useState('')
  const [knownChatsDraft, setKnownChatsDraft] = useState<string[] | null>(null)
  const [broadcastChatsDraft, setBroadcastChatsDraft] = useState<string[] | null>(null)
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
  const chatNames = chatNamesDraft ?? data?.chat_names ?? {}

  const saveMutation = useMutation({
    mutationFn: async () => {
      await api.put('/api/paddock/settings/telegram', {
        tg_bot_token: token,
        tg_webhook_secret: secret,
        known_chats: knownChats,
        broadcast_chats: broadcastChats,
        chat_names: chatNames,
      })
    },
    onSuccess: () => {
      toast.success('Telegram Bot 配置已保存')
      setToken('')
      setSecret('')
      setKnownChatsDraft(null)
      setBroadcastChatsDraft(null)
      setChatNamesDraft(null)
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

  const toggleBroadcast = (cid: string, checked: boolean) => {
    if (checked) {
      setBroadcastChatsDraft(Array.from(new Set([...broadcastChats, cid])))
    } else {
      setBroadcastChatsDraft(broadcastChats.filter((x) => x !== cid))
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
            <CardHeader>
              <CardTitle className='text-base'>群组广播目标</CardTitle>
              <CardDescription>群内发送任何消息后自动登记 chat_id 与群名</CardDescription>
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
                  knownChats.map((cid) => (
                    <div key={cid} className='flex flex-col gap-2 p-3 sm:flex-row sm:items-center'>
                      <label className='flex flex-1 cursor-pointer items-center gap-2.5'>
                        <Checkbox
                          checked={broadcastChats.includes(cid)}
                          onCheckedChange={(v) => toggleBroadcast(cid, v === true)}
                        />
                        <div>
                          <div className='text-sm font-medium'>{chatNames[cid] || cid}</div>
                          <div className='text-muted-foreground font-mono text-[11px]'>{cid}</div>
                        </div>
                      </label>
                      <Input
                        className='sm:w-56'
                        placeholder='备注群名称'
                        value={chatNames[cid] || ''}
                        onChange={(e) =>
                          setChatNamesDraft({ ...chatNames, [cid]: e.target.value })
                        }
                      />
                    </div>
                  ))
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
