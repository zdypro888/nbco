package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/zdypro888/nbco/safefs"
)

var workerDownloadNames = []string{
	"nbco-worker-darwin-arm64", "nbco-worker-darwin-amd64",
	"nbco-worker-linux-amd64", "nbco-worker-linux-arm64",
	"nbco-worker-windows-amd64.exe", "nbco-worker-windows-arm64.exe",
}

func (s *Server) openWorkerRelease(name string) (*os.File, error) {
	root := strings.TrimSpace(s.downloadPath)
	if root == "" {
		root = "downloads"
	}
	return safefs.OpenRegular(root, "worker/"+name)
}

// A partially deployed build is not ready for the setup guide. The actual
// downloads still support older installations that only ship the executable.
func (s *Server) workerDownloads() []string {
	available := func(name string) bool {
		f, err := s.openWorkerRelease(name)
		if err != nil {
			return false
		}
		defer f.Close()
		info, err := f.Stat()
		return err == nil && info.Size() > 0
	}
	files := make([]string, 0, len(workerDownloadNames))
	for _, name := range workerDownloadNames {
		if available(name) && available(name+".sha256") {
			files = append(files, name)
		}
	}
	return files
}

func (s *Server) handleWorkerDownloadBinary(w http.ResponseWriter, r *http.Request) {
	// Both sides of a release pair use stable names. A CDN may otherwise
	// cache a previous .exe while serving the new .sha256 from the origin.
	w.Header().Set("Cache-Control", "no-store")
	name := strings.TrimSpace(r.PathValue("name"))
	if !slices.Contains(workerDownloadNames, strings.TrimSuffix(name, ".sha256")) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "worker 发行文件不存在"})
		return
	}
	f, err := s.openWorkerRelease(name)
	if errors.Is(err, os.ErrNotExist) {
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error": fmt.Sprintf("worker 发行文件未部署：%s", name),
		})
		return
	} else if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取发行文件失败"})
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "worker 发行文件不存在"})
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	if strings.HasSuffix(name, ".sha256") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	http.ServeContent(w, r, name, info.ModTime(), f)
}
