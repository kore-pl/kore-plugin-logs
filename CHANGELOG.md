# Changelog

## [Unreleased]

### Added

- `logs.search` 的 journal 来源**不再全量扫描**：未显式给下界时默认只扫最近 **7 天**（168h），
  窗口可用 `KORE_LOG_SEARCH_WINDOW` 配置（1h–720h，`time.ParseDuration` 语义；非法值回落
  默认并在 stderr 打 WARN）；显式 `since` 优先于环境变量与默认窗口。响应新增
  `window` / `window_source`（`default`/`env`/`since`）/ `since`，并用 `note` 披露窗口来源，
  DEBUG 日志记录同一窗口；15s 查询超时的错误信息带上生效窗口与收窄建议，排障不再只有一句「超时」。
  文件来源语义不变（整文件分块扫描）。
- `logs.search` 新增协议入参 `since`（RFC3339，可空）：显式下界优先于 `KORE_LOG_SEARCH_WINDOW`
  与默认 7 天窗口；非法值返回 `E_INVALID`（`since 必须是 RFC3339 时间`），不传沿用默认窗口；
  仅 journal 来源生效，文件来源仍整文件分块扫描（行为不变）。

### Changed

- 故障注入收敛为**仅测试可注入**：删除 `loadConfig` 中读取 `KORE_FAULT` 环境变量的分支，
  `config.fault` 生产恒为空，只能由测试以构造参数（`logic.Registry` / `TailRequest.Fault`）
  注入；生产二进制不再有任何故障环境变量入口。G-20 语义不变，`tests/fault/` 保持全绿。

## [0.5.6] - 2026-12-24

- 抬 `requires_kore` 上界至 `<0.3.0`，兼容内核 0.2.0；按 RELEASE.md §1 因 `info.json` 改变 dist sha 做 patch bump。

## v0.5.5 (oss-standard) — 2026-11-25

### Docs / 配置（patch）

- 完善开源工程标准化：新增简体中文 / English / Español / Français / Deutsch / Русский / Português 七语言文档（`docs/DETAIL*.md`、`locale/*.json`），README 顶部加语言切换行；新增 `SECURITY.en.md`、`.github/dependabot.yml`、`.github/CODEOWNERS`。
- 补充 Git Flow 分支模型与 SSH 签名 tag 约定（`CONTRIBUTING.md`），创建本地 `develop` 分支（不推送）。
- 本地配置 SSH 签名并打 `v0.5.5` 签名 tag；历史 tag 不改动、不重签、不推送。

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.5.4] - 2026-11-24

### Fixed

- 修复同秒并发导出同名日志互相覆盖（后写覆盖前写）：`logs.download` 的导出目标名
  原为「`Lstat` 判空 → 返回共享路径」，各并发调用写唯一临时文件后 `rename` 到同一目标，
  后写者覆盖先写者。现改为 `O_WRONLY|O_CREATE|O_EXCL` **原子占名**（冲突换 `-1..-100`
  后缀重试，超限返回结构化错误），把「判唯一 + 占名」合成一次 syscall；
  占位 fd 随即关闭，内容仍走唯一临时文件 + fsync + rename 原子落盘，失败清理占位。
  新增边界用例 `tests/boundary/export_concurrency_test.go`：16 路 barrier 同时导出同秒同名、
  各自内容不同，断言文件名唯一且 16 份内容零丢失（修复前 5/5 复现覆盖，修复后 10/10 通过）。

## [0.5.3] - 2026-11-24

### Added

- **日志切割与清理改为默认行为**（装完不配就生效，对应 AGENTS.md §7 原则①）：
  新增 `logs.maintain`，对登记的文件来源执行「按天/按大小切割 → 按策略清理」。
  默认值：按天切割、单文件 100 MiB 切割（`rotate_size_mb`）、保留 30 天 / 30 份 / 1024 MiB。
  依据：宝塔站点日志默认 30 天、1Panel logrotate 模板 `maxsize 100M` + `daily`。
- 切割采用 **copytruncate**（复制 + 原地清空），写日志的进程无需重载/重启；
  与手动 `logs.rotate` 的 rename 语义并存（后者仍提示需重载写方）。
- 触发方式符合 **G-19**：周期由内核 `internal/core/scheduler/` 的内置任务 `builtin-logs-maintain`
  提供（默认 6h，复用唯一单 ticker），插件内部**不新增任何 ticker/AfterFunc**。
- `logs.download` 的导出目录改为**写入时自清理**（最多 50 份 / 7 天），消除导出文件的无限累积。

### Changed

- `retention.get` 的 `defaults` 明确为出厂预设（30 天 / 1024 MB / 30 份 / 100 MiB），
  `note` 改为说明"预设已生效"，不再暗示"未配置"。
- 默认保留份数 7 → 30，与按天切割对齐（30 天 ≈ 30 份）；`retention.set` 新增 `rotate_size_mb`
  （0 = 用默认 100 MiB），旧版 `retention.json`（无该键）读出 0 时自动回落默认值。

## [0.5.2] - 2026-11-24

### Fixed

- 修复 `logs.retention.set` 并发丢更新：`<state>/retention.json` 的「读-改-写」改为
  **state 目录级 flock 串行化**（跨进程 + 跨 goroutine，等待上限 5s），临时文件改用
  **唯一名** `retention.json.tmp-*`（`os.CreateTemp` + fsync + rename，失败清理）。
  修复前 4 来源并发写实测只落 2/4，并报
  `E_INTERNAL: rename .../retention.json.tmp ...: no such file or directory`。
- `logs.download` 导出落盘同样改用唯一临时名（`<name>.tmp-*`），消除同目标并发导出的固定 `.tmp` 踩踏。

### Added

- `tests/boundary` 新增 `TestBoundaryConcurrentRetentionSet`：4 来源 6 轮并发写，
  断言策略条数 4/4、每条内容与来源严格对应无串扰、state 目录无 `.tmp` 残留，`-race` 通过。

## [0.5.1] - 2026-11-23

### Added

- `tests/fault/clean_test.go`：为 G-20 P0 补 `clean` / `clean.restore` 等方法的故障注入覆盖
  （G-20，`production` 必须过故障注入测试）。覆盖：清理中途单文件不可移动、全部不可移动、
  空来源幂等、磁盘满（ENOSPC 语义）、回收区不可创建、restore 目标已存在不覆盖、
  restore 来源目录不可写、保留策略文件损坏 / 未知字段、策略落盘失败不留半个文件、
  来源目录不可读时 usage 单条降级、新方法统一磁盘满注入。

### Changed

- `logs.clean` 结果新增 `partial` 与 `failed[{source,file,reason}]`：批量移动按文件继续，
  已移动的如实列在 `moved`，未移动的原文件保持原位；一个都没移成时返回 `E_INTERNAL`
  并在 message 中给出首个失败原因。不再在首个失败处丢弃已完成的移动清单。

## [0.5.0] - 2026-11-23

### Added

- `logs.retention.get` / `logs.retention.set`：按来源保存保留策略 `{max_age_days, max_size_mb, max_files}`
  （0 = 不限制；默认 30 天 / 1024 MB / 7 份），落 `<state>/retention.json`（0600 原子写）；
  未传维度保持不变；非法值与未登记来源一律 `E_INVALID`。
- `logs.usage`：各来源占用（活跃文件 + 轮转文件的总字节 / 文件数 / 最旧时间）与生效策略，
  `over_policy` / `reasons` 给出失控判读（体积 / 份数 / 超龄）。
- `logs.clean`：按策略清理**轮转文件**——`dry_run=true`（缺省）只返回待清理清单与可释放字节；
  `dry_run=false` 必须 `confirm=true`。清理不是 `rm`，而是移到 `<state>/quarantine/<source>/`，
  可 `logs.clean.restore` 恢复（同名目标已存在则跳过）；回收区超 64 MiB 淘汰最旧。
- `logs.clean.restore`：把回收区文件移回登记来源目录。
- 安全边界：只处理登记来源真实目录内、属于该来源的常规文件（`<base>.*`）；符号链接 / 目录 /
  白名单外路径不进入候选；**当前活跃文件永不清除**（正在 follow 的正是活跃文件，跟随不受影响）。
- capability：`retention.get` / `usage` = `system:read`；`retention.set` / `clean` / `clean.restore`
  = `system:admin`。

## [0.4.2] - 2026-11-23

### Added

- `logs.aggregate`：跨多个已登记来源的统一检索（`sources?` 空表示全部、`keyword?`、`since?`、`limit?` 全局上限），按来源分组返回命中，每条带 `source` 归属；复用 `logs.tail` 的分块读取与 keyword/since 过滤，只读 `system:read`，无 ticker / 无联网
- 单来源读取失败不拖垮整次聚合：该组带 `error` 字段并在 `errors` 计数中体现；全局额度耗尽后其余来源保留空分组并置 `truncated`
- test: 多源聚合/分组归属/limit 截断/显式 sources 去重与过滤/非法参数（未登记来源、limit、since、keyword）
- `method_capabilities` 增 `logs.aggregate: system:read`（10 条）；版本 0.4.1 → 0.4.2

## [0.4.1] - 2026-11-23

### Fixed

- 插件级 `capabilities` 补 `system:admin`（原仅 `system:read`）：方法级已含 `rotate` / `config.set`
  需要 `system:admin`，按 `pluginapitest` 规则「方法级不得强于插件级（只收窄、不放大）」，
  原声明会误导启用确认的能力范围；方法级 `method_capabilities` 不变，调用契约不变。

## [0.4.0] - 2026-11-23

### Added

- `method_capabilities`（§3.5 #12）：按方法声明宿主能力——`sources` / `tail` / `search` /
  `stats` / `follow` / `download` / `config.get` 为 `system:read`，`rotate` 与 `config.set`
  为 `system:admin`；未声明方法仍回退插件级 `system:read`，既有语义不变。
- `logs.follow`：**带游标的按需增量读取**（G-19：无 ticker、无后台 goroutine、无推送）。
  入参 `source` / `cursor?` / `max_lines?`（默认 200，1–500）/ `max_bytes?`（默认 1 MiB，
  上限 4 MiB）/ `keyword?`；返回 `cursor`、`entries`、`count`、`eof`、`reset`、`position`、
  `scanned_bytes`、`truncated`。只回完整行、不重不漏；末尾不完整行留在文件等补全；
  文件轮转/截断或游标与来源不匹配时置 `reset=true` 并回退尾部窗口重建游标；
  journal 来源无稳定偏移，返回 `E_UNSUPPORTED`（请用 `tail`）。
- `logs.rotate`：**切割**（原子 rename）替代清空，破坏性操作三重门禁——`confirm=true` 必填、
  只接受登记来源（不接受路径）、目标必须在登记目录内且非符号链接；按 `keep`（默认 5，
  1–100）只删除同目录下匹配 `<base>.<UTC时间戳>(-n)` 的常规切割文件，其他文件不碰。
  返回 `rotated_to` / `size_bytes` / `kept` / `removed`，并提示正在写旧 inode 的进程需重载。
- `logs.download` 支持**行区间导出与分块读取**：新增 `from_line` / `to_line`（1 起，含两端，
  最多 10000 行、受 64 MiB 扫描预算约束）、`id` / `offset` / `limit`（默认 1 MiB，上限 4 MiB）
  与 `max_chunk_bytes`、`next_offset`、`eof`；导出仍落 `<state>/exports/`（0700/0600 原子写，
  5 MiB 封顶），大文件按块取、不整份塞进单帧；`id` 只允许导出目录内的单段文件名，
  含 `..` / 路径分隔符 / 符号链接一律拒绝。不传 `offset`/`limit`/`id` 时保持 0.3.0
  「整份 base64 inline」默认语义。

### Changed

- `logs.download` 的响应新增 `id` / `offset` / `next_offset` / `eof` / `chunk_bytes` /
  `max_chunk_bytes`（纯新增字段，旧调用方无感）。

## [0.3.0] - 2026-11-23

### Added

- `logs.download {source, lines?}`：导出日志片段到 `<KORE_STATE_DIR>/exports/<source>-<UTC时间戳>.log`
  （0700 目录 / 0600 文件，临时文件 + rename 原子落盘）；默认 1000 行、上限 10000 行，
  片段总量 5 MiB 封顶并置 `truncated`；响应含 `path` / `filename` / `size_bytes` / `lines` /
  `data_base64`——前端按 file.download 同款 base64 通道触发浏览器下载，内核无需新增静态路由。
- `logs.search` 响应升级：`matches` 每条新增 `time`（行首时间戳 RFC3339 规范形，解析失败为空）
  与 `level`（行首 64 字节窗口解析 ERROR/WARN/INFO/DEBUG，词边界校验，`INFORMATION`/`ERRNO`
  不误判）；新增 `total`（全文命中总行数，达到 limit 后继续扫描计数），`total > count` 置
  `truncated`。入参新增 `query`（0.2.x `keyword` 继续兼容，`query` 优先）。
- `logs.tail` 增量拉取：入参新增 `position`（字节偏移），file 来源从该偏移前向只回**完整新行**，
  响应新增 `position`（最后一条完整行之后的偏移）；末尾不完整行留在文件等补全，不重复下发；
  新增内容超过 1 MiB 窗口跳到最近 1 MiB 并置 `truncated`；文件轮转（position 超出文件大小）
  自动回退全量尾读。journal 来源忽略 position（无稳定偏移）。
- `entries` 每条同步携带 `time` / `level`（tail / journal 同口径）。

### Changed

- `logs.tail` 行数上限 2000 → 500（前端跟随视图保留上限同步 500 行）。
- journalctl 时间布局补充 `--output=short-iso` 的 `+0800` 无冒号偏移格式。

## [0.2.1] - 2026-11-23

- build: 位级可复现打包（stage chmod + tar --mode 归一、size_bytes 收敛），二进制改嵌 manifest.json，消除同版本 sha 漂移

## [0.2.0] - 2026-11-22

### Added

- 统一插件配置契约（`logs.config.get` / `logs.config.set`）：界面可配日志来源、保存即生效、无需重启；
  字段类型 `list(item=string)`，每项 `名称=绝对路径` 或 `名称=journal`。
- 配置存储 `<KORE_STATE_DIR>/config.json`（0600，原子写），优先级 `config.json` > `KORE_LOGS_SOURCES` > 默认值；
  老用户环境变量继续兼容。
- 通用 `internal/plugincfg`：schema 校验、0600 原子存储、sensitive 字段 `***` 掩码；日志来源列表复用
  `logic.ValidateSources`，写盘前与启动加载同一套校验。

- 真实日志读取：`logs.sources` / `logs.tail` / `logs.search` / `logs.stats` 四个方法落地，移除骨架样例。
- 来源白名单：仅接受 `KORE_LOGS_SOURCES` 登记的 `name`（`file` / `journal`），启动时校验；请求不携带路径。
- 安全校验：配置路径必须 Clean 绝对路径；装载时固定父目录真实路径，读取时复核；最终文件禁符号链接；打开后 `os.SameFile` 防替换。
- `logs.tail`：从文件尾按 64 KiB 反向扫描行边界，凑够 N 行即停（1–2000，默认 100），
  支持大小写不敏感 `keyword` 与 RFC3339 `since` 行首时间戳过滤；单次扫描上限 64 MiB。
- `logs.search`：正向 64 KiB 分块扫描，返回真实行号、命中内容、`scanned_bytes` 与 `truncated`；
  达到 `limit`（默认 100，上限 1000）或 64 MiB 即停。
- `logs.stats`：大小、修改时间、可读性与行数；>64 MiB 文件跳过行数统计（`lines=null`）。
- 单行上限 8 KiB：超长行截断并标记（`truncated` / `line_truncated`）。
- journal 来源：经 `journalctl --output=short-iso` 读取，`--grep` + `--case-sensitive=no` 预过滤。
- 路径脱敏：响应只给 `name + 文件名`，宿主绝对路径仅写 DEBUG 日志。
- 单元测试覆盖 1 万行 tail、keyword/since、行号、空/缺失文件、超长行、未登记来源、
  符号链接与目录替换攻击、100 MiB 稀疏文件 tail 200（断言耗时与 `scanned_bytes`）。
- `tests/e2e/` 真实二进制 + UDS 端到端（sources/tail/search/stats + 未登记来源拒绝）。

### Changed

- 方法面由骨架期 `logs.list` / `logs.query` 替换为上述四个真实方法；`tests/fault/` 的入口同步到新 API（四类故障断言不变）。

## [0.1.0] - 2026-11-22

### Added

- 日志插件骨架：`kore.plugin.v1` 握手 + 会话循环 + UDS 连接（复用 site 骨架口径）。
- `logs.list`：按 system/kernel/app/access/error 来源分流统计（骨架样例，不读宿主日志）。
- `logs.query`：`source` / `keyword` / `limit` 显式校验，limit 上限 1000（防 DoS），结构化结果含 `truncated`。
- 四类故障注入（`kill` / `timeout` / `disk-full` / `cgroup-oom`）与 `tests/fault/` 真实断言测试（G-20）。
- 确定性打包：`Makefile` `dist` 目标，显式列条目、固定 mtime/owner/顺序、`gzip -9n`、`SHA256SUMS`，`size_bytes` 不动点校准。
- 文档与 MIT 许可。
