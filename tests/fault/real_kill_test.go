//go:build linux

// 真实 SIGKILL 用例：生产 journal 读取路径（tailJournal / searchJournal / Download
// 的 exportLines）通过 exec.CommandContext 真实拉起 `journalctl` 子进程；测试用 PATH
// 上的 journalctl 替身，等它登记 PID 后从外部 kill -9（等价于内核 OOM killer /
// 运维强杀），断言：
//  1. 生产方法返回可读的 E_UPSTREAM，不是静默成功、不是超时；
//  2. 结果体为空（失败不返回半截 tail/search/export）；
//  3. 生产 runner 已 Wait 回收该 PID（kill(pid,0)=ESRCH）；
//  4. 导出路径（logs.download）在子进程被杀后不创建导出目录、不落半写文件。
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

// fakeJournalctlWaitToBeKilled 是 journalctl 替身：先登记自身 PID，再 exec sleep
// 等待外部 kill -9。生产 tailJournal 启动并 Wait 的就是这个 PID（exec 不换 PID）。
const fakeJournalctlWaitToBeKilled = `#!/bin/sh
printf '%s\n' "$$" > "$(dirname "$0")/journalctl.pid"
echo "替身 journalctl 已启动，等待 SIGKILL" >&2
exec sleep 30
`

// realJournalRegistry 构造只含一条 journal 来源的注册表；journal 来源不接受路径，
// 读取完全依赖生产代码执行 PATH 中的 journalctl。
func realJournalRegistry() *logic.Registry {
	return logic.NewRegistry([]logic.SourceSpec{{Name: "journal", Type: logic.SourceTypeJournal}})
}

// installFakeJournalctl 把 journalctl 替身放进临时目录并置顶 PATH；
// 返回 PID 文件路径（替身自己写，测试只读）。
func installFakeJournalctl(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeExecutable(t, filepath.Join(dir, "journalctl"), fakeJournalctlWaitToBeKilled)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return filepath.Join(dir, "journalctl.pid")
}

// killJournalctlStandIn 等替身登记 PID 并 kill -9；返回被杀的 PID。
func killJournalctlStandIn(t *testing.T, pidPath string) int {
	t.Helper()
	pid := waitPIDFile(t, pidPath, realReadyTimeout)
	// 先证真：进程活着才谈得上「被 kill -9 杀死」。
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("journalctl 替身 pid=%d 在注入前已不存在（%v），PID 文件可能是陈旧值", pid, err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill -9 真实子进程 pid=%d 失败：%v", pid, err)
	}
	return pid
}

// TestRealKill9JournalctlTailReadableFailure 真实 SIGKILL（logs.tail journal 路径）：
// 生产 tailJournal 拉起的 journalctl 子进程被外部 kill -9 → 可读 E_UPSTREAM + 无结果体。
func TestRealKill9JournalctlTailReadableFailure(t *testing.T) {
	requireRealFault(t)
	requireBin(t, "sleep", "复现命令 `sh -c 'printf \"%s\\n\" \"$$\" > journalctl.pid; exec sleep 30'` + `kill -9 <pid>`")
	registry := realJournalRegistry()
	pidPath := installFakeJournalctl(t)

	started := time.Now()
	out := runFaultCall(func() (bool, string, string) {
		result, ferr := registry.Tail(logic.TailRequest{Source: "journal", Lines: 5})
		if ferr != nil {
			return result != nil, ferr.Code, ferr.Message
		}
		return result != nil, "", ""
	})
	pid := killJournalctlStandIn(t, pidPath)
	outcome := awaitFaultCall(t, out)
	elapsed := time.Since(started)

	requireReadableFailure(t, outcome, logic.CodeUpstream, "journalctl")
	// journalTailTimeout 是 10s；被杀的子进程必须立即收敛，落到超时分支说明 SIGKILL 没生效。
	if elapsed > 5*time.Second {
		t.Fatalf("真实 SIGKILL 后方法耗时 %s，超过 5s（疑似落到 journalctl 读取超时分支）", elapsed)
	}
	if strings.Contains(outcome.message, "超时") {
		t.Fatalf("错误落到超时分支，说明子进程不是被 SIGKILL 终止的：%q", outcome.message)
	}
	requireProcessReaped(t, pid)

	t.Logf("真实 SIGKILL 证据（journal tail）：生产 tailJournal 拉起真实子进程 pid=%d 并 kill -9；"+
		"logs.tail 返回 %s（%q）；结果体为空；kill(pid,0)=ESRCH；耗时 %s",
		pid, outcome.code, outcome.message, elapsed.Round(time.Millisecond))
}

// TestRealKill9JournalctlSearchReadableFailure 真实 SIGKILL（logs.search journal 路径）：
// 生产 searchJournal 拉起的 journalctl 子进程被外部 kill -9 → 可读 E_UPSTREAM + 无结果体。
func TestRealKill9JournalctlSearchReadableFailure(t *testing.T) {
	requireRealFault(t)
	requireBin(t, "sleep", "复现命令 `sh -c 'printf \"%s\\n\" \"$$\" > journalctl.pid; exec sleep 30'` + `kill -9 <pid>`")
	registry := realJournalRegistry()
	pidPath := installFakeJournalctl(t)

	started := time.Now()
	out := runFaultCall(func() (bool, string, string) {
		result, ferr := registry.Search(logic.SearchRequest{Source: "journal", Query: "fault"})
		if ferr != nil {
			return result != nil, ferr.Code, ferr.Message
		}
		return result != nil, "", ""
	})
	pid := killJournalctlStandIn(t, pidPath)
	outcome := awaitFaultCall(t, out)
	elapsed := time.Since(started)

	requireReadableFailure(t, outcome, logic.CodeUpstream, "journalctl")
	if elapsed > 5*time.Second {
		t.Fatalf("真实 SIGKILL 后方法耗时 %s，超过 5s（疑似落到 journalctl 查询超时分支）", elapsed)
	}
	if strings.Contains(outcome.message, "超时") {
		t.Fatalf("错误落到超时分支，说明子进程不是被 SIGKILL 终止的：%q", outcome.message)
	}
	requireProcessReaped(t, pid)

	t.Logf("真实 SIGKILL 证据（journal search）：生产 searchJournal 拉起真实子进程 pid=%d 并 kill -9；"+
		"logs.search 返回 %s（%q）；结果体为空；kill(pid,0)=ESRCH；耗时 %s",
		pid, outcome.code, outcome.message, elapsed.Round(time.Millisecond))
}

// TestRealKill9JournalDownloadNoHalfWrite 真实 SIGKILL（logs.download journal 导出路径）：
// 生产导出在 exportLines 阶段就被杀 → E_UPSTREAM 且导出目录/文件零残留（无半写）。
func TestRealKill9JournalDownloadNoHalfWrite(t *testing.T) {
	requireRealFault(t)
	requireBin(t, "sleep", "复现命令 `sh -c 'printf \"%s\\n\" \"$$\" > journalctl.pid; exec sleep 30'` + `kill -9 <pid>`")
	registry := realJournalRegistry()
	pidPath := installFakeJournalctl(t)
	stateDir := filepath.Join(t.TempDir(), "state")

	out := runFaultCall(func() (bool, string, string) {
		result, ferr := registry.Download(logic.DownloadRequest{Source: "journal", Lines: 5, StateDir: stateDir})
		if ferr != nil {
			return result != nil, ferr.Code, ferr.Message
		}
		return result != nil, "", ""
	})
	pid := killJournalctlStandIn(t, pidPath)
	outcome := awaitFaultCall(t, out)

	requireReadableFailure(t, outcome, logic.CodeUpstream, "journalctl")
	if strings.Contains(outcome.message, "超时") {
		t.Fatalf("错误落到超时分支，说明子进程不是被 SIGKILL 终止的：%q", outcome.message)
	}
	requireProcessReaped(t, pid)
	// 无半写：失败发生在导出目录创建之前，state 目录必须不存在；也不存在任何 .log/.tmp。
	if _, err := os.Stat(stateDir); !os.IsNotExist(err) {
		t.Fatalf("导出子进程被杀后仍创建了 state 目录（有半写风险）：stat err=%v", err)
	}
	if residue, err := filepath.Glob(filepath.Join(stateDir, "exports", "*")); err != nil || len(residue) != 0 {
		t.Fatalf("导出失败后仍残留文件：%v（err=%v）", residue, err)
	}

	t.Logf("真实 SIGKILL 证据（journal download）：生产 exportLines 拉起真实子进程 pid=%d 并 kill -9；"+
		"logs.download 返回 %s（%q）；结果体为空；kill(pid,0)=ESRCH；导出目录不存在（零半写）",
		pid, outcome.code, outcome.message)
}
