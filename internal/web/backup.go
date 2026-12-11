package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/sahand363/blendartai/internal/backup"
	"github.com/sahand363/blendartai/internal/providers"
	"github.com/sahand363/blendartai/internal/sshproxy"
)

// maxRestoreBody caps one uploaded backup.
const maxRestoreBody = 64 << 30

// handleProxyTest checks the saved proxy by asking a "what is my IP"
// service through it.
func (s *Server) handleProxyTest(w http.ResponseWriter, r *http.Request) {
	set := s.settings.Get()
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	start := time.Now()
	direct := set.ProxyURL == ""
	ip, err := providers.ProxyCheck(ctx, s.proxyFor(set))
	out := map[string]any{"direct": direct, "latency_ms": time.Since(start).Milliseconds()}
	if err != nil {
		out["ok"], out["error"] = false, err.Error()
	} else {
		out["ok"], out["ip"] = true, ip
	}
	out["ssh_host_key"] = s.settings.Get().SSHHostKey
	writeJSON(w, http.StatusOK, out)
}

// handleBackup streams a zip of every run, picked image, source and style,
// plus the settings when settings=1 (API keys only with keys=1).
func (s *Server) handleBackup(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	opt := backup.ExportOptions{Version: s.opt.Version, Settings: q.Get("settings") == "1", Keys: q.Get("keys") == "1"}
	if run := q.Get("run"); run != "" {
		opt.Runs = []string{run}
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="blendartai-backup-`+time.Now().Format("20060102-150405")+`.zip"`)
	if _, err := backup.Export(w, s.opt.DataDir, opt); err != nil {
		// Headers are gone already; the broken zip shows the error.
		s.logger.Warn("backup failed", "error", err)
	}
}

// handleRestore takes a backup zip as the raw request body. Query:
// settings=1 also replaces the settings, overwrite=1 replaces files that
// already exist (by default only missing files are added).
func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	if s.runner.Running() {
		writeErr(w, http.StatusConflict, "stop the run before restoring a backup")
		return
	}
	tmp, err := os.CreateTemp(s.opt.DataDir, ".restore-*.zip")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, http.MaxBytesReader(w, r.Body, maxRestoreBody))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, http.StatusRequestEntityTooLarge, "backup is too large for the panel, use: sudo blendartai restore <file>")
			return
		}
		writeErr(w, http.StatusBadRequest, "upload failed: "+err.Error())
		return
	}
	q := r.URL.Query()
	res, err := backup.Import(tmp.Name(), s.opt.DataDir, backup.ImportOptions{
		Settings:  q.Get("settings") == "1",
		Overwrite: q.Get("overwrite") == "1",
		WriteSettings: func(raw []byte) error {
			_, err := s.settings.Replace(raw)
			return err
		},
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if res.Settings {
		sshproxy.Close()
	}
	s.store.MarkInterrupted()
	s.logger.Info("backup restored", "added", res.Added, "replaced", res.Replaced, "skipped", res.Skipped, "runs", res.Runs, "settings", res.Settings)
	writeJSON(w, http.StatusOK, res)
}
