package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pengtang1024/kore-plugin-logs/internal/logic"
	"github.com/pengtang1024/kore/pkg/pluginapi"
)

// TestCleanZeroParamWriteIsNotInvalid 是 G-33 判据 A1（写操作零参数不得返回
// E_INVALID）的 in-process 回归证明。
//
// 为什么选 logs.clean：它是 info.json 声明的 system:admin 写方法，而且契约上
// 「不传任何参数」就是最真实、最安全的默认动作——
//   - source 省略 = 所有已登记的文件来源（不猜某个具体来源，避免替用户选错目标）；
//   - dry_run 缺省 = true（安全优先，只列清单不动文件）；
//   - confirm 缺省 = false（破坏性操作必须显式确认）。
//
// 这正是前端「先预演清理」那一步：零参数不是畸形输入，而是有意为之的
// 「无条件安全预演」，结果必须是正常的执行结果，而不是 E_INVALID。
//
// 为什么不用 rotate / retention.set / clean.restore 做零参数断言：它们分别要求
// confirm=true、source、回收区里有已隔离的文件，空对象返回 E_INVALID 是正确的
// 「缺必填字段」提示，强行让它们成功只会制造「猜目标」的 UX 事故。
//
// 全程 in-process + fake 级替身：dispatch() 直调（与 serve 同一入口），来源注册表
// 只指向 t.TempDir() 下的文件，stateDir 也是 t.TempDir()，不读真实日志、不碰
// 回收区真实文件、不执行命令、不联网、不需要 root（G-29）。
func TestCleanZeroParamWriteIsNotInvalid(t *testing.T) {
	// fake 级替身：一条登记来源 + 一个超过默认 30 天保留期的切割文件，全部落在 t.TempDir()。
	logDir := t.TempDir()
	stateDir := t.TempDir()
	active := filepath.Join(logDir, "app.log")
	// 2020 年的切割文件，mtime 也回拨到 2020：默认策略保留 30 天，必定命中「超过保留天数」候选。
	rotated := filepath.Join(logDir, "app.log.20200101T000000Z")
	if err := os.WriteFile(active, []byte("active\n"), 0o600); err != nil {
		t.Fatalf("写假活跃日志失败: %v", err)
	}
	if err := os.WriteFile(rotated, []byte("old rotated line\n"), 0o600); err != nil {
		t.Fatalf("写假切割文件失败: %v", err)
	}
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(rotated, old, old); err != nil {
		t.Fatalf("回拨假切割文件 mtime 失败: %v", err)
	}

	cfg := testConfig()
	cfg.registry = logic.NewRegistry([]logic.SourceSpec{
		{Name: "app", Path: active, Type: logic.SourceTypeFile},
	})
	cfg.stateDir = stateDir

	// 与真实请求同一入口：零参数写操作 logs.clean {}（完全不传字段）。
	req := &pluginapi.Request{
		Type: pluginapi.TypeRequest, ID: "zp-clean", ReqID: "zp-clean",
		Method: "logs.clean", Params: json.RawMessage(`{}`),
	}
	response, shutdown := dispatch(req, &cfg, testLogger())
	if shutdown {
		t.Fatal("零参数写操作不应触发 kore.shutdown")
	}
	if response == nil {
		t.Fatal("dispatch 返回 nil 响应")
	}
	// A1 允许 success / E_NEED_ROOT / E_UNAVAILABLE / E_CONFIRM_REQUIRED；
	// 本用例零参数预演的真实契约是成功，任何 E_INVALID 都是回归。
	if response.Error != nil {
		if response.Error.Code == pluginapi.E_INVALID {
			t.Fatalf("零参数写返回 E_INVALID（违反 G-33 A1）: %s", response.Error.Message)
		}
		t.Fatalf("零参数写返回不允许的错误: code=%s message=%s", response.Error.Code, response.Error.Message)
	}

	var result struct {
		DryRun     bool `json:"dry_run"`
		Candidates []struct {
			File string `json:"file"`
		} `json:"candidates"`
		Moved []string `json:"moved"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatalf("解析零参数写结果失败: %v (%s)", err, response.Result)
	}
	// 证明执行平面真的跑到了清理逻辑（不是被参数校验挡回后的假成功）：
	// 默认策略下假切割文件被列为候选，dry_run 默认 true 且没有任何文件被移动。
	if !result.DryRun {
		t.Fatalf("零参数 clean 应默认 dry_run=true，实际 %+v", result)
	}
	found := false
	for _, cand := range result.Candidates {
		if cand.File == filepath.Base(rotated) {
			found = true
		}
	}
	if !found {
		t.Fatalf("fake 执行面未识别到预置的切割文件，疑似未走到清理逻辑: %s", response.Result)
	}
	if len(result.Moved) != 0 {
		t.Fatalf("零参数 dry_run 不应移动任何文件，实际 moved=%v", result.Moved)
	}
	if _, err := os.Stat(rotated); err != nil {
		t.Fatalf("假切割文件被改动（零参数预演不得动文件）: %v", err)
	}
}
