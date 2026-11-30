package logic

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// journalToken 从 journal 行里挑一个较长 ASCII 词作为 search 关键词；挑不到返回空。
func journalToken(line string) string {
	best := ""
	for _, field := range strings.Fields(line) {
		if len(field) < 4 || len(field) > 40 {
			continue
		}
		ascii := true
		for i := 0; i < len(field); i++ {
			c := field[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == '[' || c == ']') {
				ascii = false
				break
			}
		}
		if ascii && len(field) > len(best) {
			best = field
		}
	}
	return best
}

// TestJournalSource 覆盖 journal 来源的探测、tail、stats 与 search；
// 环境无 journalctl 或 journal 不可读/为空时跳过（Tier B 允许）。
func TestJournalSource(t *testing.T) {
	registry := NewRegistry([]SourceSpec{{Name: "journal", Path: "", Type: SourceTypeJournal}})
	sources, ferr := registry.Sources(FaultNone)
	if ferr != nil {
		t.Fatalf("Sources 意外错误: %v", ferr)
	}
	status := sources.Sources[0]
	if !status.Exists {
		t.Skip("未安装 journalctl，跳过 journal 用例")
	}
	if !status.Readable {
		t.Skipf("journal 不可读: %s", status.Note)
	}
	if status.Type != SourceTypeJournal || status.File != "journal" {
		t.Fatalf("status=%+v", status)
	}

	stats := mustStats(t, registry, "journal")
	if stats.Lines != nil || stats.Readable != true || stats.Path != "journal/journal" {
		t.Fatalf("stats=%+v", stats)
	}

	tail := mustTail(t, registry, TailRequest{Source: "journal", Lines: 5})
	if tail.Count == 0 {
		t.Skip("journal 无条目，跳过 tail/search 断言")
	}
	if tail.Count > 5 || tail.File != "journal" {
		t.Fatalf("tail=%+v", tail)
	}
	for _, entry := range tail.Entries {
		if entry.Text == "" {
			t.Fatalf("journal 条目为空: %+v", entry)
		}
	}

	token := journalToken(tail.Entries[tail.Count-1].Text)
	if token == "" {
		t.Skip("无法从 journal 行提取关键词")
	}
	// 测试侧注入扫描下界：以最新条目行首时间回推 2 分钟作为 --since 窗口。
	// 系统 journal 可达数 GiB，全量 --grep 扫描与 15s 搜索超时正面相撞（既有环境性 flake）；
	// 窗口只覆盖最新条目所在的一小段，命中断言不变。
	newest := tail.Entries[tail.Count-1]
	entryTime, err := time.Parse(time.RFC3339, newest.Time)
	if err != nil {
		t.Skipf("最新 journal 条目缺少可解析的 RFC3339 时间戳（%q），跳过 search 断言: %v", newest.Time, err)
	}
	search := mustSearch(t, registry, SearchRequest{Source: "journal", Keyword: token, Limit: 5, Since: entryTime.Add(-2 * time.Minute).Format(time.RFC3339)})
	if search.Count == 0 {
		t.Fatalf("journal search keyword=%q 无命中", token)
	}
	if search.Matches[0].LineNo < 1 || search.Matches[0].Text == "" {
		t.Fatalf("matches=%+v", search.Matches)
	}
}

// TestJournalSearchArgs 锁定 journalctl 搜索参数：生产默认（since 零值）不得追加 --since，
// 保持原有全量扫描语义；测试注入窗口时在最前追加 --since，且关键词按字面转义。
func TestJournalSearchArgs(t *testing.T) {
	base := journalSearchArgs("kore[1]", time.Time{})
	wantBase := []string{"-q", "--no-pager", "--output=short-iso", "--case-sensitive=no", `--grep=kore\[1\]`}
	if !slices.Equal(base, wantBase) {
		t.Fatalf("无 since 参数=%q，期望 %q", base, wantBase)
	}

	since := time.Date(2026, 12, 1, 5, 41, 0, 0, time.UTC)
	windowed := journalSearchArgs("kore", since)
	wantWindowed := []string{"-q", "--no-pager", "--output=short-iso", "--since=2026-12-01T05:41:00Z", "--case-sensitive=no", "--grep=kore"}
	if !slices.Equal(windowed, wantWindowed) {
		t.Fatalf("带 since 参数=%q，期望 %q", windowed, wantWindowed)
	}
}
