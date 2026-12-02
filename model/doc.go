package model

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	MaxDocContentBytes = 2 * 1024 * 1024 // 2 MiB
	MaxDocTreeDepth    = 10

	DocNodeDoc    = "doc"
	DocNodeFolder = "folder"
)

var (
	// ErrDocSlugInvalid indicates an empty, malformed, or reserved document slug/path segment.
	ErrDocSlugInvalid = errors.New("文档路径标识（slug）仅支持小写字母、数字、连字符或下划线（1–100 字符），且不可为保留词")
	// ErrDocSlugConflict indicates a duplicate hierarchical full path under the same parent.
	ErrDocSlugConflict = errors.New("同一层级下已存在相同的路径标识（slug）")
	// ErrDocNodeTypeInvalid indicates an unsupported tree node type.
	ErrDocNodeTypeInvalid = errors.New("节点类型仅支持 doc（文档）或 folder（纯文件夹）")
	// ErrDocParentNotFound indicates the target parent_id does not exist.
	ErrDocParentNotFound = errors.New("指定的父级文档或文件夹不存在")
	// ErrDocCycle indicates an attempt to move a node under itself or one of its descendants.
	ErrDocCycle = errors.New("不能将节点移动到自身或其子孙节点下")
	// ErrDocDepthExceeded indicates nesting would exceed MaxDocTreeDepth.
	ErrDocDepthExceeded = errors.New("文档目录层级过深（最多支持 10 层）")
	// ErrDocHasChildren indicates deleting a non-empty parent node is forbidden.
	ErrDocHasChildren = errors.New("该节点下仍有子文档或子文件夹，请先移出或删除子项")

	docSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,99}$`)
	reservedSlugs  = map[string]struct{}{
		"new":     {},
		"edit":    {},
		"reorder": {},
		"manage":  {},
	}
	reservedRootSlugs = map[string]struct{}{
		"assets": {},
		"page":   {},
	}
)

// Doc represents a full documentation node (article or pure folder) stored in paddock_docs.
type Doc struct {
	ID          uuid.UUID  `json:"id"`
	ParentID    *uuid.UUID `json:"parent_id"`
	NodeType    string     `json:"node_type"`
	Slug        string     `json:"slug"`
	FullPath    string     `json:"full_path"`
	Title       string     `json:"title"`
	Summary     string     `json:"summary"`
	Content     string     `json:"content"`
	IsPublished bool       `json:"is_published"`
	SortOrder   int        `json:"sort_order"`
	CreatedBy   string     `json:"created_by"`
	UpdatedBy   string     `json:"updated_by"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// DocSummary represents lightweight document/folder metadata returned in directory listings.
type DocSummary struct {
	ID          uuid.UUID  `json:"id"`
	ParentID    *uuid.UUID `json:"parent_id"`
	NodeType    string     `json:"node_type"`
	Slug        string     `json:"slug"`
	FullPath    string     `json:"full_path"`
	Depth       int        `json:"depth"`
	Title       string     `json:"title"`
	Summary     string     `json:"summary"`
	IsPublished bool       `json:"is_published"`
	SortOrder   int        `json:"sort_order"`
	CreatedBy   string     `json:"created_by"`
	UpdatedBy   string     `json:"updated_by"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// OptionalParentID distinguishes between an omitted JSON parent_id field, explicit null (root), and a parent UUID.
type OptionalParentID struct {
	Set   bool
	Value *uuid.UUID
}

// UnmarshalJSON parses omitted vs null/empty vs UUID parent_id values cleanly.
func (o *OptionalParentID) UnmarshalJSON(data []byte) error {
	o.Set = true
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		o.Value = nil
		return nil
	}
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		o.Value = nil
		return nil
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return err
	}
	o.Value = &id
	return nil
}

// CreateDocInput specifies fields for creating a new document or pure folder node.
type CreateDocInput struct {
	ParentID    *uuid.UUID
	NodeType    string
	Slug        string
	Title       string
	Summary     string
	Content     string
	IsPublished bool
	SortOrder   *int
	Author      string
}

// UpdateDocInput specifies partial/full fields for updating an existing document or folder node.
type UpdateDocInput struct {
	ParentID    OptionalParentID
	Slug        *string
	Title       *string
	Summary     *string
	Content     *string
	IsPublished *bool
	SortOrder   *int
	UpdatedBy   string
}

// NormalizeDocSlug trims, lowercases, and validates a single URL-safe document slug segment.
func NormalizeDocSlug(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if !docSlugPattern.MatchString(s) {
		return "", ErrDocSlugInvalid
	}
	if _, reserved := reservedSlugs[s]; reserved {
		return "", ErrDocSlugInvalid
	}
	return s, nil
}

func validateNodeSlugForParent(raw string, parentID *uuid.UUID) (string, error) {
	s, err := NormalizeDocSlug(raw)
	if err != nil {
		return "", err
	}
	if parentID == nil {
		if _, reserved := reservedRootSlugs[s]; reserved {
			return "", ErrDocSlugInvalid
		}
	}
	return s, nil
}

// NormalizeDocPath validates and normalizes a slash-separated hierarchical documentation path.
func NormalizeDocPath(raw string) (string, error) {
	clean := strings.Trim(strings.TrimSpace(raw), "/")
	if clean == "" {
		return "", ErrDocSlugInvalid
	}
	parts := strings.Split(clean, "/")
	if len(parts) > MaxDocTreeDepth {
		return "", ErrDocDepthExceeded
	}
	out := make([]string, 0, len(parts))
	for i, seg := range parts {
		var norm string
		var err error
		if i == 0 {
			norm, err = validateNodeSlugForParent(seg, nil)
		} else {
			norm, err = NormalizeDocSlug(seg)
		}
		if err != nil {
			return "", err
		}
		out = append(out, norm)
	}
	return strings.Join(out, "/"), nil
}

// NormalizeDocNodeType validates and defaults the node_type field ("doc" or "folder").
func NormalizeDocNodeType(raw string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(raw))
	if t == "" {
		return DocNodeDoc, nil
	}
	if t == DocNodeDoc || t == DocNodeFolder {
		return t, nil
	}
	return "", ErrDocNodeTypeInvalid
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}

func pathDepth(fullPath string) int {
	if fullPath == "" {
		return 0
	}
	return strings.Count(fullPath, "/") + 1
}

// ListDocs returns tree-ordered document and folder metadata.
// When publishedOnly is true, unpublished branches (including children of draft parents)
// and pure folders containing no published readable document are pruned automatically.
func ListDocs(ctx context.Context, pool *pgxpool.Pool, publishedOnly bool) ([]DocSummary, error) {
	rows, err := pool.Query(ctx, `
		SELECT id, parent_id, node_type, slug, full_path, title, summary, is_published, sort_order,
		       created_by, updated_by, created_at, updated_at
		FROM paddock_docs
		ORDER BY sort_order ASC, created_at ASC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	childrenMap := make(map[uuid.UUID][]DocSummary)
	for rows.Next() {
		var d DocSummary
		if err := rows.Scan(
			&d.ID, &d.ParentID, &d.NodeType, &d.Slug, &d.FullPath, &d.Title, &d.Summary,
			&d.IsPublished, &d.SortOrder, &d.CreatedBy, &d.UpdatedBy, &d.CreatedAt, &d.UpdatedAt,
		); err != nil {
			return nil, err
		}
		parentKey := uuid.Nil
		if d.ParentID != nil {
			parentKey = *d.ParentID
		}
		childrenMap[parentKey] = append(childrenMap[parentKey], d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for parentKey, list := range childrenMap {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].SortOrder != list[j].SortOrder {
				return list[i].SortOrder < list[j].SortOrder
			}
			if !list[i].CreatedAt.Equal(list[j].CreatedAt) {
				return list[i].CreatedAt.Before(list[j].CreatedAt)
			}
			return list[i].ID.String() < list[j].ID.String()
		})
		childrenMap[parentKey] = list
	}

	var walk func(parentKey uuid.UUID, depth int) ([]DocSummary, bool)
	walk = func(parentKey uuid.UUID, depth int) ([]DocSummary, bool) {
		children := childrenMap[parentKey]
		result := make([]DocSummary, 0, len(children))
		hasAnyDoc := false

		for _, node := range children {
			if publishedOnly && !node.IsPublished {
				continue
			}

			subItems, subHasDoc := walk(node.ID, depth+1)
			isReadableDoc := node.NodeType != DocNodeFolder
			if publishedOnly && !isReadableDoc && !subHasDoc {
				continue
			}

			node.Depth = depth
			result = append(result, node)
			result = append(result, subItems...)
			if isReadableDoc || subHasDoc {
				hasAnyDoc = true
			}
		}

		return result, hasAnyDoc
	}

	ordered, _ := walk(uuid.Nil, 0)
	return ordered, nil
}

// GetDocByFullPath fetches a full document by its hierarchical path.
// When publishedOnly is true, pure folders, draft documents, or documents under any draft ancestor yield pgx.ErrNoRows.
func GetDocByFullPath(ctx context.Context, pool *pgxpool.Pool, fullPath string, publishedOnly bool) (*Doc, error) {
	rows, err := pool.Query(ctx, `
		WITH RECURSIVE ancestors AS (
			SELECT id, parent_id, node_type, slug, full_path, title, summary, content,
			       is_published, sort_order, created_by, updated_by, created_at, updated_at,
			       0 AS hop
			FROM paddock_docs
			WHERE full_path = $1
			UNION ALL
			SELECT p.id, p.parent_id, p.node_type, p.slug, p.full_path, p.title, p.summary, p.content,
			       p.is_published, p.sort_order, p.created_by, p.updated_by, p.created_at, p.updated_at,
			       a.hop + 1
			FROM paddock_docs p
			INNER JOIN ancestors a ON p.id = a.parent_id
		)
		SELECT id, parent_id, node_type, slug, full_path, title, summary, content,
		       is_published, sort_order, created_by, updated_by, created_at, updated_at
		FROM ancestors
		ORDER BY hop ASC
	`, fullPath)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var target *Doc
	for rows.Next() {
		var d Doc
		if err := rows.Scan(
			&d.ID, &d.ParentID, &d.NodeType, &d.Slug, &d.FullPath, &d.Title, &d.Summary, &d.Content,
			&d.IsPublished, &d.SortOrder, &d.CreatedBy, &d.UpdatedBy, &d.CreatedAt, &d.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if publishedOnly && !d.IsPublished {
			return nil, pgx.ErrNoRows
		}
		if target == nil {
			copyDoc := d
			target = &copyDoc
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if target == nil {
		return nil, pgx.ErrNoRows
	}
	if publishedOnly && target.NodeType == DocNodeFolder {
		return nil, pgx.ErrNoRows
	}
	return target, nil
}

// GetDocByID fetches a full node by UUID regardless of publish status or node_type.
func GetDocByID(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) (*Doc, error) {
	var d Doc
	err := pool.QueryRow(ctx, `
		SELECT id, parent_id, node_type, slug, full_path, title, summary, content,
		       is_published, sort_order, created_by, updated_by, created_at, updated_at
		FROM paddock_docs
		WHERE id = $1
	`, id).Scan(
		&d.ID, &d.ParentID, &d.NodeType, &d.Slug, &d.FullPath, &d.Title, &d.Summary, &d.Content,
		&d.IsPublished, &d.SortOrder, &d.CreatedBy, &d.UpdatedBy, &d.CreatedAt, &d.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// CreateDoc inserts a new document or folder node under optional parent_id and computes full_path.
func CreateDoc(ctx context.Context, pool *pgxpool.Pool, in CreateDocInput) (*Doc, error) {
	nodeType, err := NormalizeDocNodeType(in.NodeType)
	if err != nil {
		return nil, err
	}
	slug, err := validateNodeSlugForParent(in.Slug, in.ParentID)
	if err != nil {
		return nil, err
	}
	content := in.Content
	if nodeType == DocNodeFolder {
		content = ""
	}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	fullPath := slug
	if in.ParentID != nil {
		var parentPath string
		err := tx.QueryRow(ctx, `SELECT full_path FROM paddock_docs WHERE id = $1 FOR SHARE`, *in.ParentID).Scan(&parentPath)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, ErrDocParentNotFound
			}
			return nil, err
		}
		if pathDepth(parentPath) >= MaxDocTreeDepth {
			return nil, ErrDocDepthExceeded
		}
		fullPath = parentPath + "/" + slug
	}

	sortOrder := 0
	if in.SortOrder != nil {
		sortOrder = *in.SortOrder
	} else {
		var nextOrder int
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(MAX(sort_order), 0) + 10
			FROM paddock_docs
			WHERE parent_id IS NOT DISTINCT FROM $1
		`, in.ParentID).Scan(&nextOrder); err != nil {
			return nil, err
		}
		sortOrder = nextOrder
	}

	var d Doc
	err = tx.QueryRow(ctx, `
		INSERT INTO paddock_docs (
			id, parent_id, node_type, slug, full_path, title, summary, content,
			is_published, sort_order, created_by, updated_by
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $11)
		RETURNING id, parent_id, node_type, slug, full_path, title, summary, content,
		          is_published, sort_order, created_by, updated_by, created_at, updated_at
	`, id, in.ParentID, nodeType, slug, fullPath, in.Title, in.Summary, content, in.IsPublished, sortOrder, in.Author).Scan(
		&d.ID, &d.ParentID, &d.NodeType, &d.Slug, &d.FullPath, &d.Title, &d.Summary, &d.Content,
		&d.IsPublished, &d.SortOrder, &d.CreatedBy, &d.UpdatedBy, &d.CreatedAt, &d.UpdatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrDocSlugConflict
		}
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &d, nil
}

type lockedTreeNode struct {
	ID       uuid.UUID
	ParentID *uuid.UUID
	Slug     string
	FullPath string
}

// UpdateDoc updates metadata/content and safely handles parent_id / slug changes with cycle prevention
// and transactional cascading updates to all descendant full_path values.
func UpdateDoc(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, in UpdateDocInput) (*Doc, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock full tree metadata to enforce cycle-free moves and consistent full_path updates.
	treeRows, err := tx.Query(ctx, `
		SELECT id, parent_id, slug, full_path
		FROM paddock_docs
		FOR UPDATE
	`)
	if err != nil {
		return nil, err
	}

	nodesByID := make(map[uuid.UUID]lockedTreeNode)
	childrenMap := make(map[uuid.UUID][]uuid.UUID)
	for treeRows.Next() {
		var n lockedTreeNode
		if err := treeRows.Scan(&n.ID, &n.ParentID, &n.Slug, &n.FullPath); err != nil {
			treeRows.Close()
			return nil, err
		}
		nodesByID[n.ID] = n
		if n.ParentID != nil {
			childrenMap[*n.ParentID] = append(childrenMap[*n.ParentID], n.ID)
		}
	}
	if err := treeRows.Err(); err != nil {
		treeRows.Close()
		return nil, err
	}
	treeRows.Close()

	if _, ok := nodesByID[id]; !ok {
		return nil, pgx.ErrNoRows
	}

	var existing Doc
	err = tx.QueryRow(ctx, `
		SELECT id, parent_id, node_type, slug, full_path, title, summary, content,
		       is_published, sort_order, created_by, updated_by, created_at, updated_at
		FROM paddock_docs
		WHERE id = $1
	`, id).Scan(
		&existing.ID, &existing.ParentID, &existing.NodeType, &existing.Slug, &existing.FullPath,
		&existing.Title, &existing.Summary, &existing.Content, &existing.IsPublished, &existing.SortOrder,
		&existing.CreatedBy, &existing.UpdatedBy, &existing.CreatedAt, &existing.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	newParentID := existing.ParentID
	parentChanged := false
	if in.ParentID.Set {
		newParentID = in.ParentID.Value
		oldStr := ""
		if existing.ParentID != nil {
			oldStr = existing.ParentID.String()
		}
		newStr := ""
		if newParentID != nil {
			newStr = newParentID.String()
		}
		parentChanged = oldStr != newStr
	}

	var parentDepth int
	var parentPath string
	if newParentID != nil {
		if *newParentID == id {
			return nil, ErrDocCycle
		}
		parentNode, exists := nodesByID[*newParentID]
		if !exists {
			return nil, ErrDocParentNotFound
		}
		parentPath = parentNode.FullPath
		parentDepth = pathDepth(parentPath)

		// Detect cycles by walking ancestors of newParentID.
		cur := newParentID
		visited := 0
		for cur != nil {
			if *cur == id {
				return nil, ErrDocCycle
			}
			visited++
			if visited > MaxDocTreeDepth+2 {
				return nil, ErrDocCycle
			}
			anc, ok := nodesByID[*cur]
			if !ok {
				break
			}
			cur = anc.ParentID
		}

		// Ensure target depth + subtree height stays within MaxDocTreeDepth.
		var subtreeHeight func(nodeID uuid.UUID) int
		subtreeHeight = func(nodeID uuid.UUID) int {
			best := 1
			for _, childID := range childrenMap[nodeID] {
				h := 1 + subtreeHeight(childID)
				if h > best {
					best = h
				}
			}
			return best
		}
		if parentDepth+subtreeHeight(id) > MaxDocTreeDepth {
			return nil, ErrDocDepthExceeded
		}
	}

	newSlug := existing.Slug
	if in.Slug != nil {
		newSlug = *in.Slug
	}
	normalizedSlug, err := validateNodeSlugForParent(newSlug, newParentID)
	if err != nil {
		return nil, err
	}

	newFullPath := normalizedSlug
	if newParentID != nil {
		newFullPath = parentPath + "/" + normalizedSlug
	}

	title := existing.Title
	if in.Title != nil {
		title = strings.TrimSpace(*in.Title)
	}
	summary := existing.Summary
	if in.Summary != nil {
		summary = strings.TrimSpace(*in.Summary)
	}
	content := existing.Content
	if existing.NodeType == DocNodeFolder {
		content = ""
	} else if in.Content != nil {
		content = *in.Content
	}
	isPublished := existing.IsPublished
	if in.IsPublished != nil {
		isPublished = *in.IsPublished
	}

	sortOrder := existing.SortOrder
	if in.SortOrder != nil {
		sortOrder = *in.SortOrder
	} else if parentChanged {
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(MAX(sort_order), 0) + 10
			FROM paddock_docs
			WHERE parent_id IS NOT DISTINCT FROM $1
		`, newParentID).Scan(&sortOrder); err != nil {
			return nil, err
		}
	}

	var d Doc
	err = tx.QueryRow(ctx, `
		UPDATE paddock_docs
		SET parent_id = $2,
		    slug = $3,
		    full_path = $4,
		    title = $5,
		    summary = $6,
		    content = $7,
		    is_published = $8,
		    sort_order = $9,
		    updated_by = $10,
		    updated_at = now()
		WHERE id = $1
		RETURNING id, parent_id, node_type, slug, full_path, title, summary, content,
		          is_published, sort_order, created_by, updated_by, created_at, updated_at
	`, id, newParentID, normalizedSlug, newFullPath, title, summary, content, isPublished, sortOrder, in.UpdatedBy).Scan(
		&d.ID, &d.ParentID, &d.NodeType, &d.Slug, &d.FullPath, &d.Title, &d.Summary, &d.Content,
		&d.IsPublished, &d.SortOrder, &d.CreatedBy, &d.UpdatedBy, &d.CreatedAt, &d.UpdatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrDocSlugConflict
		}
		return nil, err
	}

	if newFullPath != existing.FullPath {
		type pathUpdate struct {
			id       uuid.UUID
			fullPath string
		}
		queue := make([]pathUpdate, 0)
		for _, childID := range childrenMap[id] {
			child := nodesByID[childID]
			queue = append(queue, pathUpdate{
				id:       childID,
				fullPath: newFullPath + "/" + child.Slug,
			})
		}
		for idx := 0; idx < len(queue); idx++ {
			cur := queue[idx]
			if _, err := tx.Exec(ctx, `
				UPDATE paddock_docs
				SET full_path = $2
				WHERE id = $1
			`, cur.id, cur.fullPath); err != nil {
				if isUniqueViolation(err) {
					return nil, ErrDocSlugConflict
				}
				return nil, err
			}
			for _, childID := range childrenMap[cur.id] {
				child := nodesByID[childID]
				queue = append(queue, pathUpdate{
					id:       childID,
					fullPath: cur.fullPath + "/" + child.Slug,
				})
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		if isUniqueViolation(err) {
			return nil, ErrDocSlugConflict
		}
		return nil, err
	}
	return &d, nil
}

// DeleteDoc removes an empty document or folder node by UUID.
// If any child document or subfolder references this node, ErrDocHasChildren is returned.
func DeleteDoc(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) error {
	var hasChildren bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paddock_docs WHERE parent_id = $1)`, id).Scan(&hasChildren); err != nil {
		return err
	}
	if hasChildren {
		return ErrDocHasChildren
	}

	tag, err := pool.Exec(ctx, `DELETE FROM paddock_docs WHERE id = $1`, id)
	if err != nil {
		if isForeignKeyViolation(err) {
			return ErrDocHasChildren
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

// ReorderDocs assigns sequential sort_order (10, 20, ...) according to orderedIDs inside one transaction.
func ReorderDocs(ctx context.Context, pool *pgxpool.Pool, orderedIDs []uuid.UUID) error {
	if len(orderedIDs) == 0 {
		return nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for i, id := range orderedIDs {
		if _, err := tx.Exec(ctx, `UPDATE paddock_docs SET sort_order = $2 WHERE id = $1`, id, (i+1)*10); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
