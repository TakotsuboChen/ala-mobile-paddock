package model

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrDocInlineBinaryDisallowed indicates non-plaintext data: URI payloads embedded in Markdown.
var ErrDocInlineBinaryDisallowed = errors.New("正文中禁止嵌入 data: URI 二进制或 Base64 资源，纯文本以外的媒体与附件请上传至 S3 存储")

// DocAsset tracks a binary/media file stored in Garage S3 or Aliyun OSS for docs.
type DocAsset struct {
	ID             uuid.UUID `json:"id"`
	ObjectKey      string    `json:"object_key"`
	Filename       string    `json:"filename"`
	ContentType    string    `json:"content_type"`
	SizeBytes      int64     `json:"size_bytes"`
	SHA256         string    `json:"sha256"`
	StorageBackend string    `json:"storage_backend"`
	PublicURL      string    `json:"public_url"`
	UploadedBy     string    `json:"uploaded_by"`
	CreatedAt      time.Time `json:"created_at"`
}

var (
	inlineCodeSpanRe = regexp.MustCompile("`[^`]*`")
	markdownDataURI  = regexp.MustCompile(`(?i)(?:\]\(\s*<?\s*data:|(?:src|href)\s*=\s*["']?\s*data:|^\s*\[[^\]]+\]:\s*<?\s*data:)`)
)

// ValidateMarkdownPureTextOnly rejects inline data: URI binary/base64 payloads outside fenced code blocks.
func ValidateMarkdownPureTextOnly(content string) error {
	if !strings.Contains(strings.ToLower(content), "data:") {
		return nil
	}
	lines := strings.Split(content, "\n")
	var fenceChar byte
	var fenceLen int
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			ch := trimmed[0]
			cnt := 0
			for cnt < len(trimmed) && trimmed[cnt] == ch {
				cnt++
			}
			if cnt >= 3 {
				if fenceChar == 0 {
					fenceChar = ch
					fenceLen = cnt
					continue
				}
				if fenceChar == ch && cnt >= fenceLen && strings.TrimSpace(trimmed[cnt:]) == "" {
					fenceChar = 0
					fenceLen = 0
					continue
				}
			}
		}
		if fenceChar != 0 {
			continue
		}
		stripped := inlineCodeSpanRe.ReplaceAllString(line, "")
		if markdownDataURI.MatchString(stripped) {
			return ErrDocInlineBinaryDisallowed
		}
	}
	return nil
}

// CreateDocAsset persists S3/OSS asset metadata into paddock_doc_assets.
func CreateDocAsset(ctx context.Context, pool *pgxpool.Pool, in DocAsset) (*DocAsset, error) {
	if in.ID == uuid.Nil {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, err
		}
		in.ID = id
	}
	var out DocAsset
	err := pool.QueryRow(ctx, `
		INSERT INTO paddock_doc_assets (id, object_key, filename, content_type, size_bytes, sha256, storage_backend, public_url, uploaded_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id, object_key, filename, content_type, size_bytes, sha256, storage_backend, public_url, uploaded_by, created_at
	`, in.ID, in.ObjectKey, in.Filename, in.ContentType, in.SizeBytes, in.SHA256, in.StorageBackend, in.PublicURL, in.UploadedBy).Scan(
		&out.ID, &out.ObjectKey, &out.Filename, &out.ContentType, &out.SizeBytes,
		&out.SHA256, &out.StorageBackend, &out.PublicURL, &out.UploadedBy, &out.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// ListDocAssets returns uploaded S3 doc assets ordered newest first.
func ListDocAssets(ctx context.Context, pool *pgxpool.Pool) ([]DocAsset, error) {
	rows, err := pool.Query(ctx, `
		SELECT id, object_key, filename, content_type, size_bytes, sha256, storage_backend, public_url, uploaded_by, created_at
		FROM paddock_doc_assets
		ORDER BY created_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]DocAsset, 0)
	for rows.Next() {
		var a DocAsset
		if err := rows.Scan(
			&a.ID, &a.ObjectKey, &a.Filename, &a.ContentType, &a.SizeBytes,
			&a.SHA256, &a.StorageBackend, &a.PublicURL, &a.UploadedBy, &a.CreatedAt,
		); err != nil {
			return nil, err
		}
		items = append(items, a)
	}
	return items, rows.Err()
}

// GetDocAssetByID loads one asset record by UUID.
func GetDocAssetByID(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) (*DocAsset, error) {
	var a DocAsset
	err := pool.QueryRow(ctx, `
		SELECT id, object_key, filename, content_type, size_bytes, sha256, storage_backend, public_url, uploaded_by, created_at
		FROM paddock_doc_assets
		WHERE id = $1
	`, id).Scan(
		&a.ID, &a.ObjectKey, &a.Filename, &a.ContentType, &a.SizeBytes,
		&a.SHA256, &a.StorageBackend, &a.PublicURL, &a.UploadedBy, &a.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// GetDocAssetByKey loads one asset record by S3 object_key.
func GetDocAssetByKey(ctx context.Context, pool *pgxpool.Pool, key string) (*DocAsset, error) {
	var a DocAsset
	err := pool.QueryRow(ctx, `
		SELECT id, object_key, filename, content_type, size_bytes, sha256, storage_backend, public_url, uploaded_by, created_at
		FROM paddock_doc_assets
		WHERE object_key = $1
	`, key).Scan(
		&a.ID, &a.ObjectKey, &a.Filename, &a.ContentType, &a.SizeBytes,
		&a.SHA256, &a.StorageBackend, &a.PublicURL, &a.UploadedBy, &a.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// DeleteDocAsset removes an asset metadata record by UUID.
func DeleteDocAsset(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) (*DocAsset, error) {
	var a DocAsset
	err := pool.QueryRow(ctx, `
		DELETE FROM paddock_doc_assets
		WHERE id = $1
		RETURNING id, object_key, filename, content_type, size_bytes, sha256, storage_backend, public_url, uploaded_by, created_at
	`, id).Scan(
		&a.ID, &a.ObjectKey, &a.Filename, &a.ContentType, &a.SizeBytes,
		&a.SHA256, &a.StorageBackend, &a.PublicURL, &a.UploadedBy, &a.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	if a.ID == uuid.Nil {
		return nil, pgx.ErrNoRows
	}
	return &a, nil
}
