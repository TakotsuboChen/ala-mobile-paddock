import type { TopNavLink } from '../types'

export const defaultTopNavLinks: TopNavLink[] = [
  { title: '围场主页', href: '/', requiresAuth: false },
  { title: '公共文档', href: '/docs', requiresAuth: false },
  { title: '控制台', href: '/dashboard/overview', requiresAuth: true },
  { title: '车手管理', href: '/users', requiresAuth: true },
  { title: '成绩管理', href: '/laps', requiresAuth: true },
  { title: '涂装管理', href: '/liveries-manage', requiresAuth: true },
  { title: '文档管理', href: '/docs-manage', requiresAuth: true },
  { title: '日志中心', href: '/logs', requiresAuth: true },
]
