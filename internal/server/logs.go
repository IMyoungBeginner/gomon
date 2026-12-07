// 日志查看接口层：按增量偏移读取日志内容并返回给前端。
//
// 安全约束：只能读取 config.Logs.Files 白名单中列出的文件（logFileByName），
// 避免变成任意文件读取入口；单次返回字节数有上限。
package server

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strconv"

	"gomon/internal/config"
	"gomon/internal/model"
)

const (
	logTailBytes  = 64 << 10  // 首次打开时回看的字节数
	logChunkBytes = 128 << 10 // 单次最多返回的字节数
)

// logFileByName 只在配置白名单中查找，避免任意文件读取。
func (s *Server) logFileByName(name string) (config.LogFile, bool) {
	for _, f := range s.cfg.Logs.Files {
		if f.Name == name {
			return f, true
		}
	}
	return config.LogFile{}, false
}

// readLogChunk 从 offset 起读取日志；offset 为 0 或文件回绕时从末尾一屏开始。
func readLogChunk(path string, offset int64) (model.LogChunk, error) {
	f, err := os.Open(path)
	if err != nil {
		return model.LogChunk{}, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return model.LogChunk{}, err
	}
	size := st.Size()

	start := offset
	if start <= 0 || start > size {
		start = size - logTailBytes
		if start < 0 {
			start = 0
		}
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return model.LogChunk{}, err
	}

	buf := make([]byte, logChunkBytes)
	n, err := f.Read(buf)
	if err != nil && err != io.EOF {
		return model.LogChunk{}, err
	}
	buf = buf[:n]

	// 首次从文件中间开始时，丢弃不完整的第一行。
	if start > 0 && offset <= 0 {
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
			start += int64(i + 1)
		}
	}
	next := start + int64(len(buf))

	return model.LogChunk{
		Offset:    next,
		Size:      size,
		Content:   string(buf),
		Truncated: next < size,
	}, nil
}

// handleLogs 在 name 为空时返回白名单列表，否则返回指定文件的增量内容。
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name := q.Get("name")
	if name == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"files": s.cfg.Logs.Files,
			"lines": s.cfg.Logs.Lines,
		})
		return
	}

	f, ok := s.logFileByName(name)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "未知的日志文件"})
		return
	}
	offset, _ := strconv.ParseInt(q.Get("offset"), 10, 64)
	chunk, err := readLogChunk(f.Path, offset)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	chunk.Name = f.Name
	writeJSON(w, http.StatusOK, chunk)
}
