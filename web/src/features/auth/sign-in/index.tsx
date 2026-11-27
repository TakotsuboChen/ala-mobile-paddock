import { zodResolver } from '@hookform/resolvers/zod'
import { Link, useNavigate, useSearch } from '@tanstack/react-router'
import { Loader2, LogIn } from 'lucide-react'
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { toast } from 'sonner'
import { z } from 'zod'

import { PasswordInput } from '@/components/password-input'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { loginAdmin } from '@/features/auth/api'
import { useSystemConfig } from '@/hooks/use-system-config'

const signInSchema = z.object({
  username: z.string().min(1, '请输入管理员用户名'),
  password: z.string().min(1, '请输入密码'),
})

export function SignIn() {
  const navigate = useNavigate()
  const search = useSearch({ strict: false }) as { redirect?: string }
  const { systemName, logo, version, loading } = useSystemConfig()
  const [submitting, setSubmitting] = useState(false)

  const form = useForm<z.infer<typeof signInSchema>>({
    resolver: zodResolver(signInSchema),
    defaultValues: {
      username: '',
      password: '',
    },
  })

  async function onSubmit(values: z.infer<typeof signInSchema>) {
    setSubmitting(true)
    try {
      await loginAdmin(values.username.trim(), values.password)
      toast.success('登录成功')
      const target = search?.redirect
      if (target && target.startsWith('/') && !target.startsWith('/sign-in')) {
        window.location.assign(target)
      } else {
        await navigate({ to: '/dashboard/overview', replace: true })
      }
    } catch (err) {
      const message =
        (err as { response?: { data?: { message?: string } } })?.response?.data?.message ||
        (err instanceof Error ? err.message : '用户名或密码错误')
      toast.error(message)
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <div className='relative grid min-h-svh max-w-none'>
      <Link
        to='/'
        className='absolute top-4 left-4 z-10 flex items-center gap-2 transition-opacity hover:opacity-80 sm:top-8 sm:left-8'
      >
        <div className='relative size-8'>
          {loading ? (
            <Skeleton className='absolute inset-0 rounded-full' />
          ) : (
            <img
              src={logo}
              alt={systemName}
              className='size-8 rounded-full object-cover'
            />
          )}
        </div>
        {loading ? (
          <Skeleton className='h-6 w-24' />
        ) : (
          <h1 className='text-xl font-medium'>{systemName}</h1>
        )}
      </Link>

      <div className='container flex items-center justify-center pt-16 sm:pt-0'>
        <div className='mx-auto flex w-full flex-col justify-center space-y-2 px-4 py-8 sm:w-[460px] sm:p-8'>
          <Card className='gap-4'>
            <CardHeader>
              <CardTitle className='text-lg tracking-tight'>
                登录围场控制台
              </CardTitle>
              <CardDescription>
                使用现有的 Paddock 管理员凭据登录（服务端 v{version}）
              </CardDescription>
            </CardHeader>
            <CardContent>
              <Form {...form}>
                <form
                  onSubmit={form.handleSubmit(onSubmit)}
                  className='grid gap-4'
                >
                  <FormField
                    control={form.control}
                    name='username'
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>管理员用户名</FormLabel>
                        <FormControl>
                          <Input
                            placeholder='例如 Takotsubo'
                            autoComplete='username'
                            {...field}
                          />
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />
                  <FormField
                    control={form.control}
                    name='password'
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>密码</FormLabel>
                        <FormControl>
                          <PasswordInput
                            placeholder='请输入管理员密码'
                            autoComplete='current-password'
                            {...field}
                          />
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />
                  <Button type='submit' className='mt-2 w-full' disabled={submitting}>
                    {submitting ? (
                      <Loader2 className='mr-2 size-4 animate-spin' />
                    ) : (
                      <LogIn className='mr-2 size-4' />
                    )}
                    登录
                  </Button>
                </form>
              </Form>
            </CardContent>
          </Card>
        </div>
      </div>
    </div>
  )
}
