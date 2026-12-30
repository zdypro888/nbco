package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zdypro888/nbco/safefs"
	"github.com/zdypro888/nbco/store"
)

const (
	maxUploadBytes     = 200 << 20
	maxMultipartMemory = 8 << 20
)

type fileJSON struct {
	ID           int64  `json:"id"`
	Purpose      string `json:"purpose,omitempty"`
	OriginalName string `json:"original_name"`
	MIMEType     string `json:"mime_type"`
	SizeBytes    int64  `json:"size_bytes"`
	SHA256       string `json:"sha256"`
	CreatedAt    string `json:"created_at,omitempty"`
	DownloadURL  string `json:"download_url,omitempty"`
}

type fileIntakeJSON struct {
	ID           int64  `json:"id"`
	OriginalName string `json:"original_name"`
	MIMEType     string `json:"mime_type"`
	SizeBytes    int64  `json:"size_bytes"`
	Status       string `json:"status"`
	ErrorCode    string `json:"error_code,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
	CreatedAt    string `json:"created_at"`
}

func toFileJSON(f store.File, downloadURL string) fileJSON {
	out := fileJSON{
		ID: f.ID, OriginalName: f.OriginalName, MIMEType: f.MIMEType,
		SizeBytes: f.SizeBytes, SHA256: f.SHA256, CreatedAt: f.CreatedAt.Format(time.RFC3339),
		DownloadURL: downloadURL,
	}
	if f.Source == store.FileSourceTaskDelivery {
		out.Purpose = "task_delivery"
	} else if f.Source == store.FileSourceToolbox {
		out.Purpose = "toolbox"
	} else if f.Source == store.FileSourceReceipt {
		out.Purpose = "receipt"
	} else if f.Source == store.FileSourceExpenseReport {
		out.Purpose = "expense_report"
	}
	return out
}

func parseID(v string) (int64, error) {
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("非法 ID")
	}
	return id, nil
}

func (s *Server) handleListFiles(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	params := r.URL.Query()
	scope := params.Get("scope")
	search := strings.TrimSpace(params.Get("q"))
	if (scope != "" && scope != "library") || utf8.RuneCountInString(search) > 200 || !utf8.ValidString(search) || strings.ContainsRune(search, 0) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "scope 可选 library，搜索词最多 200 字。"})
		return
	}
	var before int64
	if params.Has("before") {
		id, err := parseID(params.Get("before"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "before 必须是正整数"})
			return
		}
		before = id
	}
	limit := 20
	if raw := strings.TrimSpace(params.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit 必须是正整数"})
			return
		}
		if n > 200 {
			n = 200
		}
		limit = n
	}
	sinceHours := 24 * 7
	if raw := strings.TrimSpace(params.Get("since_hours")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "since_hours 必须是正整数"})
			return
		}
		if n > 24*90 {
			n = 24 * 90
		}
		sinceHours = n
	}
	recent := time.Now().Add(-time.Duration(sinceHours) * time.Hour)
	since := recent
	if scope == "library" && strings.TrimSpace(params.Get("since_hours")) == "" {
		since = time.Time{}
	}
	files, next, err := s.store.FileLibraryPage(r.Context(), u.ID, since, search, before, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取文件失败"})
		return
	}
	out := make([]fileJSON, 0, len(files))
	for _, f := range files {
		out = append(out, toFileJSON(f, "/api/files/"+strconv.FormatInt(f.ID, 10)))
	}
	var intakes []store.FileIntake
	if scope != "library" || (search == "" && before == 0) {
		intakes, err = s.store.RecentFileIntakesByUser(r.Context(), u.ID, min(limit, 50), recent)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取文件接收记录失败"})
			return
		}
	}
	intakeOut := make([]fileIntakeJSON, 0, len(intakes))
	for _, in := range intakes {
		if in.Status == store.FileIntakeSaved {
			continue
		}
		intakeOut = append(intakeOut, fileIntakeJSON{
			ID: in.ID, OriginalName: in.OriginalName, MIMEType: in.MIMEType,
			SizeBytes: in.SizeBytes, Status: in.Status, ErrorCode: in.ErrorCode,
			ErrorMessage: in.ErrorMessage, CreatedAt: in.CreatedAt.Format(time.RFC3339),
		})
	}
	materials := []*store.MaterialCase{}
	if scope != "library" {
		materials, err = s.store.MaterialCases(r.Context(), u.ID, false, limit)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取待处理材料失败"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": out, "next_before": next, "intakes": intakeOut, "materials": materials})
}

func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	// Reject requests without a usable transport identity before parsing a body
	// that may spool hundreds of megabytes to disk.
	if _, err := requestIdempotencyKey(r, true); err != nil {
		switch {
		case errors.Is(err, errIdempotencyKeyRequired):
			writeJSON(w, http.StatusPreconditionRequired, map[string]string{"error": "文件上传必须提供 Idempotency-Key"})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Idempotency-Key 过长或无效"})
		}
		return
	}
	f, err := s.saveMultipartFile(w, r, u.ID, "api")
	if err != nil {
		slog.Warn("文件上传失败", "user", u.ID, "err", err)
		switch {
		case errors.Is(err, errIdempotencyKeyRequired):
			writeJSON(w, http.StatusPreconditionRequired, map[string]string{"error": "文件上传必须提供 Idempotency-Key"})
		case errors.Is(err, errIdempotencyKeyInvalid):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Idempotency-Key 过长或无效"})
		case errors.Is(err, store.ErrConflict):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Idempotency-Key 已用于其他文件或上传用途"})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"file": toFileJSON(*f, "/api/files/"+strconv.FormatInt(f.ID, 10))})
}

func (s *Server) handleDownloadFile(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ok, err := s.store.UserCanAccessFile(r.Context(), u.ID, u.IsSuperadmin, id)
	if err != nil || !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "无权访问文件"})
		return
	}
	s.serveFile(w, r, id)
}

func (s *Server) handleAttachFile(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	taskID, err := parseID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	t, err := s.store.TaskByID(r.Context(), taskID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "任务不存在"})
		return
	}
	access, err := s.store.TaskAccessForUser(r.Context(), t, u.ID, u.IsSuperadmin)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "权限查询失败"})
		return
	}
	if !access.CanContribute && !access.CanManage {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "无权操作该任务"})
		return
	}
	var req struct {
		FileID  int64  `json:"file_id"`
		Caption string `json:"caption"`
	}
	if err := decodeJSON(w, r, &req); err != nil || req.FileID == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "file_id 必填"})
		return
	}
	ok, err := s.store.UserCanAccessFile(r.Context(), u.ID, u.IsSuperadmin, req.FileID)
	if err != nil || !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "无权访问文件"})
		return
	}
	inserted, err := s.store.AddTaskAttachmentFileOnce(r.Context(), taskID, req.FileID, req.Caption)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "挂载失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "attached": inserted})
}

func (s *Server) handleWorkerDownloadFile(w http.ResponseWriter, r *http.Request) {
	u := s.requireWorker(w, r)
	if u == nil {
		return
	}
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	candidate := r.URL.Query().Get("run_id")
	if strings.TrimSpace(candidate) == "" {
		candidate = r.URL.Query().Get("task_id") // rolling-upgrade compatibility
	}
	runID, err := parseID(candidate)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "run_id 必填"})
		return
	}
	claimID := strings.TrimSpace(r.URL.Query().Get("claim_id"))
	if claimID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "claim_id 必填"})
		return
	}
	runID, err = s.store.ResolveWorkerRunID(r.Context(), runID, u.ID, claimID)
	if err != nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "无权访问文件"})
		return
	}
	ok, err := s.store.WorkerCanDownloadFile(r.Context(), runID, u.ID, claimID, id)
	if err != nil || !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "无权访问文件"})
		return
	}
	s.serveFile(w, r, id)
}

func (s *Server) handleWorkerArtifact(w http.ResponseWriter, r *http.Request) {
	u := s.requireWorker(w, r)
	if u == nil {
		return
	}
	// run_id/claim_id 走 query：在解析（会把 200MB spool 到临时盘的）文件体【之前】
	// 就校验 claim。未授权/过期直接 409 返回，不消费文件体——既杜绝孤儿 blob，也
	// 堵死「拿 Worker Access Token 反复传 200MB 把临时盘写爆」。
	candidate := r.URL.Query().Get("run_id")
	if strings.TrimSpace(candidate) == "" {
		candidate = r.URL.Query().Get("task_id") // rolling-upgrade compatibility
	}
	runID, perr := parseID(candidate)
	if perr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "run_id 必填"})
		return
	}
	claimID := strings.TrimSpace(r.URL.Query().Get("claim_id"))
	if claimID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "claim_id 必填"})
		return
	}
	runID, cerr := s.store.ResolveWorkerRunID(r.Context(), runID, u.ID, claimID)
	if cerr != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "执行 claim 已失效"})
		return
	}
	ok, cerr := s.store.WorkerCanSubmitArtifact(r.Context(), runID, u.ID, claimID)
	if cerr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "校验失败"})
		return
	}
	if !ok {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务当前状态不允许上传产物"})
		return
	}
	requestID := strings.TrimSpace(r.URL.Query().Get("request_id"))
	if len(requestID) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request_id 过长"})
		return
	}
	// 授权通过才落盘。
	f, err := s.saveMultipartFile(w, r, u.ID, "worker")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	canonicalFileID, inserted, err := s.store.AddWorkerArtifact(r.Context(), runID, u.ID, claimID, f.ID, requestID, r.URL.Query().Get("caption"))
	if err != nil {
		// 预校验已过、此处失败=落盘期间 claim 恰好失效的极窄竞态。只删孤儿 files 行、
		// 不碰内容寻址 blob（blob 可能被并发的同内容上传复用，物理回收交离线 GC）。
		_ = s.store.DeleteOrphanFileRow(r.Context(), f.ID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "任务当前状态不允许上传产物"})
			return
		case errors.Is(err, store.ErrConflict):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "request_id 已被另一份产物内容使用"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "产物登记失败"})
		return
	}
	if canonicalFileID != f.ID {
		_ = s.store.DeleteOrphanFileRow(r.Context(), f.ID)
		f, err = s.store.FileByID(r.Context(), canonicalFileID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取已登记产物失败"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"file": toFileJSON(*f, ""), "recorded": inserted})
}

// saveMultipartFile 解析上传并落盘（内容寻址）。调用方须在调用【之前】完成授权
// 校验（worker 产物端点用 query 参数预校验），避免给未授权请求 spool 文件体。
func (s *Server) saveMultipartFile(w http.ResponseWriter, r *http.Request, userID int64, source string) (*store.File, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
		return nil, fmt.Errorf("解析上传失败")
	}
	// multipart 解析会把大文件缓冲到临时文件，请求结束务必清理。
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	fileSource := source
	if source == "api" {
		switch strings.TrimSpace(r.PostForm.Get("purpose")) {
		case "", "material":
		case "task_delivery":
			fileSource = store.FileSourceTaskDelivery
		case "receipt":
			fileSource = store.FileSourceReceipt
		default:
			return nil, errors.New("上传用途无效")
		}
	}
	src, hdr, err := r.FormFile("file")
	if err != nil {
		return nil, fmt.Errorf("file 必填")
	}
	defer src.Close()

	if err := safefs.EnsurePrivateDir(s.fileStorePath); err != nil {
		return nil, fmt.Errorf("创建文件存储目录失败")
	}
	tmp, err := os.CreateTemp(s.fileStorePath, ".upload-*")
	if err != nil {
		return nil, fmt.Errorf("创建临时文件失败")
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	h := sha256.New()
	n, err := io.Copy(tmp, io.TeeReader(src, h))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, fmt.Errorf("保存上传失败")
	}
	sum := hex.EncodeToString(h.Sum(nil))
	rel := filepath.Join(sum[:2], sum)
	dst := filepath.Join(s.fileStorePath, rel)
	if err := safefs.EnsurePrivateDir(filepath.Dir(dst)); err != nil {
		return nil, fmt.Errorf("创建存储目录失败")
	}
	moved, err := safefs.InstallContentFile(tmpName, dst, sum)
	if err != nil {
		return nil, fmt.Errorf("落盘失败")
	}
	if moved {
		tmpName = ""
	}
	uid := userID
	mimeType := hdr.Header.Get("Content-Type")
	if mimeType == "" {
		mimeType = mime.TypeByExtension(filepath.Ext(hdr.Filename))
	}
	file := &store.File{
		Source: fileSource, OriginalName: filepath.Base(hdr.Filename), MIMEType: mimeType,
		SizeBytes: n, SHA256: sum, StoragePath: rel, CreatedBy: &uid,
	}
	if source == "api" {
		requestKey, err := requestIdempotencyKey(r, true)
		if err != nil {
			return nil, err
		}
		batchRef := strings.TrimSpace(r.FormValue("batch_ref"))
		if len(batchRef) > 160 {
			batchRef = batchRef[:160]
		}
		return s.publishAPIUpload(r.Context(), file, requestKey, batchRef)
	}
	return s.store.CreateFile(r.Context(), file)
}

func (s *Server) publishAPIUpload(ctx context.Context, file *store.File, requestKey, batchRef string) (*store.File, error) {
	if file == nil || file.CreatedBy == nil || *file.CreatedBy <= 0 {
		return nil, store.ErrConflict
	}
	identity := fmt.Sprintf("%s\x00%s\x00%d\x00%s\x00%s",
		file.OriginalName, file.MIMEType, file.SizeBytes, file.SHA256, batchRef)
	// Preserve hashes for existing uploads while rejecting a replay that
	// changes the purpose of a previously confirmed upload.
	if file.Source == store.FileSourceTaskDelivery || file.Source == store.FileSourceReceipt {
		identity = file.Source + "\x00" + identity
	}
	receipt, created, err := s.beginHTTPAction(ctx, *file.CreatedBy, "file-upload", []byte(identity), requestKey)
	if err != nil {
		return nil, err
	}
	// Continue through the canonical intake lookup even for a settled receipt so
	// a lost HTTP response returns the original metadata instead of publishing a
	// second file row.
	intake, err := s.store.CreateFileIntake(ctx, store.FileIntake{
		UserID: *file.CreatedBy, Source: file.Source, ExternalRef: receipt.Key,
		OriginalName: file.OriginalName, MIMEType: file.MIMEType, SizeBytes: file.SizeBytes,
	})
	if err != nil {
		if created {
			s.failHTTPAction(ctx, receipt.Key, err)
		}
		return nil, err
	}
	if intake.Status == "saved" && intake.FileID != nil {
		canonical, err := s.store.FileByID(ctx, *intake.FileID)
		if err != nil {
			return nil, err
		}
		if canonical.SHA256 != file.SHA256 {
			return nil, store.ErrConflict
		}
		if err := s.store.CompleteRecoverableExternalAction(ctx, receipt.Key); err != nil {
			slog.Warn("API 文件已规范入箱，但幂等收据结算失败", "file", canonical.ID, "action", receipt.Key, "err", err)
		}
		return canonical, nil
	}

	createdFile, err := s.store.CreateFile(ctx, file)
	if err != nil {
		if created {
			s.failHTTPAction(ctx, receipt.Key, err)
		}
		return nil, err
	}
	canonicalID, err := s.store.CompleteFileIntake(ctx, intake.ID, createdFile.ID, batchRef)
	if err != nil {
		_ = s.store.DeleteOrphanFileRow(ctx, createdFile.ID)
		if created {
			s.failHTTPAction(ctx, receipt.Key, err)
		}
		return nil, err
	}
	if canonicalID != createdFile.ID {
		_ = s.store.DeleteOrphanFileRow(ctx, createdFile.ID)
		createdFile, err = s.store.FileByID(ctx, canonicalID)
		if err != nil {
			return nil, err
		}
	}
	if createdFile.SHA256 != file.SHA256 {
		return nil, store.ErrConflict
	}
	if err := s.store.CompleteRecoverableExternalAction(ctx, receipt.Key); err != nil {
		slog.Warn("API 文件已规范入箱，但幂等收据结算失败", "file", createdFile.ID, "action", receipt.Key, "err", err)
	}
	return createdFile, nil
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, id int64) {
	f, err := s.store.FileByID(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "文件不存在"})
		return
	}
	fp, err := safefs.OpenRegular(s.fileStorePath, f.StoragePath)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "文件不存在"})
		return
	}
	defer fp.Close()
	if f.MIMEType != "" {
		w.Header().Set("Content-Type", f.MIMEType)
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", f.OriginalName))
	http.ServeContent(w, r, f.OriginalName, f.CreatedAt, fp)
}
