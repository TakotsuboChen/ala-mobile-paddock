import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ImageOff, Save, Upload } from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'

import { SectionPageLayout } from '@/components/layout'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { api } from '@/lib/api'

interface SiteSettingsData {
  site_title: string
  has_logo: boolean
  logo_preview: string
}

export function SettingsSitePage() {
  const queryClient = useQueryClient()
  const [titleDraft, setTitleDraft] = useState<string | null>(null)
  const [logoDataURL, setLogoDataURL] = useState('')
  const [clearLogo, setClearLogo] = useState(false)

  const { data } = useQuery<SiteSettingsData>({
    queryKey: ['settings-site'],
    queryFn: async () => {
      const res = await api.get('/api/paddock/settings/site')
      return res.data?.data as SiteSettingsData
    },
  })

  const title = titleDraft ?? data?.site_title ?? '围场'

  const saveMutation = useMutation({
    mutationFn: async () => {
      await api.put('/api/paddock/settings/site', {
        site_title: title,
        site_logo: logoDataURL || undefined,
        clear_logo: clearLogo,
      })
    },
    onSuccess: () => {
      toast.success('站点与品牌设置已保存')
      setTitleDraft(null)
      setLogoDataURL('')
      setClearLogo(false)
      void queryClient.invalidateQueries({ queryKey: ['settings-site'] })
      void queryClient.invalidateQueries({ queryKey: ['system-status'] })
    },
  })

  const handleFileChange = (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    if (!file) return
    if (file.size > 256 * 1024) {
      toast.error('Logo 大小不能超过 256 KB')
      return
    }
    const reader = new FileReader()
    reader.onload = () => {
      if (typeof reader.result === 'string') {
        setLogoDataURL(reader.result)
        setClearLogo(false)
      }
    }
    reader.readAsDataURL(file)
  }

  let previewSrc = data?.logo_preview || '/api/public/logo'
  if (clearLogo) {
    previewSrc = '/api/public/logo?clear=1'
  } else if (logoDataURL) {
    previewSrc = logoDataURL
  }

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>站点与品牌</SectionPageLayout.Title>
      <SectionPageLayout.Description>
        自定义网页标题（品牌名称）与浏览器标签页 Favicon 图标（最大 256KB，支持 PNG / JPG / WebP / SVG）。
      </SectionPageLayout.Description>
      <SectionPageLayout.Content>
        <Card className='max-w-2xl'>
          <CardHeader>
            <CardTitle className='text-base'>品牌信息</CardTitle>
            <CardDescription>与原数据库 configs.site_title / site_logo 实时同步</CardDescription>
          </CardHeader>
          <CardContent className='space-y-5'>
            <div className='space-y-2'>
              <Label>站点名称</Label>
              <Input
                value={title}
                onChange={(e) => setTitleDraft(e.target.value)}
                placeholder='例如 CAMDA'
              />
            </div>

            <div className='space-y-2'>
              <Label>站点 Logo</Label>
              <div className='flex items-center gap-4'>
                <img
                  src={previewSrc}
                  alt='站点 Logo'
                  className='bg-muted h-16 min-w-16 max-w-52 rounded-xl border object-contain px-3 py-2'
                />
                <div className='flex flex-wrap gap-2'>
                  <Button variant='outline' size='sm' render={<label className='cursor-pointer' />}>
                    <Upload className='mr-1.5 size-3.5' />
                    上传图片 (≤256KB)
                    <input
                      type='file'
                      accept='image/png,image/jpeg,image/webp,image/svg+xml'
                      className='hidden'
                      onChange={handleFileChange}
                    />
                  </Button>
                  <Button
                    variant='ghost'
                    size='sm'
                    onClick={() => {
                      setClearLogo(true)
                      setLogoDataURL('')
                    }}
                  >
                    <ImageOff className='mr-1.5 size-3.5' />
                    恢复默认图标
                  </Button>
                </div>
              </div>
            </div>

            <Button disabled={saveMutation.isPending} onClick={() => saveMutation.mutate()}>
              <Save className='mr-1.5 size-4' />
              保存设置
            </Button>
          </CardContent>
        </Card>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
