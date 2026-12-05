//go:build linux

// 真实故障套件（task-154）的公共夹具：环境门控、skip 原文打印、真实方法调用与残留断言。
//
// 三类真实注入——真实子进程 SIGKILL、真实内核 ENOSPC、真实 cgroup 内存软限——都由
// KORE_REAL_FAULT=1 门控：未开启时 `go test ./tests/fault/...` 只跑进程内合成用例，
// 真实用例打印 skip 原因（含可复现命令）后跳过。skip 不是通过；真实注入由
// `KORE_REAL_FAULT=1 go test -count=1 ./tests/fault/...` 单独验收。
package fault

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	// realFaultGate 是真实故障套件的环境门控：只有值为 "1" 时才真正注入。
	realFaultGate = "KORE_REAL_FAULT"

	// realCallBudget 是注入故障后等待方法收敛的上限：故障方法必须返回，不能挂住。
	realCallBudget = 30 * time.Second

	// realReadyTimeout 是等待替身把自身 PID 写入文件的上限。
	realReadyTimeout = 10 * time.Second
)

// requireRealFault 检查门控；未开启时 skip 并打印原因。
// 原因用 fmt.Printf 主动打印：不加 -v 的 `go test` 不显示 Skip 消息，门控跳过必须在
// 默认输出里可见——否则「静默跳过」和「真的通过」在日志上无法区分。
func requireRealFault(t *testing.T) {
	t.Helper()
	if os.Getenv(realFaultGate) == "1" {
		return
	}
	reason := fmt.Sprintf(
		"环境门控未开启：只有 %s=1 才运行真实故障用例；当前 %s=%q（默认 go test 不碰真实子进程/内核 ENOSPC/cgroup 内存软限）",
		realFaultGate, realFaultGate, os.Getenv(realFaultGate))
	fmt.Printf("[SKIP] %s: %s\n", t.Name(), reason)
	t.Skip(reason)
}

// skipRealFault 打印 skip 原因（含复现命令与原始输出）并跳过当前用例。
func skipRealFault(t *testing.T, reason string) {
	t.Helper()
	fmt.Printf("[SKIP] %s: %s\n", t.Name(), reason)
	t.Skip(reason)
}

// requireBin 返回 PATH 中的可执行文件绝对路径；缺失时 skip 并打印复现命令。
func requireBin(t *testing.T, name, hint string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		skipRealFault(t, fmt.Sprintf("不可用环境：PATH 中无 %s（%v）；%s", name, err, hint))
	}
	return path
}

// writeExecutable 写一个 0755 的可执行脚本文件，返回其绝对路径。
func writeExecutable(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("写入可执行替身脚本 %s 失败：%v", path, err)
	}
	return path
}

// faultOutcome 是一次真实方法调用的可观察结果：是否返回结果体、协议错误码与可读消息。
// 用字符串承载错误码/消息，夹具不依赖 logic 的错误类型。
type faultOutcome struct {
	hasResult bool
	code      string
	message   string
}

// runFaultCall 在 goroutine 里执行一次真实方法调用；调用方先把真实子进程跑起来、
// 注入故障，再收结果。
func runFaultCall(fn func() (hasResult bool, code, message string)) <-chan faultOutcome {
	out := make(chan faultOutcome, 1)
	go func() {
		hasResult, code, message := fn()
		out <- faultOutcome{hasResult: hasResult, code: code, message: message}
	}()
	return out
}

// awaitFaultCall 在预算内收结果；超时即失败（真实故障注入后方法必须收敛）。
func awaitFaultCall(t *testing.T, out <-chan faultOutcome) faultOutcome {
	t.Helper()
	select {
	case outcome := <-out:
		return outcome
	case <-time.After(realCallBudget):
		t.Fatalf("真实故障注入后方法 %s 内未返回（挂住）", realCallBudget)
		return faultOutcome{}
	}
}

// requireReadableFailure 断言「失败但可读、绝不静默成功」：
// 不得返回结果体、必须有协议错误码、message 非空且含指定片段。
func requireReadableFailure(t *testing.T, outcome faultOutcome, wantCode string, wantMessage ...string) {
	t.Helper()
	if outcome.code == "" {
		t.Fatalf("真实故障注入后方法返回成功（静默成功），结果体存在=%v（%s）", outcome.hasResult, outcome.message)
	}
	if outcome.hasResult {
		t.Fatalf("失败时不得返回结果体：code=%q message=%q", outcome.code, outcome.message)
	}
	if outcome.code != wantCode {
		t.Fatalf("错误码 = %q，期望 %q（message=%q）", outcome.code, wantCode, outcome.message)
	}
	if strings.TrimSpace(outcome.message) == "" {
		t.Fatalf("错误码 %q 带空 message：错误不可读", outcome.code)
	}
	for _, want := range wantMessage {
		if !strings.Contains(outcome.message, want) {
			t.Fatalf("错误信息 %q 未含 %q", outcome.message, want)
		}
	}
}

// waitPIDFile 等待替身进程把自身 PID 写进文件（真实子进程已 exec 起来的证据）。
func waitPIDFile(t *testing.T, path string, timeout time.Duration) int {
	t.Helper()
	pid, err := readPIDFile(path, timeout)
	if err != nil {
		t.Fatalf("等待替身登记 PID 失败：%v", err)
	}
	return pid
}

// readPIDFile 轮询读取 PID 文件，直到超时。
func readPIDFile(path string, timeout time.Duration) (int, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			var pid int
			if _, scanErr := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); scanErr == nil && pid > 0 {
				return pid, nil
			}
			lastErr = fmt.Errorf("PID 文件内容非法：%q", string(data))
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("等待 %s 超时（%s）：%v", path, timeout, lastErr)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// requireProcessReaped 断言进程已被生产 runner 的 Wait 回收：kill(pid, 0) 必须是 ESRCH。
func requireProcessReaped(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("真实子进程 pid=%d 未被回收（kill(pid,0)=%v，期望 ESRCH）", pid, err)
	}
}

// errText 把 error 压成一行，nil 时返回 "nil"（skip 证据不丢）。
func errText(err error) string {
	if err == nil {
		return "nil"
	}
	return strings.Join(strings.Fields(err.Error()), " ")
}

// lastLine 取多行输出的最后一条非空行（错误里带原文，不刷屏）。
func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return ""
}

// readDirNames 返回目录内全部条目名；目录不可读按失败处理（残留断言不能吞错）。
func readDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取目录 %s 失败：%v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}
