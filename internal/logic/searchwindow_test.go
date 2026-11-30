package logic

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// fixedNow 是窗口用例的固定「当前时刻」，保证 --since 与披露文案可逐字断言。
var fixedNow = time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC)

// unsetEnv 临时删除环境变量并在用例结束后恢复（t.Setenv 只能设置不能删除）。
func unsetEnv(t *testing.T, key string) {
	t.Helper()
	previous, existed := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("删除环境变量 %s 失败: %v", key, err)
	}
	t.Cleanup(func() {
		if existed {
			_ = os.Setenv(key, previous)
			return
		}
		_ = os.Unsetenv(key)
	})
}

// TestResolveSearchWindowDefault 覆盖未配置时的默认窗口：最近 7 天、来源 default、
// --since 参数为 now-168h，且不产生 WARN。
func TestResolveSearchWindowDefault(t *testing.T) {
	warns := []string{}
	win := resolveSearchWindow(time.Time{}, fixedNow, "", false, func(msg string) { warns = append(warns, msg) })

	if win.width != 168*time.Hour || win.source != windowSourceDefault {
		t.Fatalf("window=%v source=%s，期望 168h/default", win.width, win.source)
	}
	wantSince := fixedNow.Add(-168 * time.Hour)
	if !win.since.Equal(wantSince) {
		t.Fatalf("since=%v，期望 %v", win.since, wantSince)
	}
	if got := win.windowText(); got != "168h0m0s" {
		t.Fatalf("window=%q，期望 168h0m0s", got)
	}
	if got := win.sinceText(); got != "2026-11-24T06:00:00Z" {
		t.Fatalf("since=%q，期望 2026-11-24T06:00:00Z", got)
	}
	if !strings.Contains(win.note, "7 天") || !strings.Contains(win.note, searchWindowEnv) {
		t.Fatalf("note=%q，期望披露默认窗口与配置项", win.note)
	}
	if len(warns) != 0 {
		t.Fatalf("默认路径不应 WARN，got %q", warns)
	}

	// 默认窗口必须真的落进 journalctl 参数，而不只是展示字段。
	args := journalSearchArgs("kore", win.since)
	if !slices.Contains(args, "--since=2026-11-24T06:00:00Z") {
		t.Fatalf("args=%q，期望包含默认窗口 --since", args)
	}
}

// TestResolveSearchWindowEnv 覆盖合法环境值（含边界 1h / 720h 与两侧空白）。
func TestResolveSearchWindowEnv(t *testing.T) {
	cases := []struct {
		raw   string
		width time.Duration
	}{
		{"1h", time.Hour},
		{"24h", 24 * time.Hour},
		{"168h", 168 * time.Hour},
		{"720h", 720 * time.Hour},
		{" 24h ", 24 * time.Hour},
	}
	for _, tc := range cases {
		win := resolveSearchWindow(time.Time{}, fixedNow, tc.raw, true, func(msg string) {
			t.Fatalf("合法值 %q 不应 WARN: %s", tc.raw, msg)
		})
		if win.width != tc.width || win.source != windowSourceEnv {
			t.Fatalf("raw=%q window=%v source=%s，期望 %v/env", tc.raw, win.width, win.source, tc.width)
		}
		if !win.since.Equal(fixedNow.Add(-tc.width)) {
			t.Fatalf("raw=%q since=%v，期望 %v", tc.raw, win.since, fixedNow.Add(-tc.width))
		}
		if !strings.Contains(win.note, searchWindowEnv) {
			t.Fatalf("raw=%q note=%q，期望披露配置来源", tc.raw, win.note)
		}
	}
}

// TestResolveSearchWindowInvalidFallsBack 覆盖非法值回落默认并 WARN 一次：
// 解析失败、低于 1h、高于 720h 都算非法。
func TestResolveSearchWindowInvalidFallsBack(t *testing.T) {
	cases := []string{"abc", "30m", "59m59s", "721h", "0s", "-1h", "168", "7d", "1H"}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			warns := []string{}
			win := resolveSearchWindow(time.Time{}, fixedNow, raw, true, func(msg string) { warns = append(warns, msg) })
			if win.width != 168*time.Hour || win.source != windowSourceDefault {
				t.Fatalf("raw=%q window=%v source=%s，期望回落 168h/default", raw, win.width, win.source)
			}
			if len(warns) != 1 {
				t.Fatalf("raw=%q WARN 次数=%d，期望 1", raw, len(warns))
			}
			for _, want := range []string{searchWindowEnv, "非法", "168h0m0s"} {
				if !strings.Contains(warns[0], want) {
					t.Fatalf("raw=%q WARN=%q，期望包含 %q", raw, warns[0], want)
				}
			}
			if win.note != warns[0] {
				t.Fatalf("note=%q 应披露回落原因 %q", win.note, warns[0])
			}
		})
	}
}

// TestResolveSearchWindowExplicitSinceWins 覆盖显式 since 优先：环境变量合法也不生效，
// 窗口宽度为空、下界严格等于显式值，且不产生 WARN。
func TestResolveSearchWindowExplicitSinceWins(t *testing.T) {
	explicit := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	win := resolveSearchWindow(explicit, fixedNow, "24h", true, func(msg string) {
		t.Fatalf("显式 since 路径不应 WARN: %s", msg)
	})
	if win.source != windowSourceSince || !win.since.Equal(explicit) {
		t.Fatalf("source=%s since=%v，期望 since/%v", win.source, win.since, explicit)
	}
	if win.width != 0 || win.windowText() != "" {
		t.Fatalf("显式 since 不应带固定窗口宽度，width=%v window=%q", win.width, win.windowText())
	}
	if got := win.sinceText(); got != "2026-11-01T00:00:00Z" {
		t.Fatalf("since=%q，期望 2026-11-01T00:00:00Z", got)
	}
	args := journalSearchArgs("kore", win.since)
	if !slices.Contains(args, "--since=2026-11-01T00:00:00Z") {
		t.Fatalf("args=%q，期望包含显式 since", args)
	}
	if slices.Contains(args, "--since=2026-11-30T06:00:00Z") {
		t.Fatalf("args=%q，环境变量窗口不应覆盖显式 since", args)
	}
}

// TestEffectiveSearchWindowReadsEnv 覆盖生产入口真的读 KORE_LOG_SEARCH_WINDOW，
// 且未设置时回到默认 7 天。
func TestEffectiveSearchWindowReadsEnv(t *testing.T) {
	t.Setenv(searchWindowEnv, "24h")
	win := effectiveSearchWindow(time.Time{}, fixedNow)
	if win.width != 24*time.Hour || win.source != windowSourceEnv {
		t.Fatalf("window=%v source=%s，期望 24h/env", win.width, win.source)
	}

	unsetEnv(t, searchWindowEnv)
	win = effectiveSearchWindow(time.Time{}, fixedNow)
	if win.width != 168*time.Hour || win.source != windowSourceDefault {
		t.Fatalf("未设置时 window=%v source=%s，期望 168h/default", win.width, win.source)
	}

	// 显式 since 优先于环境变量，生产入口同样成立。
	explicit := fixedNow.Add(-30 * 24 * time.Hour)
	win = effectiveSearchWindow(explicit, fixedNow)
	if win.source != windowSourceSince || !win.since.Equal(explicit) {
		t.Fatalf("source=%s since=%v，期望显式 since 优先", win.source, win.since)
	}
}

// TestEffectiveSearchWindowInvalidWarns 覆盖非法环境值真的经 slog 输出 WARN 级别日志。
func TestEffectiveSearchWindowInvalidWarns(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	t.Setenv(searchWindowEnv, "abc")
	win := effectiveSearchWindow(time.Time{}, fixedNow)
	if win.width != 168*time.Hour || win.source != windowSourceDefault {
		t.Fatalf("window=%v source=%s，期望回落 168h/default", win.width, win.source)
	}
	got := buf.String()
	for _, want := range []string{"level=WARN", searchWindowEnv, "非法"} {
		if !strings.Contains(got, want) {
			t.Fatalf("WARN 日志=%q，期望包含 %q", got, want)
		}
	}
}

// TestJournalSearchTimeoutMessage 覆盖超时文案：带生效窗口、已扫描字节与可执行建议；
// 不启动 journalctl、不扫真实 journal。
func TestJournalSearchTimeoutMessage(t *testing.T) {
	now := fixedNow
	cases := []struct {
		name   string
		win    searchWindow
		wanted []string
	}{
		{
			name: "默认窗口",
			win:  resolveSearchWindow(time.Time{}, now, "", false, nil),
			wanted: []string{
				"journalctl 查询超时", "默认 168h0m0s（7 天）", "已扫描 4096 字节",
				"建议把 " + searchWindowEnv + " 调小", "更精确的关键词",
			},
		},
		{
			name: "环境变量窗口",
			win:  resolveSearchWindow(time.Time{}, now, "24h", true, nil),
			wanted: []string{
				searchWindowEnv + "=24h0m0s", "已扫描 4096 字节", "建议把 " + searchWindowEnv + " 调小",
			},
		},
		{
			name: "显式 since",
			win:  resolveSearchWindow(time.Unix(1700000000, 0).UTC(), now, "24h", true, nil),
			wanted: []string{
				"显式 since=2023-11-14T22:13:20Z", "建议传入更近的显式 since",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ferr := journalSearchTimeoutError(tc.win, 4096)
			if ferr.Code != CodeUpstream {
				t.Fatalf("code=%s，期望 %s", ferr.Code, CodeUpstream)
			}
			for _, want := range tc.wanted {
				if !strings.Contains(ferr.Message, want) {
					t.Fatalf("message=%q，期望包含 %q", ferr.Message, want)
				}
			}
		})
	}
}

// TestApplySearchWindowDisclosure 覆盖响应披露字段：默认 / 环境 / 显式三种来源。
func TestApplySearchWindowDisclosure(t *testing.T) {
	defaultWin := resolveSearchWindow(time.Time{}, fixedNow, "", false, nil)
	result := &SearchResult{Source: "journal", File: "journal"}
	applySearchWindow(result, defaultWin)
	if result.Window != "168h0m0s" || result.WindowSource != windowSourceDefault {
		t.Fatalf("window=%q source=%q，期望 168h0m0s/default", result.Window, result.WindowSource)
	}
	if result.Since != "2026-11-24T06:00:00Z" || result.Note == "" {
		t.Fatalf("since=%q note=%q，期望披露下界与说明", result.Since, result.Note)
	}

	envWin := resolveSearchWindow(time.Time{}, fixedNow, "24h", true, nil)
	result = &SearchResult{Source: "journal"}
	applySearchWindow(result, envWin)
	if result.Window != "24h0m0s" || result.WindowSource != windowSourceEnv {
		t.Fatalf("window=%q source=%q，期望 24h0m0s/env", result.Window, result.WindowSource)
	}

	explicitWin := resolveSearchWindow(fixedNow.Add(-30*24*time.Hour), fixedNow, "", false, nil)
	result = &SearchResult{Source: "journal"}
	applySearchWindow(result, explicitWin)
	if result.Window != "" || result.WindowSource != windowSourceSince {
		t.Fatalf("window=%q source=%q，期望空窗口/since", result.Window, result.WindowSource)
	}
	if result.Since != "2026-11-01T06:00:00Z" {
		t.Fatalf("since=%q，期望 2026-11-01T06:00:00Z", result.Since)
	}
}

// TestSearchFileSourceHasNoWindowFields 覆盖文件来源不套用 journal 窗口：
// 整文件扫描，window/window_source/since 保持为空。
func TestSearchFileSourceHasNoWindowFields(t *testing.T) {
	registry := fileRegistry(t, writeTempFile(t, "ERROR boom\n"))
	result := mustSearch(t, registry, SearchRequest{Source: "app", Query: "error"})
	if result.Count != 1 {
		t.Fatalf("count=%d，期望 1", result.Count)
	}
	if result.Window != "" || result.WindowSource != "" || result.Since != "" {
		t.Fatalf("文件来源不应带窗口字段: window=%q source=%q since=%q",
			result.Window, result.WindowSource, result.Since)
	}
}

// TestParseSearchWindowWidth 覆盖窗口解析的合法/非法边界。
func TestParseSearchWindowWidth(t *testing.T) {
	valid := map[string]time.Duration{
		"1h":    time.Hour,
		"720h":  720 * time.Hour,
		"2h30m": 2*time.Hour + 30*time.Minute,
	}
	for raw, want := range valid {
		got, ok := parseSearchWindowWidth(raw)
		if !ok || got != want {
			t.Fatalf("raw=%q got=%v ok=%v，期望 %v/true", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"", "0", "59m", "720h1s", "abc", "7d", "-1h", "168"} {
		if _, ok := parseSearchWindowWidth(raw); ok {
			t.Fatalf("raw=%q 应判为非法", raw)
		}
	}
}

// fakeJournalctl 在临时目录放一个 journalctl 替身脚本并置于 PATH 最前：脚本把收到的参数
// 逐行写入 KORE_FAKE_JOURNAL_ARGS 指向的文件，再输出一行固定内容。journal 搜索用例因此
// 不读取真实 journal，也不依赖宿主是否安装 journalctl。
func fakeJournalctl(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("journalctl 替身脚本仅适用于 unix")
	}
	argsFile := filepath.Join(t.TempDir(), "journalctl-args.txt")
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$KORE_FAKE_JOURNAL_ARGS\"\n" +
		"printf '%s\\n' '2026-11-02T00:00:00+0800 host app[1]: needle'\n"
	if err := os.WriteFile(filepath.Join(dir, "journalctl"), []byte(script), 0o700); err != nil {
		t.Fatalf("写 journalctl 替身失败: %v", err)
	}
	t.Setenv("KORE_FAKE_JOURNAL_ARGS", argsFile)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsFile
}

// journalctlArgs 读替身脚本记录的参数；脚本未执行时返回空串。
func journalctlArgs(t *testing.T, argsFile string) string {
	t.Helper()
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		t.Fatalf("读 journalctl 参数失败: %v", err)
	}
	return string(raw)
}

// TestSearchJournalSinceWins 覆盖协议显式 since 优先：即使 KORE_LOG_SEARCH_WINDOW 合法也
// 不生效，生效窗口来源为 since、响应披露该下界，且 journalctl 参数带同一 --since。
func TestSearchJournalSinceWins(t *testing.T) {
	argsFile := fakeJournalctl(t)
	t.Setenv(searchWindowEnv, "24h")
	registry := NewRegistry([]SourceSpec{{Name: "journal", Type: SourceTypeJournal}})
	explicit := "2026-11-01T00:00:00Z"
	result := mustSearch(t, registry, SearchRequest{Source: "journal", Query: "needle", Since: explicit})
	if result.WindowSource != windowSourceSince || result.Since != explicit || result.Window != "" {
		t.Fatalf("window=%q source=%q since=%q，期望空窗口/since/%s",
			result.Window, result.WindowSource, result.Since, explicit)
	}
	if args := journalctlArgs(t, argsFile); !strings.Contains(args, "--since="+explicit) {
		t.Fatalf("journalctl 参数=%q，期望包含 --since=%s", args, explicit)
	}
}

// TestSearchJournalDefaultWindowFromProtocol 覆盖不传 since：按默认 168h 窗口扫描，
// 响应 window_source=default 且 journalctl 参数带默认下界。
func TestSearchJournalDefaultWindowFromProtocol(t *testing.T) {
	argsFile := fakeJournalctl(t)
	unsetEnv(t, searchWindowEnv)
	registry := NewRegistry([]SourceSpec{{Name: "journal", Type: SourceTypeJournal}})
	result := mustSearch(t, registry, SearchRequest{Source: "journal", Query: "needle"})
	if result.Window != "168h0m0s" || result.WindowSource != windowSourceDefault || result.Since == "" {
		t.Fatalf("window=%q source=%q since=%q，期望 168h0m0s/default/非空下界",
			result.Window, result.WindowSource, result.Since)
	}
	if args := journalctlArgs(t, argsFile); !strings.Contains(args, "--since=") {
		t.Fatalf("journalctl 参数=%q，期望默认窗口落进 --since", args)
	}
	lower, err := time.Parse(time.RFC3339, result.Since)
	if err != nil {
		t.Fatalf("响应 since=%q 不是 RFC3339: %v", result.Since, err)
	}
	if delta := time.Since(lower.Add(searchWindowDefaultWidth)); delta > 2*time.Minute || delta < -2*time.Minute {
		t.Fatalf("默认下界 %s 与 now-168h 偏差过大: %v", result.Since, delta)
	}
}

// TestSearchSinceInvalidProtocol 覆盖非法 since：返回可读 E_INVALID，且不启动 journalctl。
func TestSearchSinceInvalidProtocol(t *testing.T) {
	argsFile := fakeJournalctl(t)
	registry := NewRegistry([]SourceSpec{{Name: "journal", Type: SourceTypeJournal}})
	_, ferr := registry.Search(SearchRequest{Source: "journal", Query: "needle", Since: "yesterday"})
	if ferr == nil || ferr.Code != CodeInvalid || !strings.Contains(ferr.Message, "since 必须是 RFC3339") {
		t.Fatalf("ferr=%v，期望 E_INVALID + since RFC3339 提示", ferr)
	}
	if args := journalctlArgs(t, argsFile); args != "" {
		t.Fatalf("非法 since 不应启动 journalctl，实际参数=%q", args)
	}
}

// TestSearchFileSourceIgnoresSince 覆盖文件来源：显式 since 不走时间过滤，整文件扫描语义不变。
func TestSearchFileSourceIgnoresSince(t *testing.T) {
	registry := fileRegistry(t, writeTempFile(t, "alpha\nneedle\n"))
	result := mustSearch(t, registry, SearchRequest{Source: "app", Query: "needle", Since: "2026-11-01T00:00:00Z"})
	if result.Count != 1 || result.Window != "" || result.WindowSource != "" || result.Since != "" {
		t.Fatalf("result=%+v，期望文件来源照常命中且不带窗口字段", result)
	}
}
