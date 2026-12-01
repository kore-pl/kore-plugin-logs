//go:build linux

// 真实超时用例（task-157）：生产 journal 读取路径（searchJournal / tailJournal /
// Download 的 exportLines）通过 exec.CommandContext 真实拉起 PATH 上的慢 journalctl
// 替身——替身每秒吐一行含关键词的日志、存活远超生产预算（search 15s /
// tail·download 10s），由生产 context.WithTimeout 在预算到期时真实 SIGKILL 并 Wait
// 回收子进程。断言：
//  1. 方法在预算内返回可读的 E_UPSTREAM 超时文案（「journalctl 查询超时（窗口 …）」
//     「journalctl 读取超时」——合成注入路径只产出「方法执行超时（timeout）」，
//     文案即真伪判别）；
//  2. 结果体为空：超时前已真实读入的命中行不得作为半截结果返回（无半写）；
//  3. 生产 runner 已 Wait 回收该 PID（kill(pid,0)=ESRCH）；
//  4. 导出路径在 exportLines 阶段超时后不创建导出目录、不落半写文件。
//
// 生产超时预算是常量（journalSearchTimeout=15s / journalTailTimeout=10s），本卡
// 不用 -overlay 缩预算、不改生产代码——真跑直接用生产预算，慢替身远超预算即可。
//
// 门控：默认 `go test` 打印 skip 原因后跳过；真实注入由
// `KORE_REAL_FAULT=1 go test -count=1 ./tests/fault/...` 单独验收。
package fault

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pengtang1024/kore-plugin-logs/internal/logic"
)

// fakeJournalctlSlowUpstream 是慢上游 journalctl 替身：登记自身 PID 后，每秒吐一行
// 含关键词的日志行、循环 120 次（存活 ≥120s，远超生产 10s/15s 预算）。生产超时由
// exec.CommandContext 在预算到期时对该 PID 发 SIGKILL 终止；shell 被杀后在途的
// sleep 子进程成为孤儿并继承 stdout ≤1s，EOF 因此最多延迟 1s 到达，不影响断言。
const fakeJournalctlSlowUpstream = `#!/bin/sh
printf '%s\n' "$$" > "$(dirname "$0")/journalctl.pid"
i=0
while [ "$i" -lt 120 ]; do
  echo "2026-12-01T13:00:00+08:00 kore-plugin-logs: fault 慢上游命中行 $i"
  i=$((i+1))
  sleep 1
done
`

// installSlowJournalctl 把慢上游替身放进临时目录并置顶 PATH；返回 PID 文件路径
// （替身自己写，测试只读）。
func installSlowJournalctl(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeExecutable(t, filepath.Join(dir, "journalctl"), fakeJournalctlSlowUpstream)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return filepath.Join(dir, "journalctl.pid")
}

// startRealTimeoutCall 真实调用前先证真：替身必须已被生产代码拉起且存活
// （PID 已登记且 kill(pid,0) 探活成功），否则后续「生产预算等满 → 超时杀死 → 回收」
// 的因果链不成立。
func startRealTimeoutCall(t *testing.T, pidPath string, fn func() (bool, string, string)) (int, <-chan faultOutcome) {
	t.Helper()
	out := runFaultCall(fn)
	pid := waitPIDFile(t, pidPath, realReadyTimeout)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("journalctl 替身 pid=%d 刚登记即不可探活（%v），PID 文件可能是陈旧值", pid, err)
	}
	return pid, out
}

// requireTimeoutBudget 断言方法耗时落在生产预算区间：至少 budget-2s（证明生产预算
// 真的等满，不是秒回错误），至多 budget+8s（证明超时后立即收敛，没有额外挂起；
// 上限宽容了孤儿 sleep 让 EOF 延迟的 ≤1s 与调度抖动）。
func requireTimeoutBudget(t *testing.T, elapsed time.Duration, budget time.Duration) {
	t.Helper()
	if elapsed < budget-2*time.Second {
		t.Fatalf("方法耗时 %s，未达生产预算 %s-2s：疑似未走真实生产超时路径", elapsed, budget)
	}
	if elapsed > budget+8*time.Second {
		t.Fatalf("方法耗时 %s，超出生产预算 %s+8s：超时后未及时收敛", elapsed, budget)
	}
}

// TestRealTimeoutJournalSearchProduction15s 真实慢上游（logs.search journal 路径）：
// 慢替身每秒吐命中行，生产 journalSearchTimeout=15s 预算到期 → E_UPSTREAM 查询超时
// （窗口 + 已扫描 + 收窄建议），超时前读入的命中行不返回（无半写），子进程被生产
// 超时杀死并回收。
func TestRealTimeoutJournalSearchProduction15s(t *testing.T) {
	requireRealFault(t)
	requireBin(t, "sleep", "复现命令 `sh -c 'while true; do echo fault 行; sleep 1; done'`（生产 15s 预算到期后由 exec.CommandContext 终止）")
	registry := realJournalRegistry()
	pidPath := installSlowJournalctl(t)
	// 窗口环境变量置空：窗口来源钉在 default（「默认 168h0m0s（7 天）」），断言可复现。
	t.Setenv("KORE_LOG_SEARCH_WINDOW", "")

	started := time.Now()
	pid, out := startRealTimeoutCall(t, pidPath, func() (bool, string, string) {
		result, ferr := registry.Search(logic.SearchRequest{Source: "journal", Query: "fault"})
		if ferr != nil {
			return result != nil, ferr.Code, ferr.Message
		}
		return result != nil, "", ""
	})
	outcome := awaitFaultCall(t, out)
	elapsed := time.Since(started)

	requireReadableFailure(t, outcome, logic.CodeUpstream,
		"journalctl 查询超时", "已扫描", "KORE_LOG_SEARCH_WINDOW", "168h0m0s（7 天）")
	// 慢上游已真实吐出行并被读入：已扫描字节数必须 > 0（0 说明超时前没有真实数据流）。
	if strings.Contains(outcome.message, "已扫描 0 字节") {
		t.Fatalf("超时错误显示已扫描 0 字节：慢上游的命中行没有被真实读入：%q", outcome.message)
	}
	requireTimeoutBudget(t, elapsed, 15*time.Second)
	requireProcessReaped(t, pid)

	t.Logf("真实超时证据（journal search）：慢上游替身 pid=%d 每秒吐行，生产 journalSearchTimeout=15s 到期后 "+
		"exec.CommandContext 终止；logs.search 耗时 %s，返回 %s（%q）；结果体为空（已读入的命中行不返回）；"+
		"kill(pid,0)=ESRCH",
		pid, elapsed.Round(time.Millisecond), outcome.code, outcome.message)
}

// TestRealTimeoutJournalTailProduction10s 真实慢上游（logs.tail journal 路径）：
// 慢替身每秒吐行，生产 journalTailTimeout=10s 预算到期 → E_UPSTREAM「journalctl
// 读取超时」，结果体为空，子进程被生产超时杀死并回收。
func TestRealTimeoutJournalTailProduction10s(t *testing.T) {
	requireRealFault(t)
	requireBin(t, "sleep", "复现命令 `sh -c 'while true; do echo fault 行; sleep 1; done'`（生产 10s 预算到期后由 exec.CommandContext 终止）")
	registry := realJournalRegistry()
	pidPath := installSlowJournalctl(t)

	started := time.Now()
	pid, out := startRealTimeoutCall(t, pidPath, func() (bool, string, string) {
		result, ferr := registry.Tail(logic.TailRequest{Source: "journal", Lines: 5})
		if ferr != nil {
			return result != nil, ferr.Code, ferr.Message
		}
		return result != nil, "", ""
	})
	outcome := awaitFaultCall(t, out)
	elapsed := time.Since(started)

	requireReadableFailure(t, outcome, logic.CodeUpstream, "journalctl 读取超时")
	requireTimeoutBudget(t, elapsed, 10*time.Second)
	requireProcessReaped(t, pid)

	t.Logf("真实超时证据（journal tail）：慢上游替身 pid=%d 每秒吐行，生产 journalTailTimeout=10s 到期后 "+
		"exec.CommandContext 终止；logs.tail 耗时 %s，返回 %s（%q）；结果体为空；kill(pid,0)=ESRCH",
		pid, elapsed.Round(time.Millisecond), outcome.code, outcome.message)
}

// TestRealTimeoutJournalDownloadNoHalfWrite 真实慢上游（logs.download journal 导出
// 路径）：生产 exportLines → tailJournal 拉起的子进程读到生产 10s 预算到期 →
// E_UPSTREAM「journalctl 读取超时」，且导出目录/文件零残留（无半写）。
func TestRealTimeoutJournalDownloadNoHalfWrite(t *testing.T) {
	requireRealFault(t)
	requireBin(t, "sleep", "复现命令 `sh -c 'while true; do echo fault 行; sleep 1; done'`（生产 10s 预算到期后由 exec.CommandContext 终止）")
	registry := realJournalRegistry()
	pidPath := installSlowJournalctl(t)
	stateDir := filepath.Join(t.TempDir(), "state")

	started := time.Now()
	pid, out := startRealTimeoutCall(t, pidPath, func() (bool, string, string) {
		result, ferr := registry.Download(logic.DownloadRequest{Source: "journal", Lines: 5, StateDir: stateDir})
		if ferr != nil {
			return result != nil, ferr.Code, ferr.Message
		}
		return result != nil, "", ""
	})
	outcome := awaitFaultCall(t, out)
	elapsed := time.Since(started)

	requireReadableFailure(t, outcome, logic.CodeUpstream, "journalctl 读取超时")
	requireTimeoutBudget(t, elapsed, 10*time.Second)
	requireProcessReaped(t, pid)
	// 无半写：exportLines 超时发生在导出目录创建之前，state 目录必须不存在；也不存在任何残留。
	if _, err := os.Stat(stateDir); !os.IsNotExist(err) {
		t.Fatalf("导出子进程超时被杀后仍创建了 state 目录（有半写风险）：stat err=%v", err)
	}
	if residue, err := filepath.Glob(filepath.Join(stateDir, "exports", "*")); err != nil || len(residue) != 0 {
		t.Fatalf("导出超时后仍残留文件：%v（err=%v）", residue, err)
	}

	t.Logf("真实超时证据（journal download）：生产 exportLines 拉起慢上游替身 pid=%d，生产 10s 预算到期后 "+
		"exec.CommandContext 终止；logs.download 耗时 %s，返回 %s（%q）；结果体为空；kill(pid,0)=ESRCH；"+
		"导出目录不存在（零半写）",
		pid, elapsed.Round(time.Millisecond), outcome.code, outcome.message)
}
