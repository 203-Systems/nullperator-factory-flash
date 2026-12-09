// Package webui serves the embedded offline factory station web UI and local REST API.
package webui

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"time"

	"nullperator-factory-tool/internal/worker"
)

//go:embed static/index.html
var indexHTML []byte

type Server struct {
	Controller *worker.BatchController
	OnShutdown func()
	srv        *http.Server
	url        string
}

func New(ctrl *worker.BatchController, onShutdown func()) *Server {
	return &Server{
		Controller: ctrl,
		OnShutdown: onShutdown,
	}
}

func (s *Server) Start(host string, port int) (string, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/api/ping", s.handlePing)
	mux.HandleFunc("/api/state", s.handleState)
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

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(indexHTML)
}

func (s *Server) handlePing(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{
		"ok":       true,
		"app":      "nullperator-factory-tool",
		"firmware": s.Controller.Package.Manifest.Firmware,
	})
}

func (s *Server) handleState(w http.ResponseWriter, _ *http.Request) {
	c := s.Controller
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
	writeJSON(w, map[string]any{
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
			"firmware": c.Package.Manifest.Firmware,
			"launcher": c.Package.Manifest.LauncherRelease.Version,
			"product":  c.Package.Manifest.ProductRelease.Version,
		},
		"slots": views,
		"logs":  logs,
	})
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

func (s *Server) handleShutdown(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"ok": true})
	if s.OnShutdown != nil {
		go func() {
			time.Sleep(150 * time.Millisecond)
			s.OnShutdown()
		}()
	}
}

func OpenBrowser(url string) {
	switch runtime.GOOS {
	case "darwin":
		_ = exec.Command("open", url).Start()
	case "windows":
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	default:
		_ = exec.Command("xdg-open", url).Start()
	}
}

func OpenPath(dir string) {
	switch runtime.GOOS {
	case "darwin":
		_ = exec.Command("open", dir).Start()
	case "windows":
		_ = exec.Command("explorer", dir).Start()
	default:
		_ = exec.Command("xdg-open", dir).Start()
	}
}
