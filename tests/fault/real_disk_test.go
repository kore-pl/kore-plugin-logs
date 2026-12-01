//go:build linux

// 真实 ENOSPC 用例：把生产写路径放到 64 KiB tmpfs 上，让内核返回 ENOSPC。
//
//  1. 导出（logs.download）：源日志在 tmpfs 之外，导出内容 200 KiB+ 真实写进
//     <state>/exports 的临时文件；内核 ENOSPC 后生产路径必须返回可读 E_INTERNAL、
//     并清理 0 字节占位文件与临时文件（导出目录 0 残留）。
//  2. 切割历史（logs.maintain 的 copytruncate）：活跃日志在 64 KiB tmpfs 上，
//     预填到只剩 <16 KiB 后触发按天切割；复制历史文件失败时必须在结果里给出
//     内核 errno 原文、删除半成品目标文件、且活跃文件不被截断（不丢日志）。
//
// 挂 64 KiB tmpfs 需要 CAP_SYS_ADMIN，因此父用例用 `unshare -rm` 复跑本测试二进制、
// 只执行子用例；父进程只做环境探测与结论转述，子进程里的断言全是硬失败（不 skip），
// 避免「子进程 skip、父进程 exit 0」的假通过。门控：KORE_REAL_FAULT=1；默认 skip。
package fault

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/pengtang1024/kore-plugin-logs/internal/logic"
)

const (
	// realENOSPCExportChildEnv 把「已在 user+mount 命名空间内」与 tmpfs 目录传给
	// 复用的测试二进制（导出场景）。
	realENOSPCExportChildEnv = "KORE_REAL_LOGS_ENOSPC_EXPORT_DIR"
	// realENOSPCMaintainChildEnv 是切割场景的同一传递变量。
	realENOSPCMaintainChildEnv = "KORE_REAL_LOGS_ENOSPC_MAINTAIN_DIR"

	// realENOSPCExportChildCase / realENOSPCMaintainChildCase 是子用例过滤表达式。
	realENOSPCExportChildCase   = "^TestRealENOSPCExportNoHalfWrite$"
	realENOSPCMaintainChildCase = "^TestRealENOSPCMaintainRotationNoHalfWrite$"

	// realENOSPCTmpfsSize 是 tmpfs 容量：放得下目录项，远小于一次导出/历史复制。
	realENOSPCTmpfsSize = "64k"

	// realENOSPCFloodBytes 是控制组写入的字节数（512 KiB ≫ 64 KiB 限额）。
	realENOSPCFloodBytes = 512 << 10
)

// TestRealENOSPCExportNoHalfWrite 真实 ENOSPC（logs.download 导出写盘）：
// 64 KiB tmpfs 上写 200 KiB+ 导出内容 → E_INTERNAL/errno + 零半写残留。
func TestRealENOSPCExportNoHalfWrite(t *testing.T) {
	requireRealFault(t)
	if dir := os.Getenv(realENOSPCExportChildEnv); dir != "" {
		requireENOSPCExport(t, dir)
		return
	}
	runENOSPCInNamespace(t, realENOSPCExportChildEnv, realENOSPCExportChildCase)
}

// TestRealENOSPCMaintainRotationNoHalfWrite 真实 ENOSPC（logs.maintain 切割历史）：
// 64 KiB tmpfs 预填到只剩 <16 KiB 后复制 16 KiB 活跃日志 → 复制失败；
// 结果带 errno 原文、半成品目标被清理、活跃文件保持原样（未被截断）。
func TestRealENOSPCMaintainRotationNoHalfWrite(t *testing.T) {
	requireRealFault(t)
	if dir := os.Getenv(realENOSPCMaintainChildEnv); dir != "" {
		requireENOSPCMaintain(t, dir)
		return
	}
	runENOSPCInNamespace(t, realENOSPCMaintainChildEnv, realENOSPCMaintainChildCase)
}

// runENOSPCInNamespace 在 `unshare -rm` 内挂 64 KiB tmpfs 并复跑指定子用例。
// 环境探测失败（无 user namespace / tmpfs 限额）时 skip 并打印复现命令与原文。
func runENOSPCInNamespace(t *testing.T, childEnv, childCase string) {
	t.Helper()
	unshare := requireBin(t, "unshare", "复现命令 `unshare -rm sh -c 'mount -t tmpfs -o size=64k tmpfs <dir> && dd if=/dev/zero of=<dir>/x bs=1024 count=512'`")
	sh := requireBin(t, "sh", "复现命令 `sh -c 'dd if=/dev/zero of=/dev/full bs=1024 count=1'`")
	binary, err := os.Executable()
	if err != nil {
		t.Fatalf("定位测试二进制失败：%v", err)
	}
	dir := t.TempDir()

	// 环境探测：同一命名空间里挂 64 KiB tmpfs 并写 512 KiB，必须拿到内核 ENOSPC。
	probe := `mount -t tmpfs -o size=` + realENOSPCTmpfsSize + ` tmpfs "$1" || exit 97
dd if=/dev/zero of="$1/probe.bin" bs=1024 count=` + strconv.Itoa(realENOSPCFloodBytes>>10) + ` 2>&1
status=$?
rm -f "$1/probe.bin"
exit $status`
	probeOut, probeErr := exec.Command(unshare, "-rm", sh, "-c", probe, "sh", dir).CombinedOutput()
	if probeErr == nil || !strings.Contains(string(probeOut), "No space left on device") {
		skipRealFault(t, "不可用环境：user+mount 命名空间或 tmpfs 限额不可用（退出："+
			errText(probeErr)+"；原文："+lastLine(string(probeOut))+"）；复现命令 `unshare -rm sh -c 'mount -t tmpfs -o size=64k tmpfs <dir> && dd if=/dev/zero of=<dir>/x bs=1024 count=512'`")
	}

	// 子用例：同一二进制在新命名空间内只跑本用例，断言落在生产写路径上。
	child := `mount -t tmpfs -o size=` + realENOSPCTmpfsSize + ` tmpfs "$1" || exit 97
exec "$2" -test.run="$3" -test.v -test.timeout=120s`
	cmd := exec.Command(unshare, "-rm", sh, "-c", child, "sh", dir, binary, childCase)
	cmd.Env = append(os.Environ(), realFaultGate+"=1", childEnv+"="+dir)
	childOut, childErr := cmd.CombinedOutput()
	if childErr != nil {
		t.Fatalf("真实 ENOSPC 子用例失败（退出 %v）：\n%s", childErr, childOut)
	}
	if !strings.Contains(string(childOut), "真实 ENOSPC 证据") {
		t.Fatalf("子用例退出 0 但没有 ENOSPC 证据标记（skip 不等于通过）：\n%s", childOut)
	}
	for _, line := range strings.Split(string(childOut), "\n") {
		if strings.Contains(line, "真实 ENOSPC 证据") {
			t.Logf("子用例证据：%s", strings.TrimSpace(line))
		}
	}
}

// requireENOSPCExport 是命名空间内的子用例：在已挂 64 KiB tmpfs 的 state 目录上
// 走生产 logs.download 的真实写盘路径，断言内核 ENOSPC 被读成可读错误且无半写。
func requireENOSPCExport(t *testing.T, stateDir string) {
	t.Helper()
	totalBytes := requireTmpfsLimit(t, stateDir)

	// 源日志放在 tmpfs 之外（正常文件系统），内容远大于 64 KiB。
	sourceDir := t.TempDir()
	active := filepath.Join(sourceDir, "app.log")
	payload := []byte(strings.Repeat("2026-12-01T00:00:00Z app 导出内容填充填充填充填充填充\n", 6000))
	if err := os.WriteFile(active, payload, 0o600); err != nil {
		t.Fatalf("写源日志失败：%v", err)
	}

	registry := logic.NewRegistry([]logic.SourceSpec{{Name: "app", Path: active, Type: logic.SourceTypeFile}})
	result, ferr := registry.Download(logic.DownloadRequest{Source: "app", Lines: 5000, StateDir: stateDir})
	if ferr == nil || result != nil {
		t.Fatalf("磁盘满时导出应失败且不返回结果体：result=%+v ferr=%v", result, ferr)
	}
	if ferr.Code != logic.CodeInternal {
		t.Fatalf("错误码 = %q，期望 %q（message=%q）", ferr.Code, logic.CodeInternal, ferr.Message)
	}
	if !strings.Contains(strings.ToLower(ferr.Message), "no space left on device") {
		t.Fatalf("错误信息未含内核 ENOSPC 原文（应至少出现 no space left on device）：%q", ferr.Message)
	}
	if strings.Contains(ferr.Message, "超时") {
		t.Fatalf("ENOSPC 场景落到超时分支（写失败应当立即返回）：%q", ferr.Message)
	}

	// 无半写：导出目录已创建但必须 0 残留（占位 0 字节文件、.tmp-* 都清掉）。
	exportsDir := filepath.Join(stateDir, "exports")
	names := readDirNames(t, exportsDir)
	if len(names) != 0 {
		t.Fatalf("导出失败后仍有残留：%v（期望 exports 目录为空）", names)
	}
	if residue, err := filepath.Glob(filepath.Join(exportsDir, "*.log")); err != nil || len(residue) != 0 {
		t.Fatalf("导出失败后仍残留 .log：%v（err=%v）", residue, err)
	}

	t.Logf("真实 ENOSPC 证据（导出）：tmpfs 容量 %d 字节；源日志 %d 字节；"+
		"logs.download 返回 %s（%q）；exports 目录 0 残留",
		totalBytes, len(payload), ferr.Code, ferr.Message)
}

// requireENOSPCMaintain 是命名空间内的子用例：在 64 KiB tmpfs 上预填到只剩 <16 KiB，
// 触发生产 logs.maintain 的 copytruncate 切割；复制历史文件失败必须 errno 可读、
// 删除半成品、活跃文件不截断。
func requireENOSPCMaintain(t *testing.T, sourceDir string) {
	t.Helper()
	totalBytes := requireTmpfsLimit(t, sourceDir)

	active := filepath.Join(sourceDir, "app.log")
	activeBody := bytes.Repeat([]byte("0123456789abcdef"), 1024) // 16 KiB
	if err := os.WriteFile(active, activeBody, 0o600); err != nil {
		t.Fatalf("写活跃日志失败：%v", err)
	}

	// 预填 tmpfs 到只剩 8 KiB：16 KiB 的历史复制必然 ENOSPC。
	var stat syscall.Statfs_t
	if err := syscall.Statfs(sourceDir, &stat); err != nil {
		t.Fatalf("statfs %s 失败：%v", sourceDir, err)
	}
	freeBytes := int64(stat.Bavail) * int64(stat.Bsize)
	ballastSize := freeBytes - 8192
	if ballastSize < int64(len(activeBody)) {
		t.Fatalf("tmpfs 可用空间不足以构造切割失败场景：free=%d ballast=%d", freeBytes, ballastSize)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "ballast.bin"), make([]byte, ballastSize), 0o600); err != nil {
		t.Fatalf("预填 tmpfs 失败（构造 ENOSPC 场景）：%v", err)
	}

	stateDir := t.TempDir() // 保留策略/回收区在 tmpfs 之外，只有日志目录受限额约束。
	registry := logic.NewRegistry([]logic.SourceSpec{{Name: "app", Path: active, Type: logic.SourceTypeFile}})
	result, ferr := registry.Maintain(logic.MaintainRequest{Source: "app", StateDir: stateDir})
	if ferr != nil {
		t.Fatalf("单个来源切割失败应落在 Skipped 而不是整体错误（设计语义）：%v", ferr)
	}
	if result == nil || len(result.Sources) != 1 {
		t.Fatalf("result=%+v，期望恰好一条来源动作", result)
	}
	action := result.Sources[0]
	if !strings.Contains(action.Skipped, "自动切割复制失败") {
		t.Fatalf("skipped=%q，期望明示自动切割复制失败", action.Skipped)
	}
	if !strings.Contains(strings.ToLower(action.Skipped), "no space left on device") {
		t.Fatalf("skipped 未含内核 ENOSPC 原文，可读性不足：%q", action.Skipped)
	}
	if result.Rotated != 0 {
		t.Fatalf("切割失败却报告 rotated=%d，失败被记成成功", result.Rotated)
	}

	// 无半写：半成品目标文件已删除；活跃文件保持 16 KiB（复制失败不得先截断）。
	if rotated, err := filepath.Glob(filepath.Join(sourceDir, "app.log.2*")); err != nil || len(rotated) != 0 {
		t.Fatalf("切割失败后仍残留历史文件：%v（err=%v）", rotated, err)
	}
	raw, err := os.ReadFile(active)
	if err != nil || !bytes.Equal(raw, activeBody) {
		t.Fatalf("活跃日志被改动（复制失败不得截断）：len=%d err=%v", len(raw), err)
	}
	names := readDirNames(t, sourceDir)
	if len(names) != 2 || names[0] != "app.log" || names[1] != "ballast.bin" {
		t.Fatalf("tmpfs 目录残留=%v，期望只有 app.log 与 ballast.bin", names)
	}

	t.Logf("真实 ENOSPC 证据（切割历史）：tmpfs 容量 %d 字节；活跃日志 %d 字节；"+
		"logs.maintain 返回 Skipped=%q；半成品历史文件 0 残留；活跃文件保持 %d 字节",
		totalBytes, len(activeBody), action.Skipped, len(raw))
}

// requireTmpfsLimit 断言目录确实是 ≤128 KiB 的 tmpfs 限额（不是普通目录）。
func requireTmpfsLimit(t *testing.T, dir string) uint64 {
	t.Helper()
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		t.Fatalf("statfs %s 失败：%v", dir, err)
	}
	totalBytes := stat.Blocks * uint64(stat.Bsize)
	if totalBytes == 0 || totalBytes > 128<<10 {
		t.Fatalf("目录容量 = %d 字节，期望 ≤128 KiB 的 tmpfs 限额（限额未生效）", totalBytes)
	}
	return totalBytes
}
