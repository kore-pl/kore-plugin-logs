package logic

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"
)

// journal 搜索窗口：未显式给 since 时只扫描最近 searchWindowDefaultWidth（7 天），
// 可用 KORE_LOG_SEARCH_WINDOW 覆盖（1h–720h，非法值回落默认并 WARN）。
// 目的：系统 journal 可达数 GiB，全量 --grep 会正面撞上 journalSearchTimeout。
const (
	searchWindowEnv          = "KORE_LOG_SEARCH_WINDOW"
	searchWindowDefaultWidth = 168 * time.Hour
	searchWindowMinWidth     = time.Hour
	searchWindowMaxWidth     = 720 * time.Hour
)

// 窗口来源，用于响应 window_source 字段披露生效窗口的可信来源。
const (
	windowSourceDefault = "default"
	windowSourceEnv     = "env"
	windowSourceSince   = "since"
)

// searchWindow 是一次 journal 搜索实际生效的扫描窗口：
// since 是生效下界，width 是配置的窗口宽度（显式 since 时为零，不按固定宽度描述），
// source 标明来源（default / env / since），note 是写进响应 note 的披露文案。
type searchWindow struct {
	since  time.Time
	width  time.Duration
	source string
	note   string
}

// windowText 返回窗口宽度文本；显式 since 没有固定宽度时返回空串。
func (w searchWindow) windowText() string {
	if w.width <= 0 {
		return ""
	}
	return w.width.String()
}

// sinceText 返回生效下界的 RFC3339（UTC）；零值返回空串。
func (w searchWindow) sinceText() string {
	if w.since.IsZero() {
		return ""
	}
	return w.since.UTC().Format(time.RFC3339)
}

// label 是人类可读的窗口来源描述，用于超时错误信息。
func (w searchWindow) label() string {
	switch w.source {
	case windowSourceSince:
		return "显式 since=" + w.sinceText()
	case windowSourceEnv:
		return searchWindowEnv + "=" + w.windowText()
	default:
		return "默认 " + w.labelWidth()
	}
}

// labelWidth 是带天数的宽度标签，如 "168h0m0s（7 天）"。
func (w searchWindow) labelWidth() string { return widthLabel(w.width) }

// widthLabel 把窗口宽度格式化成 "168h0m0s（7 天）"；非整天时长只给原始时长。
func widthLabel(width time.Duration) string {
	if days := int(width / (24 * time.Hour)); days > 0 && width%(24*time.Hour) == 0 {
		return fmt.Sprintf("%s（%d 天）", width.String(), days)
	}
	return width.String()
}

// shrinkHint 是窗口维度的排障建议：显式 since 与配置窗口指向不同的收窄方式。
func (w searchWindow) shrinkHint() string {
	if w.source == windowSourceSince {
		return "建议传入更近的显式 since"
	}
	return "建议把 " + searchWindowEnv + " 调小（1h–720h）"
}

// resolveSearchWindow 解析生效窗口，优先级：显式 since > KORE_LOG_SEARCH_WINDOW > 默认 168h。
// raw / present 是环境变量的值与是否设置；非法值回落默认并调用一次 warn（调用方接 WARN 日志）。
// now 由调用方注入，保证 --since 参数与披露文案可测试。
func resolveSearchWindow(explicit time.Time, now time.Time, raw string, present bool, warn func(string)) searchWindow {
	if !explicit.IsZero() {
		return searchWindow{
			since:  explicit,
			source: windowSourceSince,
			note:   "journal 搜索下界来自显式 since=" + explicit.UTC().Format(time.RFC3339),
		}
	}
	raw = strings.TrimSpace(raw)
	if !present || raw == "" {
		return searchWindow{
			since:  now.Add(-searchWindowDefaultWidth),
			width:  searchWindowDefaultWidth,
			source: windowSourceDefault,
			note: "journal 搜索未给显式 since，默认只扫描最近 " +
				searchWindowDefaultWidth.String() + "（7 天）；可用 " +
				searchWindowEnv + " 调整（1h–720h）",
		}
	}
	if width, ok := parseSearchWindowWidth(raw); ok {
		return searchWindow{
			since:  now.Add(-width),
			width:  width,
			source: windowSourceEnv,
			note:   "journal 搜索窗口 " + widthLabel(width) + " 来自 " + searchWindowEnv,
		}
	}
	msg := fmt.Sprintf("%s=%q 非法（须 1h–720h 的时长，如 168h），已回落默认 %s（7 天）",
		searchWindowEnv, clipRunes(raw, 64), searchWindowDefaultWidth)
	if warn != nil {
		warn(msg)
	}
	return searchWindow{
		since:  now.Add(-searchWindowDefaultWidth),
		width:  searchWindowDefaultWidth,
		source: windowSourceDefault,
		note:   msg,
	}
}

// parseSearchWindowWidth 解析并校验窗口时长：必须带单位（time.ParseDuration），
// 且落在 1h–720h 闭区间内；解析失败或越界均视为非法。
func parseSearchWindowWidth(raw string) (time.Duration, bool) {
	width, err := time.ParseDuration(raw)
	if err != nil {
		return 0, false
	}
	if width < searchWindowMinWidth || width > searchWindowMaxWidth {
		return 0, false
	}
	return width, true
}

// effectiveSearchWindow 是生产入口：读取环境变量并解析生效窗口（显式 since 优先）。
func effectiveSearchWindow(explicit time.Time, now time.Time) searchWindow {
	raw, present := os.LookupEnv(searchWindowEnv)
	return resolveSearchWindow(explicit, now, raw, present, searchWindowWarn)
}

// searchWindowWarn 把窗口回落提示写到 stderr 的 WARN 出口；stdout 留给协议帧。
func searchWindowWarn(msg string) {
	slog.Warn("日志搜索窗口配置非法，已回落默认窗口", "detail", msg)
}

// applySearchWindow 把生效窗口写进 journal 搜索响应：window / window_source / since 供
// 调用方判断命中范围，note 用一句话解释窗口从哪来。
func applySearchWindow(result *SearchResult, win searchWindow) {
	result.Window = win.windowText()
	result.WindowSource = win.source
	result.Since = win.sinceText()
	result.Note = win.note
}

// clipRunes 按字符截断过长文本，避免非法配置值把日志/响应撑爆。
func clipRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}
