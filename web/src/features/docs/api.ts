import axios from 'axios'

import { api } from '@/lib/api'

export type DocNodeType = 'doc' | 'folder'

export interface DocSummary {
  id: string
  parent_id: string | null
  node_type: DocNodeType
  slug: string
  full_path: string
  depth: number
  title: string
  summary: string
  is_published: boolean
  sort_order: number
  created_by: string
  updated_by: string
  created_at: string
  updated_at: string
}

export interface DocDetail extends DocSummary {
  content: string
}

export interface DocAsset {
  id: string
  object_key: string
  filename: string
  content_type: string
  size_bytes: number
  sha256: string
  storage_backend: string
  public_url: string
  uploaded_by: string
  created_at: string
  is_image?: boolean
}

export interface SaveDocPayload {
  parent_id?: string | null
  node_type?: DocNodeType
  slug: string
  title: string
  summary: string
  content: string
  is_published: boolean
  sort_order?: number
}

export function normalizeClientDocPath(rawPath: string): string {
  return rawPath
    .split('/')
    .map((s) => s.trim())
    .filter(Boolean)
    .join('/')
}

export function encodeDocPathSegments(fullPath: string): string {
  return normalizeClientDocPath(fullPath)
    .split('/')
    .map((seg) => encodeURIComponent(seg))
    .join('/')
}

export async function fetchPublicDocsList(): Promise<DocSummary[]> {
  const res = await axios.get('/api/public/docs')
  return (res.data?.data?.items as DocSummary[]) ?? []
}

export async function fetchPublicDoc(docPath: string): Promise<DocDetail> {
  const encoded = encodeDocPathSegments(docPath)
  const res = await axios.get(`/api/public/docs/page/${encoded}`)
  return res.data?.data as DocDetail
}

export async function fetchAdminDocsList(): Promise<DocSummary[]> {
  const res = await api.get('/api/paddock/docs')
  return (res.data?.data?.items as DocSummary[]) ?? []
}

export async function fetchAdminDoc(idOrSlug: string): Promise<DocDetail> {
  const res = await api.get(`/api/paddock/docs/${encodeURIComponent(idOrSlug)}`)
  return res.data?.data as DocDetail
}

export async function createAdminDoc(payload: SaveDocPayload): Promise<DocDetail> {
  const res = await api.post('/api/paddock/docs', payload)
  return res.data?.data as DocDetail
}

export async function updateAdminDoc(
  id: string,
  payload: Partial<SaveDocPayload>
): Promise<DocDetail> {
  const res = await api.put(`/api/paddock/docs/${encodeURIComponent(id)}`, payload)
  return res.data?.data as DocDetail
}

export async function deleteAdminDoc(id: string): Promise<void> {
  await api.delete(`/api/paddock/docs/${encodeURIComponent(id)}`)
}

export async function reorderAdminDocs(ids: string[]): Promise<void> {
  await api.post('/api/paddock/docs/reorder', { ids })
}

export async function uploadDocAsset(file: File): Promise<DocAsset> {
  const form = new FormData()
  form.append('file', file)
  const res = await api.post('/api/paddock/docs/assets', form)
  return res.data?.data as DocAsset
}

export async function fetchAdminDocAssets(): Promise<DocAsset[]> {
  const res = await api.get('/api/paddock/docs/assets')
  return (res.data?.data?.items as DocAsset[]) ?? []
}

export async function deleteAdminDocAsset(id: string): Promise<void> {
  await api.delete(`/api/paddock/docs/assets/${encodeURIComponent(id)}`)
}

export function formatAssetSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`
}

export function buildAssetMarkdownRef(asset: DocAsset): string {
  const isImage =
    asset.is_image ?? asset.content_type.toLowerCase().startsWith('image/')
  if (isImage) {
    return `![${asset.filename}](${asset.public_url})`
  }
  return `[${asset.filename} (${formatAssetSize(asset.size_bytes)})](${asset.public_url})`
}

export function generateSlugFromTitle(title: string, fallbackPrefix = 'doc'): string {
  const ascii = title
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 64)
  if (ascii && !['new', 'edit', 'reorder', 'manage', 'assets', 'page'].includes(ascii)) {
    return ascii
  }
  return `${fallbackPrefix}-${Date.now().toString(36).slice(-5)}`
}

export const STARTER_DOC_TEMPLATE = `# 围场服务文档示例

欢迎使用 **Ala Mobile Paddock** 公共文档系统。本页面支持所见即所得富文本编辑与 Markdown 源码视图自由切换。

## 核心特性清单

- [x] **GitHub 风格扩展（GFM）**：支持表格、任务列表、~~删除线~~ 与自动链接
- [x] **代码语法高亮**：支持 Go、TypeScript、Bash、SQL、JSON 等主流语言
- [x] **数学公式（KaTeX）**：支持行内公式 $E = mc^2$ 与块级公式
- [x] **Mermaid 图表**：直接在 Markdown 中绘制架构图与流程图

## 积分公式参考

单条有效最快圈的得分 $P$ 计算如下（其中 $N$ 为该维度总参赛车手数，$r$ 为当前排名）：

$$
P = \\operatorname{round}\\left(\\frac{N - r}{N} \\times 100\\right)
$$

## 状态说明表

| 字段 | 含义 | 可见范围 |
|---|---|---|
| \`is_published = true\` | 已发布文档 | 所有访客可见 |
| \`is_published = false\` | 草稿文档 | 仅控制台管理列表可见（隐藏该分支） |

## 数据流转示意（Mermaid）

\`\`\`mermaid
flowchart LR
  A[模块客户端] -->|上传圈速| B[Paddock 服务端]
  B --> C[(PostgreSQL)]
  B -->|破纪录播报| D[QQ / Telegram 群]
\`\`\`

## 示例接口调用

\`\`\`bash
curl -fsSL https://paddock.takotsubo.cloud/v1/health
\`\`\`
`
