// Package eventlog persists daily human-readable operation logs and structured JSONL timelines.
package eventlog

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var ButtonNames = []string{"up", "down", "left", "right", "b", "a", "select", "start", "lb", "rb", "func"}

var ButtonZh = map[string]string{
	"up":     "方向上(UP)",
	"down":   "方向下(DN)",
	"left":   "方向左(LT)",
	"right":  "方向右(RT)",
	"b":      "B键(右上偏左)",
	"a":      "A键(右上角)",
	"select": "SELECT(正面左下)",
	"start":  "START(正面右下)",
	"lb":     "背面左键(LB)",
	"rb":     "背面右键(RB)",
	"func":   "FUNC(底边电源键)",
}

var TestOrder = []string{"buttons", "microphone", "midi", "sdcard", "battery", "imu", "wifi", "psram"}

var TestZh = map[string]string{
	"buttons":    "11 颗按键",
	"microphone": "板载麦克风",
	"midi":       "MIDI 回环",
	"sdcard":     "SD 卡读写",
	"battery":    "电池与充电",
	"imu":        "6 轴陀螺仪",
	"wifi":       "Wi-Fi 射频",
	"psram":      "8MB PSRAM",
}

type Entry struct {
	Timestamp string         `json:"ts"`
	Date      string         `json:"date"`
	Category  string         `json:"category"`
	MAC       string         `json:"mac"`
	Message   string         `json:"message"`
	Data      map[string]any `json:"data,omitempty"`
}

type StationLog struct {
	Dir       string
	JSONLPath string
	mu        sync.Mutex
	maxMemory int
	recent    []Entry
}

func New(dir string, maxMemory int) (*StationLog, error) {
	if maxMemory <= 0 {
		maxMemory = 500
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create log dir %s: %w", dir, err)
	}
	l := &StationLog{
		Dir:       dir,
		JSONLPath: filepath.Join(dir, "station-events.jsonl"),
		maxMemory: maxMemory,
		recent:    make([]Entry, 0, maxMemory),
	}
	l.loadTail()
	return l, nil
}

func (l *StationLog) loadTail() {
	f, err := os.Open(l.JSONLPath)
	if err != nil {
		return
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 512*1024)
	ring := make([]Entry, 0, l.maxMemory)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e Entry
		if json.Unmarshal([]byte(line), &e) == nil && e.Timestamp != "" {
			if len(ring) >= l.maxMemory {
				ring = append(ring[1:], e)
			} else {
				ring = append(ring, e)
			}
		}
	}
	l.recent = ring
}

func (l *StationLog) TodayLogPath(now time.Time) string {
	return filepath.Join(l.Dir, fmt.Sprintf("station-%s.log", now.Format("20060102")))
}

func (l *StationLog) Record(category, mac, message string, data map[string]any) Entry {
	now := time.Now()
	cat := strings.ToUpper(category)
	e := Entry{
		Timestamp: now.Format("2006-01-02 15:04:05.000"),
		Date:      now.Format("2006-01-02"),
		Category:  cat,
		MAC:       mac,
		Message:   message,
		Data:      data,
	}

	macCol := "[------------]"
	if mac != "" {
		macCol = "[" + mac + "]"
	}
	line := fmt.Sprintf("%s [%-9s] %s %s\n", e.Timestamp, cat, macCol, message)
	jsonBytes, _ := json.Marshal(e)

	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.recent) >= l.maxMemory {
		copy(l.recent, l.recent[1:])
		l.recent[len(l.recent)-1] = e
	} else {
		l.recent = append(l.recent, e)
	}

	if f, err := os.OpenFile(l.TodayLogPath(now), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		_, _ = f.WriteString(line)
		_ = f.Close()
	}
	if f, err := os.OpenFile(l.JSONLPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		_, _ = f.Write(jsonBytes)
		_, _ = f.WriteString("\n")
		_ = f.Close()
	}
	return e
}

func (l *StationLog) Recent(limit int, macFilter string) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Entry, 0, len(l.recent))
	for _, e := range l.recent {
		if macFilter != "" && e.MAC != macFilter {
			continue
		}
		out = append(out, e)
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

// TimelineSnapshot is the minimal view needed by DeviceTimelineTracker to diff state edges.
type TimelineSnapshot struct {
	ButtonsDownMask uint64
	ButtonsDoneMask uint64
	ButtonCount     int
	Results         map[string]string
	MicClicks       int
	MicLiveRMS      int
	MicPeakRMS      int
	MicReason       string
	AudioRoute      string
	HeadphoneIn     bool
	BatteryVoltage  float64
	BatteryCharge   string
	ImuWhoAmI       int
	ImuAccelG       float64
	ImuPeakGyroDps  float64
	WifiRSSI        int
	WifiAPCount     int
	PsramSizeMB     int
	PsramReason     string
	MidiMatched     int
	SdCapacityMB    int
	SdReason        string
	HoldKey         string
	HoldPercent     int
}

type DeviceTimelineTracker struct {
	MAC             string
	Log             *StationLog
	prevDown        uint64
	prevDone        uint64
	prevResults     map[string]string
	prevMicClicks   int
	prevAudioRoute  string
	prevHoldKey     string
	prevHoldBucket  int
}

func NewDeviceTimelineTracker(mac string, log *StationLog) *DeviceTimelineTracker {
	return &DeviceTimelineTracker{
		MAC:         mac,
		Log:         log,
		prevResults: map[string]string{},
	}
}

func (t *DeviceTimelineTracker) Observe(s TimelineSnapshot) {
	if t.Log == nil {
		return
	}

	// 1. Button press & release edges.
	pressed := s.ButtonsDownMask &^ t.prevDown
	released := t.prevDown &^ s.ButtonsDownMask
	newlyDone := s.ButtonsDoneMask &^ t.prevDone
	for i, name := range ButtonNames {
		bit := uint64(1) << uint(i)
		label := ButtonZh[name]
		if pressed&bit != 0 {
			t.Log.Record("BUTTON", t.MAC, "按下 "+label, map[string]any{"button": name, "action": "down"})
		}
		if released&bit != 0 {
			suffix := ""
			if newlyDone&bit != 0 {
				suffix = fmt.Sprintf("（已通过，按键 %d/%d）", s.ButtonCount, len(ButtonNames))
			}
			t.Log.Record("BUTTON", t.MAC, "松开 "+label+suffix, map[string]any{
				"button": name, "action": "up", "completed": newlyDone&bit != 0,
			})
		}
	}
	t.prevDown = s.ButtonsDownMask
	t.prevDone = s.ButtonsDoneMask

	// 2. Mic click progress.
	if s.MicClicks > t.prevMicClicks {
		t.Log.Record("MIC", t.MAC,
			fmt.Sprintf("麦克风识别到按键敲击声 %d/3 (live_rms=%d, peak=%d)", s.MicClicks, s.MicLiveRMS, s.MicPeakRMS),
			map[string]any{"clicks": s.MicClicks, "live_rms": s.MicLiveRMS})
		t.prevMicClicks = s.MicClicks
	}

	// 3. Audio output route changes.
	if s.AudioRoute != "" && s.AudioRoute != t.prevAudioRoute {
		routeZh := s.AudioRoute
		switch s.AudioRoute {
		case "speaker":
			routeZh = "板载扬声器"
		case "headphone":
			routeZh = "3.5mm 耳机(L/R交替)"
		case "off":
			routeZh = "静音待机"
		}
		t.Log.Record("AUDIO", t.MAC, "音频输出切换 -> "+routeZh, map[string]any{
			"route": s.AudioRoute, "headphone": s.HeadphoneIn,
		})
		t.prevAudioRoute = s.AudioRoute
	}

	// 4. Test verdicts.
	for _, tid := range TestOrder {
		cur := s.Results[tid]
		if cur == "" || cur == t.prevResults[tid] {
			continue
		}
		detail := ""
		switch tid {
		case "battery":
			detail = fmt.Sprintf(" (%.2fV, %s)", s.BatteryVoltage, s.BatteryCharge)
		case "imu":
			detail = fmt.Sprintf(" (WHO_AM_I=0x%02X, %.2fg, peak=%.1fdps)", s.ImuWhoAmI, s.ImuAccelG, s.ImuPeakGyroDps)
		case "wifi":
			detail = fmt.Sprintf(" (RSSI=%ddBm, AP数=%d)", s.WifiRSSI, s.WifiAPCount)
		case "psram":
			detail = fmt.Sprintf(" (%dMB, %s)", s.PsramSizeMB, s.PsramReason)
		case "midi":
			detail = fmt.Sprintf(" (回环匹配 %d 帧)", s.MidiMatched)
		case "sdcard":
			if cur == "pass" && s.SdCapacityMB >= 1024 {
				detail = fmt.Sprintf(" (%dGB 读写校验通过)", (s.SdCapacityMB+512)/1024)
			} else if s.SdCapacityMB >= 1024 {
				detail = fmt.Sprintf(" (%dGB, %s)", (s.SdCapacityMB+512)/1024, s.SdReason)
			} else if s.SdCapacityMB > 0 {
				detail = fmt.Sprintf(" (%dMB, %s)", s.SdCapacityMB, s.SdReason)
			} else {
				detail = fmt.Sprintf(" (%s)", s.SdReason)
			}
		case "microphone":
			detail = fmt.Sprintf(" (敲击 %d/3, %s)", s.MicClicks, s.MicReason)
		}
		t.Log.Record("TEST", t.MAC, fmt.Sprintf("%s(%s) -> %s%s", TestZh[tid], tid, strings.ToUpper(cur), detail),
			map[string]any{"test": tid, "result": cur})
		t.prevResults[tid] = cur
	}

	// 5. Hold progress milestones.
	bucket := (s.HoldPercent / 25) * 25
	if s.HoldKey != "" && bucket >= 25 && (s.HoldKey != t.prevHoldKey || bucket > t.prevHoldBucket) {
		label := ButtonZh[s.HoldKey]
		if label == "" {
			label = strings.ToUpper(s.HoldKey)
		}
		t.Log.Record("HOLD", t.MAC, fmt.Sprintf("长按 %s 完成激活进度 %d%%", label, bucket),
			map[string]any{"key": s.HoldKey, "percent": s.HoldPercent})
		t.prevHoldKey = s.HoldKey
		t.prevHoldBucket = bucket
	} else if s.HoldPercent == 0 && t.prevHoldBucket > 0 {
		t.prevHoldKey = ""
		t.prevHoldBucket = 0
	}
}
