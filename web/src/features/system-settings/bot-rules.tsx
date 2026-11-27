import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowDown, ArrowUp, Pencil, Plus, Save, Trash2 } from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'

import { Dialog } from '@/components/dialog'
import { SectionPageLayout } from '@/components/layout'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { api } from '@/lib/api'

interface RuleCondition {
  field: string
  op: string
  value: string
}

interface BotRule {
  id: string
  kind: 'reply' | 'broadcast'
  keyword: string
  match_mode?: string
  action: string
  conditions: RuleCondition[]
  match_all: boolean
  template: string
  gold_template: string
  fail_template: string
  invalid_code_template: string
  dup_openid_template: string
  no_identity_template: string
  no_user_template: string
  enabled: boolean
}

interface FailFieldMeta {
  key: keyof BotRule
  label: string
  placeholder: string
  default_value: string
}

interface ActionMeta {
  action: string
  label: string
  description: string
  match_mode: string
  keyword_hint: string
  placeholders: string[]
  fail_fields: FailFieldMeta[]
  chain_summary: string[]
}

const BROADCAST_CHIPS = ['{{paddock_name}}', '{{paddock_id}}', '{{at_me}}', '{{track}}', '{{lap}}', '{{version}}']

export function SettingsBotRulesPage() {
  const queryClient = useQueryClient()
  const [rulesDraft, setRulesDraft] = useState<BotRule[] | null>(null)
  const [editingIndex, setEditingIndex] = useState<number | null>(null)
  const [draft, setDraft] = useState<BotRule | null>(null)

  const { data, isLoading } = useQuery<{
    rules: BotRule[]
    action_metas: ActionMeta[]
  }>({
    queryKey: ['settings-rules'],
    queryFn: async () => {
      const res = await api.get('/api/paddock/settings/rules')
      return res.data?.data as { rules: BotRule[]; action_metas: ActionMeta[] }
    },
  })

  const rules = rulesDraft ?? data?.rules ?? []
  const metas = data?.action_metas ?? []
  const metaFor = (action: string) =>
    metas.find((m) => m.action === action) ?? metas[0]

  const saveMutation = useMutation({
    mutationFn: async (nextRules: BotRule[]) => {
      await api.put('/api/paddock/settings/rules', { rules: nextRules })
    },
    onSuccess: () => {
      toast.success('消息规则已保存（支持差异审计留痕）')
      setRulesDraft(null)
      void queryClient.invalidateQueries({ queryKey: ['settings-rules'] })
    },
  })

  const openEditor = (idx: number | null) => {
    if (idx === null) {
      setEditingIndex(-1)
      setDraft({
        id: `custom-${Date.now()}`,
        kind: 'reply',
        keyword: '',
        match_mode: 'contains',
        action: '',
        conditions: [],
        match_all: true,
        template: '',
        gold_template: '',
        fail_template: '',
        invalid_code_template: '',
        dup_openid_template: '',
        no_identity_template: '',
        no_user_template: '',
        enabled: true,
      })
      return
    }
    setEditingIndex(idx)
    setDraft(structuredClone(rules[idx]))
  }

  const commitDraft = () => {
    if (!draft) return
    const normalized: BotRule =
      draft.kind === 'broadcast' ? { ...draft, action: '' } : draft
    const next = [...rules]
    if (editingIndex === -1) {
      next.push(normalized)
    } else if (editingIndex !== null) {
      next[editingIndex] = normalized
    }
    setRulesDraft(next)
    setEditingIndex(null)
    setDraft(null)
    saveMutation.mutate(next)
  }

  const moveRule = (idx: number, delta: -1 | 1) => {
    const target = idx + delta
    if (target < 0 || target >= rules.length) return
    const next = [...rules]
    const tmp = next[idx]
    next[idx] = next[target]
    next[target] = tmp
    setRulesDraft(next)
  }

  const currentMeta = draft ? metaFor(draft.action) : undefined

  return (
    <>
      <SectionPageLayout>
        <SectionPageLayout.Title>消息规则引擎</SectionPageLayout.Title>
        <SectionPageLayout.Description>
          QQ 与 Telegram 双平台共享同一套规则。所有内置动作与失败模板字段均由后端动作元数据驱动。
        </SectionPageLayout.Description>
        <SectionPageLayout.Actions>
          <div className='flex gap-2'>
            <Button variant='outline' size='sm' onClick={() => openEditor(null)}>
              <Plus className='mr-1.5 size-3.5' />
              新建规则
            </Button>
            <Button
              size='sm'
              disabled={saveMutation.isPending}
              onClick={() => saveMutation.mutate(rules)}
            >
              <Save className='mr-1.5 size-3.5' />
              保存全部规则
            </Button>
          </div>
        </SectionPageLayout.Actions>
        <SectionPageLayout.Content>
          <div className='max-w-4xl space-y-3'>
            {isLoading ? (
              <div className='text-muted-foreground py-8 text-sm'>加载规则列表...</div>
            ) : rules.length === 0 ? (
              <Card>
                <CardContent className='text-muted-foreground py-8 text-center text-sm'>
                  当前规则列表为空（不会回退默认规则），点击右上角新建规则。
                </CardContent>
              </Card>
            ) : (
              rules.map((rule, idx) => {
                const m = metaFor(rule.action)
                return (
                  <Card key={rule.id}>
                    <CardContent className='flex items-start justify-between gap-4 pt-5'>
                      <div className='min-w-0 flex-1 space-y-1.5'>
                        <div className='flex flex-wrap items-center gap-2'>
                          <Switch
                            checked={rule.enabled}
                            onCheckedChange={(v) => {
                              const next = [...rules]
                              next[idx] = { ...next[idx], enabled: v }
                              setRulesDraft(next)
                            }}
                          />
                          <Badge variant={rule.kind === 'broadcast' ? 'default' : 'secondary'}>
                            {rule.kind === 'broadcast' ? '主动播报' : '消息回复'}
                          </Badge>
                          {rule.kind === 'reply' ? (
                            <Badge variant='outline'>{m?.label || '普通回复'}</Badge>
                          ) : null}
                          <span className='font-medium'>{rule.keyword || rule.id}</span>
                        </div>
                        <p className='text-muted-foreground line-clamp-2 font-mono text-xs whitespace-pre-wrap'>
                          {rule.template}
                        </p>
                      </div>
                      <div className='flex shrink-0 items-center gap-1'>
                        <Button
                          variant='ghost'
                          size='icon'
                          disabled={idx === 0}
                          onClick={() => moveRule(idx, -1)}
                        >
                          <ArrowUp className='size-4' />
                        </Button>
                        <Button
                          variant='ghost'
                          size='icon'
                          disabled={idx === rules.length - 1}
                          onClick={() => moveRule(idx, 1)}
                        >
                          <ArrowDown className='size-4' />
                        </Button>
                        <Button variant='ghost' size='icon' onClick={() => openEditor(idx)}>
                          <Pencil className='size-4' />
                        </Button>
                        <Button
                          variant='ghost'
                          size='icon'
                          className='text-destructive hover:text-destructive'
                          onClick={() => setRulesDraft(rules.filter((_, i) => i !== idx))}
                        >
                          <Trash2 className='size-4' />
                        </Button>
                      </div>
                    </CardContent>
                  </Card>
                )
              })
            )}
          </div>
        </SectionPageLayout.Content>
      </SectionPageLayout>

      <Dialog
        open={!!draft}
        onOpenChange={(o) => !o && setDraft(null)}
        title={editingIndex === -1 ? '新建机器人规则' : `编辑规则 · ${draft?.id}`}
        description={
          draft?.kind === 'broadcast'
            ? '当全服纪录被刷新时触发主动群播报'
            : currentMeta?.description
        }
        footer={
          <>
            <Button variant='outline' onClick={() => setDraft(null)}>
              取消
            </Button>
            <Button onClick={commitDraft}>保存并应用</Button>
          </>
        }
      >
        {draft ? (
          <div className='space-y-4 py-2 text-sm'>
            <div className='grid gap-3 sm:grid-cols-2'>
              <div className='space-y-1.5'>
                <Label>规则类型</Label>
                <Select
                  value={draft.kind}
                  onValueChange={(v) =>
                    setDraft({
                      ...draft,
                      kind: (v ?? 'reply') as 'reply' | 'broadcast',
                      action: v === 'broadcast' ? '' : draft.action,
                    })
                  }
                >
                  <SelectTrigger><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value='reply'>消息回复 (reply)</SelectItem>
                    <SelectItem value='broadcast'>破纪录播报 (broadcast)</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              {draft.kind === 'reply' ? (
                <div className='space-y-1.5'>
                  <Label>内置动作</Label>
                  <Select
                    value={draft.action || '__plain__'}
                    onValueChange={(v) =>
                      setDraft({ ...draft, action: !v || v === '__plain__' ? '' : v })
                    }
                  >
                    <SelectTrigger><SelectValue /></SelectTrigger>
                    <SelectContent>
                      {metas.map((m) => (
                        <SelectItem key={m.action || '__plain__'} value={m.action || '__plain__'}>
                          {m.label}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              ) : null}
            </div>

            {draft.kind === 'reply' ? (
              <div className='space-y-1.5'>
                <Label>触发关键词</Label>
                <Input
                  value={draft.keyword}
                  onChange={(e) => setDraft({ ...draft, keyword: e.target.value })}
                  placeholder='输入触发词'
                />
                {currentMeta?.keyword_hint ? (
                  <p className='text-muted-foreground text-xs'>{currentMeta.keyword_hint}</p>
                ) : null}
              </div>
            ) : null}

            <div className='space-y-1.5'>
              <div className='flex items-center justify-between'>
                <Label>{draft.kind === 'broadcast' ? '标准播报文案模板' : '成功回复模板'}</Label>
                <div className='flex flex-wrap gap-1'>
                  {(draft.kind === 'broadcast'
                    ? BROADCAST_CHIPS
                    : currentMeta?.placeholders ?? []
                  ).map((chip) => (
                    <button
                      key={chip}
                      type='button'
                      className='bg-muted hover:bg-muted/80 rounded px-1.5 py-0.5 font-mono text-[11px]'
                      onClick={() => setDraft({ ...draft, template: draft.template + chip })}
                    >
                      {chip}
                    </button>
                  ))}
                </div>
              </div>
              <Textarea
                rows={4}
                value={draft.template}
                onChange={(e) => setDraft({ ...draft, template: e.target.value })}
                className='font-mono text-xs'
              />
            </div>

            {draft.kind === 'broadcast' ? (
              <div className='space-y-1.5'>
                <Label>零辅助金标播报模板（可选）</Label>
                <Textarea
                  rows={4}
                  value={draft.gold_template}
                  onChange={(e) => setDraft({ ...draft, gold_template: e.target.value })}
                  className='font-mono text-xs'
                />
              </div>
            ) : null}

            {draft.kind === 'reply' && currentMeta ? (
              <div className='space-y-3 rounded-lg border p-3'>
                <div className='text-xs font-medium'>失败与兜底模板</div>
                {currentMeta.fail_fields.map((ff) => (
                  <div key={ff.key} className='space-y-1'>
                    <Label className='text-xs'>{ff.label}</Label>
                    <Input
                      value={String(draft[ff.key] ?? '')}
                      placeholder={ff.default_value || ff.placeholder}
                      onChange={(e) => setDraft({ ...draft, [ff.key]: e.target.value })}
                      className='text-xs'
                    />
                  </div>
                ))}
              </div>
            ) : null}
          </div>
        ) : null}
      </Dialog>
    </>
  )
}
