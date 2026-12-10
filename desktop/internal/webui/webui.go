// Package webui serves the Neo-Minimalist dynamic compact-grid NullPerator factory HMI,
// local REST API, real-time SSE stream, and RSA-3072 signed remote OTA updates.
package webui

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"nullperator-factory-tool/internal/pkgbundle"
	"nullperator-factory-tool/internal/updater"
	"nullperator-factory-tool/internal/worker"
)

//go:embed static
var staticFiles embed.FS

type Server struct {
	Controller *worker.BatchController
	OnShutdown func()
	AppVersion string
	Updater    *updater.Client
	srv        *http.Server
	url        string
}

func New(ctrl *worker.BatchController, onShutdown func(), dataRoot, appVersion string) *Server {
	if appVersion == "" {
		appVersion = ctrl.CurrentPackage().Manifest.Firmware
	}
	var upd *updater.Client
	if dataRoot != "" {
		upd, _ = updater.New(filepath.Join(dataRoot, "update-cache"), appVersion)
	}
	return &Server{
		Controller: ctrl,
		OnShutdown: onShutdown,
		AppVersion: appVersion,
		Updater:    upd,
	}
}

func (s *Server) Start(host string, port int) (string, error) {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		return "", err
	}
	fileSrv := http.FileServer(http.FS(sub))

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		fileSrv.ServeHTTP(w, r)
	})
	mux.HandleFunc("/api/ping", s.handlePing)
	mux.HandleFunc("/api/state", s.handleState)
	mux.HandleFunc("/api/events", s.handleEvents)
	mux.HandleFunc("/api/logs", s.handleLogs)
	mux.HandleFunc("/api/start", s.handleStart)
	mux.HandleFunc("/api/stop", s.handleStop)
	mux.HandleFunc("/api/retry", s.handleReflash)
	mux.HandleFunc("/api/reflash", s.handleReflash)
	mux.HandleFunc("/api/stop-device", s.handleStopDevice)
	mux.HandleFunc("/api/retry-failed", s.handleRetryFailed)
	mux.HandleFunc("/api/stop-flashing", s.handleStopFlashing)
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/open-dir", s.handleOpenDir)
	mux.HandleFunc("/api/updates/state", s.handleUpdateState)
	mux.HandleFunc("/api/updates/check", s.handleUpdateCheck)
	mux.HandleFunc("/api/updates/apply", s.handleUpdateApply)
	mux.HandleFunc("/api/updates/apply-tool", s.handleUpdateApplyTool)
	mux.HandleFunc("/api/shutdown", s.handleShutdown)

	ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, port))
	if err != nil {
		ln, err = net.Listen("tcp", fmt.Sprintf("%s:0", host))
		if err != nil {
			return "", err
		}
	}
	actualAddr := ln.Addr().String()
	s.url = "http://" + actualAddr + "/"
	s.srv = &http.Server{Handler: mux}
	go func() {
		_ = s.srv.Serve(ln)
	}()
	return s.url, nil
}

func (s *Server) Close() {
	if s.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.srv.Shutdown(ctx)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) buildStatePayload() map[string]any {
	c := s.Controller
	pkg := c.CurrentPackage()
	logFile := ""
	var logs any = []any{}
	if c.EventLog != nil {
		logFile = c.EventLog.TodayLogPath(time.Now())
		logs = c.EventLog.Recent(150, "")
	}
	reportsDir := ""
	if c.Reports != nil {
		reportsDir = c.Reports.Dir
	}
	views := c.Views()
	counts := map[string]int{
		"total":        len(views),
		"unflashed":    0,
		"flashing":     0,
		"flashed":      0,
		"flash_failed": 0,
		"pass":         0,
	}
	for _, v := range views {
		switch v.FlashStatus {
		case worker.FlashStatusUnflashed:
			counts["unflashed"]++
		case worker.FlashStatusQueued, worker.FlashStatusFlashing:
			counts["flashing"]++
		case worker.FlashStatusFlashed:
			counts["flashed"]++
		case worker.FlashStatusFailed:
			counts["flash_failed"]++
		}
		if v.Overall == "pass" || v.Overall == "already_activated" {
			counts["pass"]++
		}
	}

	usbWarnings := c.USBWarnings()
	if usbWarnings == nil {
		usbWarnings = []string{}
	}
	var upd any
	if s.Updater != nil {
		upd = s.Updater.Status()
	}
	return map[string]any{
		"app_version":       s.AppVersion,
		"platform":          fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
		"accepting":         c.Roster.IsAccepting(),
		"force_reflash":     c.Roster.IsForceReflash(),
		"mode":              c.Mode(),
		"max_concurrent":    c.Flasher.MaxConcurrent(),
		"auto_retry_replug": c.AutoRetryReplug(),
		"usb_warnings":      usbWarnings,
		"counts":            counts,
		"reports":           reportsDir,
		"log_file":          logFile,
		"package": map[string]any{
			"firmware": pkg.Manifest.Firmware,
			"launcher": pkg.Manifest.LauncherRelease.Version,
			"product":  pkg.Manifest.ProductRelease.Version,
		},
		"slots":   views,
		"logs":    logs,
		"updates": upd,
	}
}

func (s *Server) handlePing(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{
		"ok":       true,
		"app":      "nullperator-factory-tool",
		"version":  s.AppVersion,
		"firmware": s.Controller.CurrentPackage().Manifest.Firmware,
	})
}

func (s *Server) handleState(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, s.buildStatePayload())
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	push := func() {
		raw, err := json.Marshal(s.buildStatePayload())
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
		flusher.Flush()
	}
	push()
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			push()
		}
	}
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	mac := r.URL.Query().Get("mac")
	if s.Controller.EventLog == nil {
		writeJSON(w, map[string]any{"logs": []any{}})
		return
	}
	writeJSON(w, map[string]any{
		"log_file":   s.Controller.EventLog.TodayLogPath(time.Now()),
		"jsonl_file": s.Controller.EventLog.JSONLPath,
		"logs":       s.Controller.EventLog.Recent(400, mac),
	})
}

func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Mode string `json:"mode"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.Controller.StartBatch(body.Mode)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleStop(w http.ResponseWriter, _ *http.Request) {
	s.Controller.StopAccepting()
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleReflash(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MAC string `json:"mac"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.MAC != "" {
		s.Controller.ReflashDevice(body.MAC)
	}
	writeJSON(w, map[string]any{"ok": body.MAC != ""})
}

func (s *Server) handleStopDevice(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MAC string `json:"mac"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.MAC != "" {
		s.Controller.StopDevice(body.MAC)
	}
	writeJSON(w, map[string]any{"ok": body.MAC != ""})
}

func (s *Server) handleRetryFailed(w http.ResponseWriter, _ *http.Request) {
	n := s.Controller.RetryAllFailed()
	writeJSON(w, map[string]any{"ok": true, "count": n})
}

func (s *Server) handleStopFlashing(w http.ResponseWriter, _ *http.Request) {
	n := s.Controller.StopAllFlashing()
	writeJSON(w, map[string]any{"ok": true, "count": n})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MaxConcurrent   int    `json:"max_concurrent"`
		AutoRetryReplug *bool  `json:"auto_retry_replug"`
		Mode            string `json:"mode"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.Controller.SetConfig(body.MaxConcurrent, body.AutoRetryReplug, body.Mode)
	writeJSON(w, map[string]any{
		"ok":                true,
		"mode":              s.Controller.Mode(),
		"max_concurrent":    s.Controller.Flasher.MaxConcurrent(),
		"auto_retry_replug": s.Controller.AutoRetryReplug(),
	})
}

func (s *Server) handleOpenDir(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Target string `json:"target"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	dir := ""
	if body.Target == "logs" && s.Controller.EventLog != nil {
		dir = s.Controller.EventLog.Dir
	} else if s.Controller.Reports != nil {
		dir = s.Controller.Reports.Dir
	}
	if dir != "" {
		OpenPath(dir)
	}
	writeJSON(w, map[string]any{"ok": dir != "", "dir": dir})
}

func (s *Server) handleUpdateState(w http.ResponseWriter, _ *http.Request) {
	if s.Updater == nil {
		writeJSON(w, map[string]any{"error": "updater unavailable"})
		return
	}
	writeJSON(w, s.Updater.Status())
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if s.Updater == nil {
		writeJSON(w, map[string]any{"ok": false, "error": "更新客户端未初始化"})
		return
	}
	st, err := s.Updater.Check(r.Context())
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "status": st})
}

func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	if s.Updater == nil {
		writeJSON(w, map[string]any{"ok": false, "error": "更新客户端未初始化"})
		return
	}
	zipPath, rev, err := s.Updater.DownloadFirmwarePackage(r.Context())
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	newPkg, err := pkgbundle.LoadFromFile(zipPath)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "固件包校验失败：" + err.Error()})
		return
	}
	s.Controller.SwapPackage(newPkg)
	writeJSON(w, map[string]any{
		"ok":      true,
		"rev":     rev,
		"status":  s.Updater.Status(),
		"message": fmt.Sprintf("已热切换至签名固件包 R%d（工测 v%s）", rev, newPkg.Manifest.Firmware),
	})
}

func (s *Server) handleUpdateApplyTool(w http.ResponseWriter, r *http.Request) {
	if s.Updater == nil {
		writeJSON(w, map[string]any{"ok": false, "error": "更新客户端未初始化"})
		return
	}
	p, ver, err := s.Updater.DownloadDesktop(r.Context())
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	OpenPath(filepath.Dir(p))
	writeJSON(w, map[string]any{"ok": true, "path": p, "version": ver, "status": s.Updater.Status()})
}

func (s *Server) handleShutdown(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"ok": true})
	if s.OnShutdown != nil {
		go func() {
			time.Sleep(150 * time.Millisecond)
			s.OnShutdown()
		}()
	}
}
