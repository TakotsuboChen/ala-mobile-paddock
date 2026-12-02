package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const maxDocTitleRunes = 160
const maxDocSummaryRunes = 500

func validateDocTitleAndSize(title, summary, content string) string {
	if title == "" {
		return "文档标题不能为空"
	}
	if utf8.RuneCountInString(title) > maxDocTitleRunes {
		return "文档标题过长（最多 160 字）"
	}
	if utf8.RuneCountInString(summary) > maxDocSummaryRunes {
		return "文档摘要过长（最多 500 字）"
	}
	if len(content) > model.MaxDocContentBytes {
		return "文档正文超过 2 MiB 上限"
	}
	if err := model.ValidateMarkdownPureTextOnly(summary); err != nil {
		return err.Error()
	}
	if err := model.ValidateMarkdownPureTextOnly(content); err != nil {
		return err.Error()
	}
	return ""
}

// ApiPublicDocsList handles GET /api/public/docs and returns published document summaries.
func ApiPublicDocsList(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		items, err := model.ListDocs(c.Request.Context(), pool, true)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "读取文档目录失败")
			return
		}
		common.ApiSuccess(c, gin.H{"items": items})
	}
}

// ApiPublicDocGet handles GET /api/public/docs/page/*path and returns one published document.
func ApiPublicDocGet(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		fullPath, err := model.NormalizeDocPath(c.Param("path"))
		if err != nil {
			common.ApiError(c, http.StatusNotFound, "文档不存在或未发布")
			return
		}
		doc, err := model.GetDocByFullPath(c.Request.Context(), pool, fullPath, true)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				common.ApiError(c, http.StatusNotFound, "文档不存在或未发布")
				return
			}
			common.ApiError(c, http.StatusInternalServerError, "读取文档失败")
			return
		}
		common.ApiSuccess(c, doc)
	}
}

// ApiAdminDocsList handles GET /api/paddock/docs and returns all documents & folders in DFS tree order.
func ApiAdminDocsList(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		items, err := model.ListDocs(c.Request.Context(), pool, false)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "读取文档列表失败")
			return
		}
		common.ApiSuccess(c, gin.H{"items": items})
	}
}

// ApiAdminDocGet handles GET /api/paddock/docs/:id (accepting either UUID or single-segment root path).
func ApiAdminDocGet(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw := strings.TrimSpace(c.Param("id"))
		var doc *model.Doc
		var err error
		if id, parseErr := uuid.Parse(raw); parseErr == nil {
			doc, err = model.GetDocByID(c.Request.Context(), pool, id)
		} else {
			var fullPath string
			fullPath, err = model.NormalizeDocPath(raw)
			if err == nil {
				doc, err = model.GetDocByFullPath(c.Request.Context(), pool, fullPath, false)
			}
		}
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, model.ErrDocSlugInvalid) || errors.Is(err, model.ErrDocDepthExceeded) {
				common.ApiError(c, http.StatusNotFound, "文档不存在")
				return
			}
			common.ApiError(c, http.StatusInternalServerError, "读取文档失败")
			return
		}
		common.ApiSuccess(c, doc)
	}
}

func respondDocWriteError(c *gin.Context, err error, fallbackMsg string) {
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		common.ApiError(c, http.StatusNotFound, "文档或文件夹不存在")
	case errors.Is(err, model.ErrDocSlugConflict):
		common.ApiError(c, http.StatusConflict, err.Error())
	case errors.Is(err, model.ErrDocHasChildren):
		common.ApiError(c, http.StatusConflict, err.Error())
	case errors.Is(err, model.ErrDocSlugInvalid),
		errors.Is(err, model.ErrDocNodeTypeInvalid),
		errors.Is(err, model.ErrDocParentNotFound),
		errors.Is(err, model.ErrDocCycle),
		errors.Is(err, model.ErrDocDepthExceeded):
		common.ApiError(c, http.StatusBadRequest, err.Error())
	default:
		common.ApiError(c, http.StatusInternalServerError, fallbackMsg)
	}
}

// ApiAdminDocCreate handles POST /api/paddock/docs.
func ApiAdminDocCreate(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			ParentID    model.OptionalParentID `json:"parent_id"`
			NodeType    string                 `json:"node_type"`
			Slug        string                 `json:"slug"`
			Title       string                 `json:"title"`
			Summary     string                 `json:"summary"`
			Content     string                 `json:"content"`
			IsPublished *bool                  `json:"is_published"`
			SortOrder   *int                   `json:"sort_order"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数格式错误")
			return
		}

		title := strings.TrimSpace(req.Title)
		summary := strings.TrimSpace(req.Summary)
		if msg := validateDocTitleAndSize(title, summary, req.Content); msg != "" {
			common.ApiError(c, http.StatusBadRequest, msg)
			return
		}

		isPublished := true
		if req.IsPublished != nil {
			isPublished = *req.IsPublished
		}

		actor := currentAdminUsername(c)
		doc, err := model.CreateDoc(c.Request.Context(), pool, model.CreateDocInput{
			ParentID:    req.ParentID.Value,
			NodeType:    req.NodeType,
			Slug:        req.Slug,
			Title:       title,
			Summary:     summary,
			Content:     req.Content,
			IsPublished: isPublished,
			SortOrder:   req.SortOrder,
			Author:      actor,
		})
		if err != nil {
			respondDocWriteError(c, err, "创建文档失败")
			return
		}

		msg := "文档已创建"
		if doc.NodeType == model.DocNodeFolder {
			msg = "文件夹已创建"
		}
		model.WriteAppLog(pool, "info", "admin", "create_doc", actor, msg, map[string]any{
			"id":           doc.ID.String(),
			"node_type":    doc.NodeType,
			"full_path":    doc.FullPath,
			"title":        doc.Title,
			"is_published": doc.IsPublished,
		})
		common.ApiSuccessMessage(c, msg, doc)
	}
}

// ApiAdminDocUpdate handles PUT /api/paddock/docs/:id.
func ApiAdminDocUpdate(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := uuid.Parse(strings.TrimSpace(c.Param("id")))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的文档 ID")
			return
		}

		var req struct {
			ParentID    model.OptionalParentID `json:"parent_id"`
			Slug        *string                `json:"slug"`
			Title       *string                `json:"title"`
			Summary     *string                `json:"summary"`
			Content     *string                `json:"content"`
			IsPublished *bool                  `json:"is_published"`
			SortOrder   *int                   `json:"sort_order"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数格式错误")
			return
		}

		if req.Title != nil {
			t := strings.TrimSpace(*req.Title)
			if t == "" {
				common.ApiError(c, http.StatusBadRequest, "文档标题不能为空")
				return
			}
			if utf8.RuneCountInString(t) > maxDocTitleRunes {
				common.ApiError(c, http.StatusBadRequest, "文档标题过长（最多 160 字）")
				return
			}
		}
		if req.Summary != nil {
			s := strings.TrimSpace(*req.Summary)
			if utf8.RuneCountInString(s) > maxDocSummaryRunes {
				common.ApiError(c, http.StatusBadRequest, "文档摘要过长（最多 500 字）")
				return
			}
			if err := model.ValidateMarkdownPureTextOnly(s); err != nil {
				common.ApiError(c, http.StatusBadRequest, err.Error())
				return
			}
		}
		if req.Content != nil {
			if len(*req.Content) > model.MaxDocContentBytes {
				common.ApiError(c, http.StatusBadRequest, "文档正文超过 2 MiB 上限")
				return
			}
			if err := model.ValidateMarkdownPureTextOnly(*req.Content); err != nil {
				common.ApiError(c, http.StatusBadRequest, err.Error())
				return
			}
		}

		actor := currentAdminUsername(c)
		doc, err := model.UpdateDoc(c.Request.Context(), pool, id, model.UpdateDocInput{
			ParentID:    req.ParentID,
			Slug:        req.Slug,
			Title:       req.Title,
			Summary:     req.Summary,
			Content:     req.Content,
			IsPublished: req.IsPublished,
			SortOrder:   req.SortOrder,
			UpdatedBy:   actor,
		})
		if err != nil {
			respondDocWriteError(c, err, "保存文档失败")
			return
		}

		msg := "文档已保存"
		if doc.NodeType == model.DocNodeFolder {
			msg = "文件夹已保存"
		}
		model.WriteAppLog(pool, "info", "admin", "update_doc", actor, msg, map[string]any{
			"id":           doc.ID.String(),
			"node_type":    doc.NodeType,
			"full_path":    doc.FullPath,
			"title":        doc.Title,
			"is_published": doc.IsPublished,
		})
		common.ApiSuccessMessage(c, msg, doc)
	}
}

// ApiAdminDocDelete handles DELETE /api/paddock/docs/:id.
func ApiAdminDocDelete(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := uuid.Parse(strings.TrimSpace(c.Param("id")))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的文档 ID")
			return
		}

		if err := model.DeleteDoc(c.Request.Context(), pool, id); err != nil {
			respondDocWriteError(c, err, "删除文档失败")
			return
		}

		actor := currentAdminUsername(c)
		model.WriteAppLog(pool, "warn", "admin", "delete_doc", actor, "删除文档或文件夹", map[string]any{"id": id.String()})
		common.ApiSuccessMessage(c, "删除成功", nil)
	}
}

// ApiAdminDocsReorder handles POST /api/paddock/docs/reorder.
func ApiAdminDocsReorder(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			IDs []string `json:"ids"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数格式错误")
			return
		}
		if len(req.IDs) == 0 {
			common.ApiError(c, http.StatusBadRequest, "排序列表不能为空")
			return
		}
		ids := make([]uuid.UUID, 0, len(req.IDs))
		for _, raw := range req.IDs {
			id, err := uuid.Parse(strings.TrimSpace(raw))
			if err != nil {
				common.ApiError(c, http.StatusBadRequest, "包含无效的文档 ID")
				return
			}
			ids = append(ids, id)
		}

		if err := model.ReorderDocs(c.Request.Context(), pool, ids); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "保存文档排序失败")
			return
		}

		actor := currentAdminUsername(c)
		model.WriteAppLog(pool, "info", "admin", "reorder_docs", actor, "调整文档顺序", map[string]any{"count": len(ids)})
		common.ApiSuccessMessage(c, "文档顺序已更新", nil)
	}
}

// ApiAdminDocAssetUpload handles POST /api/paddock/docs/assets and persists non-plaintext assets to OSS/Garage S3.
func ApiAdminDocAssetUpload(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, service.MaxDocAssetBytes+2*1024*1024)
		file, header, err := c.Request.FormFile("file")
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "请通过 multipart 表单字段 file 上传文件（上限 50MB）")
			return
		}
		defer file.Close()

		data, err := io.ReadAll(io.LimitReader(file, service.MaxDocAssetBytes+1))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "读取上传文件失败")
			return
		}
		if len(data) == 0 {
			common.ApiError(c, http.StatusBadRequest, "上传文件不能为空")
			return
		}
		if len(data) > service.MaxDocAssetBytes {
			common.ApiError(c, http.StatusRequestEntityTooLarge, "文件大小超过 50MB 上限")
			return
		}

		contentType, err := service.DetectDocAssetContentType(header.Filename, header.Header.Get("Content-Type"), data)
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, err.Error())
			return
		}

		id, err := uuid.NewV7()
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "生成资产 ID 失败")
			return
		}

		key := service.BuildDocObjectKey(id, header.Filename, time.Now())
		ctx := c.Request.Context()
		backend, publicURL, err := service.PutDocObject(ctx, pool, garage, key, data, contentType)
		if err != nil {
			if errors.Is(err, service.ErrDocStorageUnavailable) {
				common.ApiError(c, http.StatusServiceUnavailable, err.Error())
				return
			}
			common.SysError("docs", "upload doc asset %s failed: %v", key, err)
			common.ApiError(c, http.StatusBadGateway, "上传文件到对象存储失败")
			return
		}

		sum := sha256.Sum256(data)
		actor := currentAdminUsername(c)
		safeFilename := service.SanitizeDocAssetFilename(header.Filename)
		asset, err := model.CreateDocAsset(ctx, pool, model.DocAsset{
			ID:             id,
			ObjectKey:      key,
			Filename:       safeFilename,
			ContentType:    contentType,
			SizeBytes:      int64(len(data)),
			SHA256:         hex.EncodeToString(sum[:]),
			StorageBackend: backend,
			PublicURL:      publicURL,
			UploadedBy:     actor,
		})
		if err != nil {
			_ = service.DeleteDocObject(ctx, pool, garage, key)
			common.ApiError(c, http.StatusInternalServerError, "保存资产记录失败")
			return
		}

		model.WriteAppLog(pool, "info", "admin", "upload_doc_asset", actor, "上传文档非纯文本资产到对象存储", map[string]any{
			"id":      asset.ID.String(),
			"key":     asset.ObjectKey,
			"bytes":   asset.SizeBytes,
			"backend": asset.StorageBackend,
			"mime":    asset.ContentType,
		})

		common.ApiSuccessMessage(c, "资源已上传至对象存储", gin.H{
			"id":              asset.ID,
			"object_key":      asset.ObjectKey,
			"filename":        asset.Filename,
			"content_type":    asset.ContentType,
			"size_bytes":      asset.SizeBytes,
			"sha256":          asset.SHA256,
			"storage_backend": asset.StorageBackend,
			"public_url":      asset.PublicURL,
			"uploaded_by":     asset.UploadedBy,
			"created_at":      asset.CreatedAt,
			"is_image":        service.IsImageAssetContentType(asset.ContentType),
		})
	}
}

// ApiAdminDocAssetsList handles GET /api/paddock/docs/assets.
func ApiAdminDocAssetsList(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		items, err := model.ListDocAssets(c.Request.Context(), pool)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "读取文档资源列表失败")
			return
		}
		common.ApiSuccess(c, gin.H{"items": items})
	}
}

// ApiAdminDocAssetDelete handles DELETE /api/paddock/docs/assets/:id.
func ApiAdminDocAssetDelete(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := uuid.Parse(strings.TrimSpace(c.Param("id")))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的资源 ID")
			return
		}
		ctx := c.Request.Context()
		asset, err := model.GetDocAssetByID(ctx, pool, id)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				common.ApiError(c, http.StatusNotFound, "资源不存在")
				return
			}
			common.ApiError(c, http.StatusInternalServerError, "读取资源记录失败")
			return
		}

		if err := service.DeleteDocObject(ctx, pool, garage, asset.ObjectKey); err != nil {
			common.SysWarn("docs", "delete S3 object %s error: %v", asset.ObjectKey, err)
			common.ApiError(c, http.StatusBadGateway, "删除对象存储文件失败")
			return
		}

		if _, err := model.DeleteDocAsset(ctx, pool, id); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			common.ApiError(c, http.StatusInternalServerError, "清理资源索引失败")
			return
		}

		actor := currentAdminUsername(c)
		model.WriteAppLog(pool, "warn", "admin", "delete_doc_asset", actor, "删除文档对象存储资产", map[string]any{
			"id":  asset.ID.String(),
			"key": asset.ObjectKey,
		})
		common.ApiSuccessMessage(c, "资源已从对象存储删除", nil)
	}
}

// ApiPublicDocAssetGet handles GET /api/public/docs/assets/*filepath (302 to OSS when migrated/stored in OSS, else streams from Garage S3).
func ApiPublicDocAssetGet(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		key := strings.TrimPrefix(c.Param("filepath"), "/")
		if !strings.HasPrefix(key, "docs/") || strings.Contains(key, "..") || strings.ContainsRune(key, '\\') {
			c.Status(http.StatusNotFound)
			return
		}

		ctx := c.Request.Context()
		asset, assetErr := model.GetDocAssetByKey(ctx, pool, key)
		ossCfg, migrated, _ := service.LoadOSSConfig(ctx, pool)

		if ossCfg != nil && migrated && (assetErr != nil || asset.StorageBackend == "oss") {
			c.Header("Cache-Control", "public, max-age=31536000, immutable")
			c.Redirect(http.StatusFound, ossCfg.EffectivePublicBase()+"/"+service.EncodeObjectPath(key))
			return
		}

		if garage == nil {
			c.Status(http.StatusServiceUnavailable)
			return
		}

		reader, remoteCT, contentLength, err := garage.OpenObjectStream(ctx, key)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				c.Status(http.StatusNotFound)
				return
			}
			common.SysWarn("docs", "Garage stream %s failed: %v", key, err)
			c.Status(http.StatusBadGateway)
			return
		}
		defer reader.Close()

		ct := remoteCT
		filename := service.SanitizeDocAssetFilename(key)
		if assetErr == nil && asset != nil {
			if asset.ContentType != "" {
				ct = asset.ContentType
			}
			if asset.Filename != "" {
				filename = service.SanitizeDocAssetFilename(asset.Filename)
			}
		}
		if ct == "" {
			ct = "application/octet-stream"
		}

		extraHeaders := map[string]string{
			"Cache-Control":           "public, max-age=31536000, immutable",
			"X-Content-Type-Options":  "nosniff",
			"Content-Security-Policy": "sandbox; default-src 'none'",
		}
		if !service.IsSafeInlineDocAssetType(ct) {
			extraHeaders["Content-Disposition"] = fmt.Sprintf("attachment; filename=%q", filename)
		}

		c.DataFromReader(http.StatusOK, contentLength, ct, reader, extraHeaders)
	}
}
