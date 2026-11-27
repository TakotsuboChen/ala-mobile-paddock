import { useMutation } from '@tanstack/react-query'
import { KeyRound, Save } from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'

import { SectionPageLayout } from '@/components/layout'
import { PasswordInput } from '@/components/password-input'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { applyAuthBundle, api, isAuthBundle } from '@/lib/api'
import { useAuthStore } from '@/stores/auth-store'

export function ProfilePage() {
  const user = useAuthStore((s) => s.auth.user)
  const [username, setUsername] = useState(user?.username || '')
  const [displayName, setDisplayName] = useState(user?.display_name || user?.username || '')
  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')

  const saveProfileMutation = useMutation({
    mutationFn: async () => {
      const res = await api.put('/api/user/self', {
        username,
        display_name: displayName,
      })
      if (isAuthBundle(res.data?.data)) {
        applyAuthBundle(res.data.data, true)
      }
    },
    onSuccess: () => {
      toast.success('管理员资料已更新')
    },
  })

  const changePasswordMutation = useMutation({
    mutationFn: async () => {
      const res = await api.put('/api/user/self', {
        current_password: currentPassword,
        new_password: newPassword,
      })
      if (isAuthBundle(res.data?.data)) {
        applyAuthBundle(res.data.data, true)
      }
    },
    onSuccess: () => {
      toast.success('管理员密码已更新，其余设备会话已自动吊销')
      setCurrentPassword('')
      setNewPassword('')
    },
  })

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>管理员资料</SectionPageLayout.Title>
      <SectionPageLayout.Description>
        修改当前登录管理员（{user?.username}）的登录用户名、显示名称与密码。
      </SectionPageLayout.Description>
      <SectionPageLayout.Content>
        <div className='grid max-w-3xl gap-6'>
          <Card>
            <CardHeader>
              <CardTitle className='text-base'>基本凭据</CardTitle>
              <CardDescription>更新登录用户名会同步刷新当前会话凭据</CardDescription>
            </CardHeader>
            <CardContent className='space-y-4'>
              <div className='space-y-1.5'>
                <Label>登录用户名</Label>
                <Input value={username} onChange={(e) => setUsername(e.target.value)} />
              </div>
              <div className='space-y-1.5'>
                <Label>显示名称</Label>
                <Input value={displayName} onChange={(e) => setDisplayName(e.target.value)} />
              </div>
              <Button
                disabled={saveProfileMutation.isPending || !username.trim()}
                onClick={() => saveProfileMutation.mutate()}
              >
                <Save className='mr-1.5 size-4' />
                保存资料
              </Button>
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className='text-base'>修改管理员密码</CardTitle>
              <CardDescription>
                使用 Argon2id 哈希存储，变更后会保留当前会话并踢出其他所有活跃会话
              </CardDescription>
            </CardHeader>
            <CardContent className='space-y-4'>
              <div className='space-y-1.5'>
                <Label>当前密码</Label>
                <PasswordInput
                  value={currentPassword}
                  onChange={(e) => setCurrentPassword(e.target.value)}
                />
              </div>
              <div className='space-y-1.5'>
                <Label>新密码（至少 6 位）</Label>
                <PasswordInput
                  value={newPassword}
                  onChange={(e) => setNewPassword(e.target.value)}
                />
              </div>
              <Button
                disabled={changePasswordMutation.isPending || !currentPassword || newPassword.length < 6}
                onClick={() => changePasswordMutation.mutate()}
              >
                <KeyRound className='mr-1.5 size-4' />
                更新密码
              </Button>
            </CardContent>
          </Card>
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
