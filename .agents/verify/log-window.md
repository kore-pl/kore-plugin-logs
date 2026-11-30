# journal 搜索默认窗口（task-108）

> 首行归属：`[agent:log-window]`｜仓库：`kore-plugin-logs`｜代码提交：`2cb3f1fe260854764f179984122aafed7fd352c5`
> 结论先行：journal 搜索未显式给 `since` 时**默认只扫最近 7 天（168h）**，窗口由
> `KORE_LOG_SEARCH_WINDOW` 配置（1h–720h，非法回落默认并 WARN）；生效窗口在响应与 DEBUG 日志披露，
> 15s 超时错误带窗口与建议。全量 `go test ./...`（含 e2e/boundary/fault）与 `go vet ./...` 全绿。

## 1. 窗口口径与配置

| 维度 | 值 | 位置 |
| --- | --- | --- |
| 默认窗口 | `168h`（最近 7 天） | `internal/logic/searchwindow.go:16` |
| 配置项 | 环境变量 `KORE_LOG_SEARCH_WINDOW` | `internal/logic/searchwindow.go:15` |
| 合法区间 | `1h`–`720h` 闭区间，`time.ParseDuration` 语义（必须带单位，如 `24h`/`168h`） | `internal/logic/searchwindow.go:17-18,130-140` |
| 非法处理 | 回落 `168h` + `slog.Warn` 写 stderr + 响应 `note` 披露回落原因 | `internal/logic/searchwindow.go:114-127,148-150` |
| 优先级 | 显式 `since` > `KORE_LOG_SEARCH_WINDOW` > 默认 168h | `internal/logic/searchwindow.go:88-97` |
| 生效范围 | 仅 journal 来源；file 来源仍是整文件分块扫描（行为不变） | `internal/logic/search.go:44-61` |
| journalctl 参数 | `since` 非零时追加 `--since=<RFC3339>`；生产搜索现在恒有下界 | `internal/logic/journal.go:208-214` |
| 超时 | `journalSearchTimeout = 15s` 保持不变 | `internal/logic/journal.go:22` |

- 空值/未设置视为「未配置」→ 默认窗口，不 WARN；只有**非法非空值**才 WARN。
- 超长非法值按 64 字符截断后再进日志/响应（`clipRunes`），防止配置值撑爆输出。

## 2. 响应 / 日志 / 超时披露

| 出口 | 内容 | 位置 |
| --- | --- | --- |
| 响应字段 | `window`（宽度，如 `168h0m0s`）/ `window_source`（`default`·`env`·`since`）/ `since`（UTC RFC3339 下界）/ `note`（窗口来源说明） | `internal/logic/types.go:125-132`、`internal/logic/searchwindow.go:154-160` |
| DEBUG 日志 | `logs.search source=<name> window=<宽度> window_source=<来源> since=<RFC3339>` | `internal/logic/search.go:49-50` |
| 超时错误 | `journalctl 查询超时（窗口 <来源描述>，已扫描 <N> 字节）：<收窄建议>，或改用更精确的关键词` | `internal/logic/journal.go:197-204` |

超时文案实测（单测断言字符串，未真等 15s）：

```text
journalctl 查询超时（窗口 默认 168h0m0s（7 天），已扫描 4096 字节）：建议把 KORE_LOG_SEARCH_WINDOW 调小（1h–720h），或改用更精确的关键词
```

- 显式 `since` 的收窄建议是「传入更近的显式 since」（不误导向环境变量）。
- 非法配置 WARN 为 slog 文本句：`level=WARN` + `msg=日志搜索窗口配置非法，已回落默认窗口` +
  `detail=KORE_LOG_SEARCH_WINDOW="<非法值>" 非法（须 1h–720h 的时长，如 168h），已回落默认 168h0m0s（7 天）`。

## 3. 测试（不真扫大 journal）

全部新用例只调用纯函数/构造器，**不启动 journalctl、不读取真实 journal**（需求「不真扫大 journal」）；
超时路径通过 `journalSearchTimeoutError` 直接断言文案，不等 15s。

| 用例 | 锁定的行为 |
| --- | --- |
| `TestResolveSearchWindowDefault` | 未配置 → 168h、source=default、`--since=now-168h`、无 WARN |
| `TestResolveSearchWindowEnv` | `1h`/`24h`/`168h`/`720h`（含两侧空白）→ width/source/since 正确 |
| `TestResolveSearchWindowInvalidFallsBack` | `abc`/`30m`/`59m59s`/`721h`/`0s`/`-1h`/`168`/`7d`/`1H` 全部回落 168h，WARN 恰好一次且 note 同步披露 |
| `TestResolveSearchWindowExplicitSinceWins` | 显式 `since` 压过合法 `24h` 环境值：source=since、宽度为空、参数用显式下界 |
| `TestEffectiveSearchWindowReadsEnv` | 生产入口真读环境变量；未设置回默认；显式 since 优先 |
| `TestEffectiveSearchWindowInvalidWarns` | 非法值真的输出 `level=WARN` 日志（捕获 slog handler） |
| `TestJournalSearchTimeoutMessage` | 默认 / env / 显式 since 三种来源的超时文案：窗口、已扫描字节、建议齐全 |
| `TestApplySearchWindowDisclosure` | 响应 `window`/`window_source`/`since`/`note` 三来源正确 |
| `TestSearchFileSourceHasNoWindowFields` | file 来源不带窗口字段（行为未被改变） |
| `TestParseSearchWindowWidth` | 边界：`1h`/`720h`/`2h30m` 合法；`59m`/`720h1s`/`168`/`7d` 非法 |
| 既有 `TestJournalSearchArgs` | 零值 `since` 仍不加 `--since`（参数级语义未改，原断言未放宽） |

未改动、未放宽任何既有断言（`tests/` 目录零改动）。

## 4. 验收命令与退出码（HEAD=2cb3f1f）

```text
$ GOWORK=off GOCACHE=/tmp/gocache-logwin GOTMPDIR=/tmp/gotmp-logwin go test -count=1 ./...
ok  	github.com/pengtang1024/kore-plugin-logs	0.019s
ok  	github.com/pengtang1024/kore-plugin-logs/internal/logic	0.770s
ok  	github.com/pengtang1024/kore-plugin-logs/internal/plugincfg	0.009s
ok  	github.com/pengtang1024/kore-plugin-logs/tests/boundary	0.115s
ok  	github.com/pengtang1024/kore-plugin-logs/tests/e2e	0.260s
ok  	github.com/pengtang1024/kore-plugin-logs/tests/fault	0.040s
TEST_EXIT=0

$ go vet ./...
VET_EXIT=0

$ go test -count=1 -race ./internal/logic/
ok  	github.com/pengtang1024/kore-plugin-logs/internal/logic	3.507s
RACE_EXIT=0

$ gofmt -l internal/logic
（无输出，0 个文件需要格式化）
```

## 5. 提交

- 代码 + README + CHANGELOG：`2cb3f1fe260854764f179984122aafed7fd352c5`
  `[agent:log-window] feat(logic): journal 搜索默认最近 7 天窗口，响应与超时披露生效窗口`
- 本验证文档：紧随其后的 `[agent:log-window] docs(verify): 记录 journal 搜索窗口验证证据` 提交
  （`git log -1 --format=%H -- .agents/verify/log-window.md` 可查）。
- 未 push、未 amend、未 `git add .`；每个提交只精确 add 写域内文件。
- 写域核对：代码提交只含 `internal/logic/**` + `README.md` + `CHANGELOG.md`；本提交只含
  `.agents/verify/log-window.md`。

## 6. 残余与后续（如实挂账）

1. **协议面 `since` 未暴露**：`methods.go` 的 `searchParams` 只有 `source`/`query`/`keyword`/`limit`，
   而 `methods.go` 不在本任务写域。「显式 since 优先」当前只在 **logic 层**
   （`SearchRequest.since`，测试/内部调用注入）成立；若需要 `logs.search` 协议级 `since` 入参，
   需另开任务改 `parseSearchParams`（约 5 行）并补 e2e 用例。
2. **WARN 出口**：logic 层用 `log/slog` 默认 handler 写 stderr，不随 `KORE_LOG_LEVEL` 过滤；
   默认阈值本就是 warn，因此实际可见性不受影响，但格式与主包注入的 logger 不严格同源。
3. **非法配置每次 journal 搜索都会 WARN 一次**：故意不做进程级去重，保证配置错误持续可见；
   若嫌刷屏，后续可加「按原始值限频」。
4. **显式 since 时 `window` 为空**：`window` 表示「配置的窗口宽度」，显式 since 没有固定宽度，
   此时以下界字段 `since` 披露，不虚构宽度。
5. **默认窗口改变了既有语义**：journal 搜索不再覆盖全部历史；需要更早记录时必须显式 `since`
   （协议面接入见第 1 条）。
