import type { DocSummary } from '../api'

export interface DocTreeNode extends DocSummary {
  children: DocTreeNode[]
}

export interface ParentSelectOption {
  id: string
  label: string
  fullPath: string
  nodeType: 'doc' | 'folder'
  depth: number
}

/**
 * Builds a nested tree from flat DFS/sorted summary items while keeping sibling order intact.
 */
export function buildDocTree(items: DocSummary[]): DocTreeNode[] {
  const byId = new Map<string, DocTreeNode>()
  for (const item of items) {
    byId.set(item.id, { ...item, children: [] })
  }

  const roots: DocTreeNode[] = []
  for (const item of items) {
    const node = byId.get(item.id)
    if (!node) continue
    if (item.parent_id && byId.has(item.parent_id)) {
      byId.get(item.parent_id)!.children.push(node)
    } else {
      roots.push(node)
    }
  }
  return roots
}

/**
 * Returns readable document leaves/branches (`node_type === 'doc'`) in DFS pre-order.
 * Pure folders are omitted so visitor landing and Prev/Next jump directly between articles.
 */
export function flattenReadableDocs(nodes: DocTreeNode[]): DocTreeNode[] {
  const out: DocTreeNode[] = []
  const walk = (list: DocTreeNode[]) => {
    for (const node of list) {
      if (node.node_type !== 'folder') {
        out.push(node)
      }
      if (node.children.length > 0) {
        walk(node.children)
      }
    }
  }
  walk(nodes)
  return out
}

/**
 * Returns all tree nodes flattened in DFS pre-order for admin table rendering.
 */
export function flattenAllNodes(
  nodes: DocTreeNode[],
  collapsedIds?: Set<string>
): DocTreeNode[] {
  const out: DocTreeNode[] = []
  const walk = (list: DocTreeNode[]) => {
    for (const node of list) {
      out.push(node)
      if (node.children.length > 0 && !collapsedIds?.has(node.id)) {
        walk(node.children)
      }
    }
  }
  walk(nodes)
  return out
}

/**
 * Filters a doc tree by search query, keeping matching nodes and any ancestors
 * required to display matching descendants.
 */
export function filterDocTree(nodes: DocTreeNode[], rawQuery: string): DocTreeNode[] {
  const q = rawQuery.trim().toLowerCase()
  if (!q) return nodes

  const walk = (list: DocTreeNode[]): DocTreeNode[] => {
    const matched: DocTreeNode[] = []
    for (const node of list) {
      const selfMatches =
        node.title.toLowerCase().includes(q) ||
        node.slug.toLowerCase().includes(q) ||
        node.full_path.toLowerCase().includes(q) ||
        node.summary.toLowerCase().includes(q)

      const filteredChildren = walk(node.children)
      if (selfMatches || filteredChildren.length > 0) {
        matched.push({
          ...node,
          children: selfMatches && filteredChildren.length === 0 ? node.children : filteredChildren,
        })
      }
    }
    return matched
  }

  return walk(nodes)
}

export function findNodeByPath(nodes: DocTreeNode[], fullPath: string): DocTreeNode | null {
  for (const node of nodes) {
    if (node.full_path === fullPath) return node
    const found = findNodeByPath(node.children, fullPath)
    if (found) return found
  }
  return null
}

/**
 * Returns the ancestor chain (root -> direct parent) leading to `fullPath`.
 */
export function findAncestorsByPath(nodes: DocTreeNode[], fullPath: string): DocTreeNode[] {
  const path: DocTreeNode[] = []
  const walk = (list: DocTreeNode[]): boolean => {
    for (const node of list) {
      if (node.full_path === fullPath) {
        return true
      }
      if (node.children.length > 0) {
        path.push(node)
        if (walk(node.children)) return true
        path.pop()
      }
    }
    return false
  }
  walk(nodes)
  return path
}

/**
 * Collects selectable parent nodes for create/move controls, excluding `excludeId` and its descendants.
 */
export function buildParentOptions(
  nodes: DocTreeNode[],
  excludeId?: string | null
): ParentSelectOption[] {
  const options: ParentSelectOption[] = []
  const walk = (list: DocTreeNode[], depth: number) => {
    for (const node of list) {
      if (excludeId && node.id === excludeId) {
        continue
      }
      const prefix = depth > 0 ? `${'　'.repeat(depth)}└ ` : ''
      const icon = node.node_type === 'folder' ? '📁 ' : '📄 '
      options.push({
        id: node.id,
        label: `${prefix}${icon}${node.title} (/${node.full_path})`,
        fullPath: node.full_path,
        nodeType: node.node_type,
        depth,
      })
      if (node.children.length > 0) {
        walk(node.children, depth + 1)
      }
    }
  }
  walk(nodes, 0)
  return options
}
