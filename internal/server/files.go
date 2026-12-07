// 文件管理接口层：目录浏览、下载、ZIP 打包、上传、新建目录与删除。
//
// 安全约束：所有路径必须经过 Clean / Rel / EvalSymlinks 三重校验，
// 拒绝 `..`、绝对路径与指向根目录外的软链；上传先写临时文件再原子落盘。
// 浏览与下载为只读，写操作需通过 csrfOK 且受 allow_destructive 开关约束。
package server

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// errBadFilePath 表示用户提供的路径越出根目录或格式非法。
var errBadFilePath = errors.New("非法的文件路径")

// handleFilesPage 渲染文件管理页面。
func (s *Server) handleFilesPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/files" {
		http.NotFound(w, r)
		return
	}
	s.renderPage(w, "files")
}

// fileEntry 是目录列表中的一项。
type fileEntry struct {
	Name    string `json:"name"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime"`
	Mode    string `json:"mode"`
	Owner   string `json:"owner"`
}

// userCache 缓存 uid 到用户名，避免每个目录项都读一次 /etc/passwd。
var userCache sync.Map

func lookupUser(uid uint32) string {
	if v, ok := userCache.Load(uid); ok {
		return v.(string)
	}
	name := strconv.FormatUint(uint64(uid), 10)
	if u, err := user.LookupId(name); err == nil {
		name = u.Username
	}
	userCache.Store(uid, name)
	return name
}

func statOwner(info os.FileInfo) string {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return lookupUser(st.Uid)
	}
	return ""
}

// handleFilesAPI 处理 /api/files 与 /api/files/ 下的浏览、下载、上传与写操作。
func (s *Server) handleFilesAPI(w http.ResponseWriter, r *http.Request) {
	if s.filesRoot == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "文件管理未启用，请配置 files.root"})
		return
	}

	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/files"), "/")
	switch rest {
	case "":
		if !allowRead(w, r) {
			return
		}
		s.listFiles(w, r)
	case "download":
		if !allowRead(w, r) {
			return
		}
		s.downloadFile(w, r)
	case "zip":
		if !allowRead(w, r) {
			return
		}
		s.zipFiles(w, r)
	case "upload":
		s.uploadFile(w, r)
	case "mkdir":
		s.mkdirFile(w, r)
	case "delete":
		s.deleteFile(w, r)
	default:
		http.NotFound(w, r)
	}
}

// resolveFilePath 把用户提供的相对路径限制在根目录内，并解析符号链接二次校验。
func (s *Server) resolveFilePath(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		rel = "."
	}
	rel = filepath.FromSlash(rel)
	if filepath.IsAbs(rel) {
		return "", errBadFilePath
	}
	clean := filepath.Clean(rel)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errBadFilePath
	}
	target := filepath.Join(s.filesRoot, clean)
	if !s.withinRoot(target) {
		return "", errBadFilePath
	}
	// 已存在的路径解析软链后再校验一次，避免借软链逃逸。
	if real, err := filepath.EvalSymlinks(target); err == nil && !s.withinRoot(real) {
		return "", errBadFilePath
	}
	return target, nil
}

// withinRoot 判断路径是否位于根目录之内（含根目录本身）。
func (s *Server) withinRoot(path string) bool {
	rel, err := filepath.Rel(s.filesRoot, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// relOf 返回相对根目录的展示路径，根目录本身返回空串。
func (s *Server) relOf(path string) string {
	rel, err := filepath.Rel(s.filesRoot, path)
	if err != nil || rel == "." {
		return ""
	}
	return filepath.ToSlash(rel)
}

func (s *Server) listFiles(w http.ResponseWriter, r *http.Request) {
	dir, err := s.resolveFilePath(r.URL.Query().Get("path"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "目录不存在"})
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "无法读取目录: " + err.Error()})
		return
	}

	items := make([]fileEntry, 0, len(entries))
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		items = append(items, fileEntry{
			Name:    e.Name(),
			IsDir:   e.IsDir(),
			Size:    info.Size(),
			ModTime: info.ModTime().Unix(),
			Mode:    info.Mode().String(),
			Owner:   statOwner(info),
		})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].IsDir != items[j].IsDir {
			return items[i].IsDir
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})

	cur := s.relOf(dir)
	parent := ""
	if cur != "" {
		parent = filepath.ToSlash(filepath.Dir(cur))
		if parent == "." {
			parent = ""
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":          cur,
		"parent":        parent,
		"items":         items,
		"writable":      s.cfg.AllowDestructive,
		"max_upload_mb": s.cfg.Files.MaxUploadMB,
	})
}

func (s *Server) downloadFile(w http.ResponseWriter, r *http.Request) {
	target, err := s.resolveFilePath(r.URL.Query().Get("path"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	st, err := os.Stat(target)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "文件不存在"})
		return
	}
	if st.IsDir() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "不能下载目录"})
		return
	}
	f, err := os.Open(target)
	if err != nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "无法读取文件: " + err.Error()})
		return
	}
	defer f.Close()

	name := filepath.Base(target)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename=\"download\"; filename*=UTF-8''"+url.PathEscape(name))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, st.ModTime(), f)
}

// zipFiles 把多个路径（文件或目录）打包为一个 zip 流式返回，用于批量下载。
func (s *Server) zipFiles(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query()["path"]
	if len(raw) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "缺少下载路径"})
		return
	}
	type target struct {
		path  string
		info  os.FileInfo
		base  string
		isDir bool
	}
	targets := make([]target, 0, len(raw))
	for _, p := range raw {
		abs, err := s.resolveFilePath(p)
		if err != nil {
			continue
		}
		info, err := os.Stat(abs)
		if err != nil {
			continue
		}
		targets = append(targets, target{path: abs, info: info, base: filepath.Base(abs), isDir: info.IsDir()})
	}
	if len(targets) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "没有可下载的文件"})
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename=\"files.zip\"")
	w.Header().Set("Cache-Control", "no-store")
	zw := zip.NewWriter(w)
	defer zw.Close()

	used := map[string]bool{}
	addFile := func(abs, name string) error {
		name = filepath.ToSlash(name)
		if used[name] {
			return nil
		}
		used[name] = true
		f, err := os.Open(abs)
		if err != nil {
			return nil // 跳过无权限的文件，避免整包失败
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return nil
		}
		hdr, err := zip.FileInfoHeader(st)
		if err != nil {
			return nil
		}
		hdr.Name = name
		hdr.Method = zip.Deflate
		zf, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = io.Copy(zf, f)
		return err
	}

	for _, t := range targets {
		if !t.isDir {
			if err := addFile(t.path, t.base); err != nil {
				return
			}
			continue
		}
		_ = filepath.Walk(t.path, func(fp string, fi os.FileInfo, err error) error {
			if err != nil || fi == nil || fi.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(t.path, fp)
			if err != nil {
				return nil
			}
			if err := addFile(fp, filepath.Join(t.base, rel)); err != nil {
				return err
			}
			return nil
		})
	}
}

func (s *Server) uploadFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.cfg.AllowDestructive {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "上传文件需要以 --allow-destructive 启动 gomon"})
		return
	}
	if !csrfOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站请求"})
		return
	}
	dir, err := s.resolveFilePath(r.URL.Query().Get("path"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "目标目录不存在"})
		return
	}

	limit := int64(s.cfg.Files.MaxUploadMB) << 20
	// 额外放宽 1MB 以容纳 multipart 头部，实际单文件仍受 limit 限制。
	r.Body = http.MaxBytesReader(w, r.Body, limit+(1<<20))
	mr, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求不是有效的 multipart 表单"})
		return
	}

	saved := make([]string, 0, 1)
	// relpath 为文件夹递归上传时的相对目录，紧邻其后的 file 部件会写入该子目录。
	relDir := ""
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "读取上传数据失败: " + err.Error()})
			return
		}
		if part.FormName() == "relpath" {
			buf, _ := io.ReadAll(io.LimitReader(part, 4<<10))
			_ = part.Close()
			cleaned, ok := sanitizeRelDir(string(buf))
			if !ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "非法的目录结构"})
				return
			}
			relDir = cleaned
			continue
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		name := filepath.Base(strings.ReplaceAll(part.FileName(), "\\", "/"))
		if name == "" || name == "." || name == ".." {
			_ = part.Close()
			continue
		}
		destDir := dir
		if relDir != "" {
			destDir = filepath.Join(dir, filepath.FromSlash(relDir))
		}
		if !s.withinRoot(destDir) {
			_ = part.Close()
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "非法的目录结构"})
			return
		}
		if err := os.MkdirAll(destDir, 0o755); err != nil {
			_ = part.Close()
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "创建目录失败: " + err.Error()})
			return
		}
		dst := filepath.Join(destDir, name)
		if !s.withinRoot(dst) {
			_ = part.Close()
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "非法文件名"})
			return
		}
		if err := writeFileAtomic(dst, part, limit); err != nil {
			_ = part.Close()
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "保存 " + name + " 失败: " + err.Error()})
			return
		}
		_ = part.Close()
		if relDir != "" {
			saved = append(saved, filepath.ToSlash(filepath.Join(relDir, name)))
		} else {
			saved = append(saved, name)
		}
	}
	if len(saved) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "没有收到文件"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": "ok", "saved": saved})
}

// sanitizeRelDir 清洗文件夹上传的相对目录，拒绝绝对路径与上级目录。
func sanitizeRelDir(rel string) (string, bool) {
	rel = strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/"))
	if rel == "" {
		return "", true
	}
	parts := strings.Split(rel, "/")
	clean := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "." {
			continue
		}
		if p == ".." || strings.ContainsRune(p, 0) {
			return "", false
		}
		clean = append(clean, p)
	}
	return strings.Join(clean, "/"), true
}

// writeFileAtomic 先写临时文件再重命名，避免中断留下半截文件。
func writeFileAtomic(dst string, src io.Reader, limit int64) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".gomon-upload-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	n, err := io.Copy(tmp, io.LimitReader(src, limit+1))
	if err != nil {
		return err
	}
	if n > limit {
		return errors.New("文件超过大小上限")
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	cleanup = false
	// 临时文件默认为 0600，落盘前恢复成常规文件权限。
	_ = os.Chmod(tmpName, 0o644)
	return os.Rename(tmpName, dst)
}

func (s *Server) mkdirFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.cfg.AllowDestructive {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "新建目录需要以 --allow-destructive 启动 gomon"})
		return
	}
	if !csrfOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站请求"})
		return
	}
	var body struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if !decodeSmallJSON(w, r, &body) {
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "目录名不合法"})
		return
	}
	dir, err := s.resolveFilePath(body.Path)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	target := filepath.Join(dir, name)
	if !s.withinRoot(target) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "非法目录名"})
		return
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "同名文件或目录已存在"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "创建目录失败: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "ok", "name": name})
}

func (s *Server) deleteFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.cfg.AllowDestructive {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "删除文件需要以 --allow-destructive 启动 gomon"})
		return
	}
	if !csrfOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站请求"})
		return
	}
	var body struct {
		Path  string   `json:"path"`
		Paths []string `json:"paths"`
	}
	if !decodeSmallJSON(w, r, &body) {
		return
	}
	paths := body.Paths
	if body.Path != "" {
		paths = append(paths, body.Path)
	}
	if len(paths) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "缺少删除路径"})
		return
	}

	type result struct {
		Path string `json:"path"`
		OK   bool   `json:"ok"`
		Err  string `json:"error,omitempty"`
	}
	results := make([]result, 0, len(paths))
	for _, p := range paths {
		target, err := s.resolveFilePath(p)
		if err != nil {
			results = append(results, result{Path: p, Err: err.Error()})
			continue
		}
		if target == s.filesRoot {
			results = append(results, result{Path: p, Err: "不能删除根目录"})
			continue
		}
		if err := os.RemoveAll(target); err != nil {
			results = append(results, result{Path: p, Err: err.Error()})
			continue
		}
		results = append(results, result{Path: p, OK: true})
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": "ok", "items": results})
}

// decodeSmallJSON 限制请求体大小并解析 JSON，失败时已写入响应。
func decodeSmallJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeJSONLimit(w, r, v, 64<<10)
}

// decodeJSONLimit 按给定上限限制请求体大小并解析 JSON，失败时已写入响应。
func decodeJSONLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是有效的 JSON"})
		return false
	}
	return true
}
