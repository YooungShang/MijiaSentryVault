# CS2 证据流水线 · 部署与运行手册（探针级）

> **公开整理说明（2026-12-30）**：本文中的真实事件 ID、设备标识与精确时间已替换为合成或脱敏值。真实录像、运行产物与本地配置不在公开仓库内。

> 维护：devops-engineer ｜ 最后核实：2026-12-29 约 22:15（Asia/Shanghai，Windows 本机）
> 范围：`probe/cs2/deploy/**` 的运维脚本、模板与手册；**不改业务代码**。
> 性质：这是逆向/非官方链路的**探针级**运行手册，不是生产就绪系统，**没有任何 SLA、时延或可用性承诺**。
> 本版为第一轮安全/QA 评审后的**加固版 + 事故遗留处置版**（包装器/指标/文档）：默认证据目录统一为 `probe/cs2/evidence-run`；事故产物已归档到 `probe/cs2/incidents/20261229-selftest-accidental-run/`（**不采信为正式证据**，见 §10 与事故目录 `INCIDENT.md`）；并修正 manifest 命名、events-export 满页语义、安全边界等文档/实现不一致。依据：仓库现状只读核查 + 对并行实现源码与 `-h` 的只读核对 + 本机 mock 自测（临时根）；**本手册作者没有执行真机端到端验收**（由 lead 正式实跑后更新本手册的"待实测"项）。

目录： [1 现状核实](#1-现状核实2026-12-29-约-2150) · [2 流水线与并行实现契约](#2-流水线图与并行实现契约) · [3 前置条件](#3-前置条件) · [4 Windows 一次性运行](#4-windows-一次性运行) · [5 产物目录、权限与保留](#5-产物目录权限与保留) · [6 失败与告警判读](#6-失败与告警判读) · [7 重试预算人工兜底](#7-重试--预算--人工兜底) · [8 回滚](#8-回滚) · [9 Linux systemd 模板](#9-linux-systemd-模板仅未验证脚手架) · [10 验证记录与未验证项](#10-验证记录与未验证项)

---

## 1. 现状核实（2026-12-29 约 22:15；二进制/路径为当时核对结果）

只读检查结果（当场实测，非假设）：

| 项目 | 状态 |
|---|---|
| 仓库根 `D:\AiProject\MijiaSentryVault` | 不是 git 仓库（无 `.git`）；本目录 `.gitignore` 为将来 `git init` 准备 |
| Go 工具链 | `.tools/go/bin/go.exe` → `go version go1.26.12 windows/amd64`（不在 PATH） |
| ffmpeg / ffprobe | 不在 PATH；`.tools/ffbin/node_modules/@ffmpeg-installer/win32-x64/ffmpeg.exe` 与 `.tools/ffbin/node_modules/@ffprobe-installer/win32-x64/ffprobe.exe` 存在。`clip-validate` 默认按相对路径从 cwd 向上 8 层/可执行文件祖先 3 层解析它们 |
| PowerShell | 5.1.26100.10248（脚本按 5.1 兼容、纯 ASCII 编写） |
| `probe/bin/evidence-agent.exe` | 存在 **4,227,072 bytes @ 22:08:50**（并行实现方：云重试 + 最终 clip 文件名含 eventID token 的新构建；22:09 核对）。flags 未变（`-events -out -sdprobe -validate -max-retries -channel -call-timeout`，默认 3 次尝试/180s/通道 0）。另一实现方仍在收尾，**以实际 `-h`、运行后 `manifest.final_file` 与日志为准** |
| `probe/bin/clip-validate.exe` | 存在 3,906,560 bytes @ 21:45:11。`-h` 已核对：`-mdat-tail-slack` 默认 **0（严格 ISO BMFF）**；仅保留 `-ffmpeg/-ffprobe/-file/-min-duration`，**没有**环境变量入口 |
| `probe/bin/events-export.exe` | 存在 **10,011,648 bytes @ 21:54:17**（22:09 核对）；flags 未变（`-config -out -hours -limit`）。行为变更：eventlist 满页倍增，**到顶仍满页时硬失败（非 0 退出、不写 `-out`）**，不再"告警可能截断"（见 §6.3） |
| `probe/bin/sdprobe.exe` | 存在 **10,035,712 bytes @ 21:57:03**（22:09 核对）。新增可选 flags `-retry-attempts`（默认 3）、`-retry-delay`（默认 2s）、`-retry-budget`（默认 120s）；未单独执行，由 agent 内部调用 |
| `probe/cs2/events.json` | 存在 1,518 bytes，顶层键 `fetched_at, device, window_hours, events`，`events` 7 条（21:35 被一次真实导出同内容重写，SHA256 与快照一致，见 §10 事故记录） |
| 正式证据目录 | `probe/cs2/evidence-run/`（lead 在用；本轮未写入）。`run-once.ps1` 默认 `-OutDir` 已指向此目录，与直接运行 `evidence-agent -out` 一致 |
| 事故归档 | `probe/cs2/incidents/20261229-selftest-accidental-run/`（`INCIDENT.md`、`evidence-run/`、`logs/`、`state/`）；**仅留存，不采信为正式证据** |
| `probe/g1/camwatch-g1.yaml` | 存在；`xiaomi.session_file: ./probe/g1/data/session.json`（只读解析该键；其余值不落文档）。包装器预检按 **项目根** 解析相对路径 |
| `probe/g1/data/session.json` | 存在（1,102 bytes），**未读取/未复制/未打印内容**。ACL 现状较宽：`Authenticated Users: Modify`、`Built-in Users: ReadAndExecute`；本手册**未执行**其 ACL 修改（命令见 §5.2，标注未执行） |
| 本机真实端到端验收 | **未由本手册作者执行**（除 §10 事故记录中的一次误触外）；`-PreflightOnly` 曾在上一轮用真实二进制实跑（21:46:25 退出 0，当时默认 OutDir 为 `deploy/evidence-run`）；**本轮（22:00 后）未对真实目录执行 PreflightOnly/真实流水线**，PreflightOnly 仅在临时根脚本副本上由 selftest 覆盖。正式端到端由 lead 执行后更新本手册 |

> 并行实现仍在收敛：二进制信息为 22:09 核实结果，`-h` 为 21:47 核实结果；如实现随后变更，以实际 `-h`、`run-report.json`、`manifest.final_file` 与日志为准。包装器只依赖 **flags 不变** 与 run-report 的既有字段（`events_total/success/failed/skipped/retries/results`）。

---

## 2. 流水线图与并行实现契约

```text
默认 <out> = probe/cs2/evidence-run（正式证据目录）；logs/state 仍在 probe/cs2/deploy/ 下。
每次运行 <out> 由 run-once.ps1 的 -OutDir 决定（默认即正式目录）；-LogDir/-StateDir 默认不变。
[米家云端 eventlist API]  (仅境内网络；camwatch 配置中的 QR 会话)
        |
        |  probe\bin\events-export.exe
        |    -config probe\g1\camwatch-g1.yaml -out probe\cs2\events.json -hours 72 -limit 50
        |    (会话失效/参数错 -> 非0退出，不自动刷新会话)
        |    (eventlist 满页自动倍增；到顶仍满页 -> 非0退出且不写 -out，见 §6.3)
        v
 probe\cs2\events.json  { fetched_at, device{did,model,region}, window_hours,
                          events[ {event_id,type,unix,time,file_id} ] }
        |
        |  probe\cs2\deploy\run-once.ps1（Windows 运维包装器）
        |    预检：二进制 / 配置 / 配置里的 session_file / ffmpeg+ffprobe
        |    events == 0      -> status=empty，跳过 agent，不拨号（唯一的短路）
        |    events > 0       -> 总是调用 agent（captured 状态只做报告，不跳过、不判成功）
        v
  probe\bin\evidence-agent.exe  (one-shot；持有 <out>\.evidence-agent.lock 独占锁；空事件不取索引)
    -events <events.json> -out <out> -sdprobe <sdprobe.exe> -validate <clip-validate.exe>
    -max-retries 3 -channel 0 -call-timeout 180s
        |
        |  0) 先拿 outDir 独占锁（锁已存在 -> exit 2）
        |  1) events 为空 -> 写 run-report（events_total=0），不调 sdprobe / 不拨号，exit 0
        |  2) events 非空 -> sdprobe -action index（1 次 P2P 会话）-> 每事件按 unix 匹配覆盖它的片段
        |     - 已有 manifest+clip：先复验 sha256/大小 + clip-validate；全部通过才 skipped
        |       复验失败 -> 损坏件进 quarantine（不删），重新抓取
        |     - 抓取：sdprobe -action fetch -> clip-validate（严格 BMFF，slack 0）
        |       失败尝试以 attempt-N 进 quarantine；被取代的旧 clip（_old-<run_id>）/旧 manifest（quarantine/manifests/<event>_<clipStart>_<run_id>.json）保留（不覆盖历史证据）
        v
  <out>\clips\<did>_<eventTimeUTC>_<type>_<eventID token>_<sha16>.mp4  已校验的最终证据
        （token 形如 <sanitizedEventID>-<event_id sha256 前12位hex>；以实际 manifest.final_file 为准）
  <out>\manifests\<event_id>_<clipStart>.json  本次运行的 per-event 清单（文件名不含 run_id；JSON 内含 run_id、final_file、sha256、supersedes…）
  <out>\quarantine\...                                 失败/损坏原件；quarantine\manifests\ 旧清单归档
  <out>\index\sd-index-ch<N>.json                      SD 目录快照（每次非空运行刷新）
  <out>\.staging\<run_id>\...                          临时下载（每次运行前/后清理）
  <out>\runs\<run_id>\run-report.json                  本次运行报告的**不可变归档**
  <out>\run-report.json                                最近一次运行报告的副本（顶层）
        |
        |  run-once.ps1 严格校验 run-report 后汇总：控制台 + logs\run-<id>.log
        |    logs\snapshots\{events,run-report,run-report-prev}-<id>.json
        |    state\last-run.json / last-success.json / last-failure.json / last-no-events.json / captured-events.json
        v
  deploy\logs\ + deploy\state\  --> emit-metrics.ps1 --> mijia_evidence.prom --> Prometheus/外部告警
```

### 2.1 并行实现方交付的新契约（包装器/文档已按此对齐；**本手册作者未真机实测**）

以下来自对并行实现源码（21:32–21:36 落盘）与最终 `-h` 的只读核对，并以 mock 验证了包装器的兼容处理：

- **outDir 独占锁**：agent 启动即创建 `<out>\.evidence-agent.lock`（含 pid/started_at/run_id）；锁已存在则 `exit 2` 且不碰证据。崩溃残留的陈旧锁需人工确认无 agent 进程后删除（见 §6.4）。
- **跳过前复验**：已有 `manifest + clip` 先复验 sha256/大小（含 manifest 自校验）并经 `clip-validate` 复验；仅"完全有效的一对"才 `skipped`。证据被删/改/损坏不会再被当成已采集：损坏件进 `quarantine`，随后重新抓取。
- **历史与隔离保留**：manifest 以 `<event_id>_<clipStart>.json` 命名（**文件名不含 run_id**；已按事故 manifest 实物与源码核对）；被取代的旧 clip 以 `_old-<run_id>` 名字保留在 `quarantine/`，旧 manifest 归档到 `quarantine/manifests/`（文件名/字段带 run_id，`supersedes` 指向归档路径）；失败尝试追加在 `quarantine/`（`<event_id>_<clipStart>_attempt-N.mp4`），**不覆盖**已有证据。
- **最终 clip 文件名（另一实现方正在收尾；以实际 `manifest.final_file` 与最终代码为准）**：目标格式 `<did>_<eventTimeUTC>_<type>_<sanitizedEventID>_<sha16>.mp4`；截至 22:09 源码为 `<did>_<eventTimeUTC>_<type>_<eventID token>_<sha16>.mp4`，`eventID token` = `<sanitizedEventID>-<sha256(event_id) 前 12 位 hex>`（event_id 清洗后为空时仅 hash12），用于避免同秒同类型同内容哈希的命名冲突；`sha16` 为 clip 内容 sha256 前 16 位。不要依赖文件名解析事件，一律读 manifest 的 `final_file`/`sha256`。注意：事故归档里的 3 件是**旧命名**（`<did>_<UTC>_<type>_<sha16>.mp4`），仅作历史留存。
- **run_id 与归档**：每次运行生成唯一 `run_id`；报告同时写 `runs\<run_id>\run-report.json`（不可变归档）与 `<out>\run-report.json`（最近副本）；报告含 `run_id` 字段。
- **空事件不拨号**：`events` 为空时 agent 只写报告（`events_total=0`，note 说明未取索引/未调 sdprobe）并 `exit 0`；**不**做 SD index。
- **clip-validate 默认严格**：`-mdat-tail-slack` 默认 0；旧 `probe/cs2/clips` 的 6 段是**历史上 4 字节尾部截断的探针件**（在旧 slack=4 下人工验证的记录），**不是**本流水线的正式证据。正式证据以 `probe/cs2/evidence-run/manifests` + `clips` 为准（manifest 文件名不含 run_id，clip 名以 `final_file` 为准）；事故归档 `probe/cs2/incidents/20261229-selftest-accidental-run/` 仅留存、不采信；`probe/cs2/clips` 仅作历史探针资料，切勿为此把 slack 调回非 0 用于正式运行。
- 包装器对报告的**双位置发现**：优先 `<out>\run-report.json`；若顶层缺失，回退到本次运行时间窗内新写入的 `runs\<run_id>\run-report.json`（mock 已覆盖），兼容两种落盘方式。

### 2.2 安全边界（必须知悉：`skipped` 不等于防篡改）

- **复验能证明什么**：`skipped` 只说明"当前 `<out>` 里的 `manifest + clip` 自洽（sha256/size 与 manifest 一致、validator 严格通过）且视频可解码"。它**不能证明**这对文件与首次采集时相同。
- **同一账号可同时改写两者**：manifest 与 clip 在同一个可写目录里；如果攻击者/误操作者以同一账号（或 Administrators/SYSTEM）**同时替换 clip 与 manifest 并把 manifest 的 sha256/size 改成新值**，跳过前的 hash + validator 重验仍会通过并得到 `skipped`（严重时甚至被记为成功）。validator 本身也不证明内容未被篡改（只证明容器完整/可解码）。ACL 收紧只缩小可访问主体范围，不提供完整性证明。
- **要防篡改需要独立可信基线**：例如对 `(event_id, clip sha256, size, …)` 做 **HMAC**（密钥在证据目录之外）、**只增式账本/异地 WORM 留存**、或**受保护的 state/外部凭证**做交叉校验；并定期离线比对。当前实现**没有**这些机制。
- **定位**：当前是研究/探针原型，**不是取证级不可伪造系统**；任何对外结论都应注明"基于本机可写目录内的自洽记录，未做独立基线比对"。
- 相关实现：`captured-events.json` 仅是信息性缓存（不参与跳过/成功判定，见 §4.1）；`last-success.json` 是包装器侧的严格核验记录，但同样位于可写 `state/` 目录，只防"报告不自洽"，不防"同账号同步改写证据与记录"。

> 说明：以上为"并行实现方约定 + 只读审阅"，本手册**没有**用最终二进制真机验证这些行为；如与最终二进制不符，以实际 `-h`/报告为准并反馈 lead。

---

## 3. 前置条件

1. **工具链（仅从源码构建时需要）**：Go 1.26.12 位于 `.tools/go/bin/go.exe`。四个二进制由实现方构建；**Linux 二进制未构建**。
2. **ffmpeg / ffprobe**：`clip-validate` 默认从 cwd 向上/可执行文件祖先查找 `.tools\ffbin\node_modules\...`（Windows 版）。`run-once.ps1` 把子进程 `WorkingDirectory` 设为仓库根。Linux 见 §9（**不支持生产**）。
3. **有效 QR 会话 + 配置引用**：会话文件路径由 `probe/g1/camwatch-g1.yaml` 的 `xiaomi.session_file` 指定（当前 `./probe/g1/data/session.json`，相对**项目根**解析）。包装器预检只做 `Test-Path`，**不读取内容**；解析不到该键时**降级**为"仅检查配置文件存在"并告警 `SESSION_FILE_UNRESOLVED`（不阻断），由 events-export 运行时自行读取。`events-export` 只读取/校验会话，**不会自动刷新**；失效需人工按 `probe/g1` 既有 QR 流程重登。禁止复制/打印/入库会话内容。
4. **camwatch 配置**：`probe/g1/camwatch-g1.yaml` 存在，`xiaomi.session_file` 与设备信息正确。
5. **境内网络**：云 API 与 CN relay 可达（relay 默认值由 `sdprobe` 处理，agent 不传 `-relay/-session`）。短时 TLS 超时由 sdprobe/agent 内置重试吸收（见 §7.1），持续不可达仍会失败。
6. **单 P2P 消费者**：同一时刻只能有一个摄像头 P2P 会话。运行前关闭米家 App 直播/回放、go2rtc 直播流、手工 `sdprobe`。存在两把锁：包装器 `state\run.lock`（阻止第二个 run-once 实例）与 agent `<out>\.evidence-agent.lock`（阻止第二个 agent 实例）；二者**都检测不到**其它程序（米家 App、go2rtc 等）。agent 内部串行。
7. **磁盘与时钟**：探针观测单段约 3.7–9.4 MB；失败重试/历史保留会额外占用，建议预留 ≥ 数百 MB。主机时钟需准确（事件时间窗与片段匹配依赖 unix 时间）。
8. **默认目录**：证据输出为 `probe/cs2/evidence-run/`（正式证据目录，与直接运行 `evidence-agent -out` 一致；在 `deploy/` 之外）；运行日志/状态仍在 `probe/cs2/deploy/logs/`、`probe/cs2/deploy/state/`（`deploy/.gitignore` 只忽略 deploy 内的 logs/state 等；`probe/cs2/evidence-run` 与 `probe/cs2/incidents` 不在其覆盖范围，将来 `git init` 时需在仓库根 `.gitignore` 处理）。事故归档在 `probe/cs2/incidents/20261229-selftest-accidental-run/`，**不是**输出目录，也不是正式证据。

---

## 4. Windows 一次性运行

### 4.1 推荐：包装器

```powershell
Set-Location D:\AiProject\MijiaSentryVault

# ① 仅预检（不访问云端、不拨号；已验证可跑）
powershell -NoProfile -ExecutionPolicy Bypass -File .\probe\cs2\deploy\run-once.ps1 -PreflightOnly

# ② 正式一次性运行（会访问云 eventlist 并拨号摄像头；由 lead/运维在有授权时执行）
powershell -NoProfile -ExecutionPolicy Bypass -File .\probe\cs2\deploy\run-once.ps1 `
  -Root D:\AiProject\MijiaSentryVault -Hours 72 -MaxRetries 3 -CallTimeout 180s

# ③ 离线 mock 自测（只读验证脚本逻辑；在 %TEMP% 临时根目录内进行，不触网/不拨号）
powershell -NoProfile -ExecutionPolicy Bypass -File .\probe\cs2\deploy\selftest.ps1
```

参数（全部有默认值，`$Root` 默认由脚本位置推导为仓库根）：

| 参数 | 默认 | 说明 |
|---|---|---|
| `-Root` | 脚本上三级目录 | 仓库根；默认路径基准 |
| `-Hours` | `72` | events-export 事件窗口（小时，>0） |
| `-EventsLimit` | `50` | eventlist 首页大小；满页自动倍增（上限 1000；显式更大的 `-limit` 则以该值为上限）；到顶仍满页 → events-export **非 0 退出且不写 `events.json`**（硬失败，不会输出可能不完整的集合；见 §6.3） |
| `-MaxRetries` | `3` | 每片段抓取**尝试次数**（≥1） |
| `-CallTimeout` | `180s` | 每次 sdprobe/clip-validate 调用的超时（Go duration） |
| `-Channel` | `0` | SD 存储通道 |
| `-Config` / `-EventsJson` / `-OutDir` / `-BinDir` / `-Sdprobe` / `-ClipValidate` / `-LogDir` / `-StateDir` | 见 §5.1 | 可覆盖；相对路径按 `-Root` 解析 |
| `-UniqueOutDir` | 关 | 追加 `run_id` 子目录；关闭 captured 状态（每次独立目录） |
| `-IgnoreCapturedState` | 关 | 不读写 captured 状态（仅影响 pending 统计与状态文件；**不再影响是否调用 agent**） |
| `-RunAgentOnEmptyEvents` | 关 | 0 事件也调用 agent（诊断用；新 agent 空事件不拨号） |
| `-SkipAclHardening` | 关 | 跳过本次 Windows ACL 收紧（诊断/权限受限环境用；默认开启） |
| `-PreflightOnly` | 关 | 只做预检后退出（不调用 events-export/agent） |

包装器行为（与源码/自测一致）：

- **默认目录（本版变更）**：`-OutDir` 默认 `<root>\probe\cs2\evidence-run`（正式证据目录，稳定，多次运行复验/复用同一目录）；`-LogDir` 默认 `<root>\probe\cs2\deploy\logs`；`-StateDir` 默认 `<root>\probe\cs2\deploy\state`。显式覆盖 `-OutDir/-LogDir/-StateDir` 生效（本版修复了初始化块 `$script:OutDir/$LogDir/$StateDir = ''` 把这些参数静默清空的同类缺陷；已加 selftest 回归用例）。**`-OutDir` 拒绝规则**：解析后等于退役路径 `probe\cs2\deploy\evidence-run` 或位于 `probe\cs2\incidents` 之下（含 `..` 归一化）时，在创建任何目录/日志/状态/锁与子进程之前以 **exit 2** 拒绝（不写 last-run/last-failure、不创建日志）；事故归档目录永远不会被当作证据输出。

- **状态与退出码**（详细判读见 §6）：

| status | 退出码 | 含义 | last-success | 其它状态文件 |
|---|---|---|---|---|
| `success` | 0 | agent exit 0 且报告**严格一致**：`failed==0`、`success+skipped==events_total`、`results.Count==events_total`、每行 status∈{success,skipped} 且行计数与汇总一致、`events_total>0` | **写入**（`verification=strict`） | — |
| `empty` | 0 | events.json 0 事件，**未调用 agent、未拨号** | 不写 | 写 `last-no-events.json`（reason=`events_empty`） |
| `no_events` | 0 | 仅 `-RunAgentOnEmptyEvents`：agent 空事件运行并报告 events_total=0 | 不写 | 写 `last-no-events.json`（reason=`agent_zero_events`） |
| `failed` | 1 | agent exit 1；或 agent exit 0 但报告 `failed>0` | 不写（保留上次真实成功） | 写 `last-failure.json` |
| `report_inconsistent` | 4 | agent exit 0 但报告结构/计数不自洽（含空报告、行/汇总不符、有事件却报 events_total=0） | 不写 | 写 `last-failure.json` |
| `report_error` | 4 | agent exit 0/1 但 run-report 缺失或 JSON 非法 | 不写 | 写 `last-failure.json` |
| `agent_fatal` | 2 | agent exit 2（参数/工具/索引/锁/超时）或其它非 0/1 退出码 | 不写 | 写 `last-failure.json` |
| `export_failed` | 3 | events-export 非 0，或 events.json 缺失/非 JSON | 不写 | 写 `last-failure.json` |
| `preflight_failed` | 2 | 预检缺项/参数非法；**不执行任何动作** | 不写 | 写 `last-failure.json` |
| `preflight_ok` | 0 | `-PreflightOnly` 通过 | 不写 | — |
| `wrapper_error` | 4 | 包装器异常 | 不写 | 写 `last-failure.json` |
| （锁冲突，无状态写入） | 2 | 已有 run-once 实例持锁；**不改写** last-run/last-failure（避免覆盖正在运行的实例） | 不变 | — |

- **captured 状态已撤销成功短路**：`state\captured-events.json` 只用于 `pending_count`（指标/日志），**不再**用于跳过 agent 或判定 `NO_NEW_EVENTS`；`no_new_events` 状态已退役。`events>0` 时**总是**调用 agent，由其复验（hash + validator）后给出 `success/skipped/failed`。好处：clips/manifests 事后被删或篡改不会被误当成功；代价：窗口内已有事件时每天运行都会起一次 agent（含 SD index 拨号），见 §7。**注意**：captured 短路撤销并不等于防篡改，同账号同时替换 manifest+clip 仍可能得到 `skipped`（见 §2.2）。当前 `deploy\state` 已无 `captured-events.json`（事故 run 的那份已归档到事故目录 `state/`，避免误导）；缺失时 `pending_count` 记为全部事件，不影响是否调用 agent，下次运行按需重建。
- **严格成功判定**：写入 `last-success.json` 需要全部满足：`agent_exit==0`、报告 JSON 可解析、`failed==0`、`success+skipped==events_total`、`results.Count==events_total`、`events_total>0`、每行 status 在 success/skipped 且行计数与汇总一致。任一不满足：**绝不写** last-success；失败则写 `last-failure.json`（含 `status/exit_code/reason/agent_exit/events_total/failed`）；`events_total==0` 写 `last-no-events.json`（不算成功）。
- **last-success 语义**：`state\last-success.json` 表示"最近一次**严格核验通过**的采集"，不是"最近一次运行"。失败运行不会清除/回退它；指标 `mijia_evidence_last_capture_success_timestamp_seconds` 只在 `verification=strict` 且计数自洽时取值（旧版无 `verification` 的 last-success 会被判无效：valid=0、时间戳=0）。升级后建议删除旧的 `state\last-success.json`（或保留，指标不会误报，只是成功后才会刷新）。
- **last-failure 语义**：每次失败/异常（预检、导出、agent 失败、报告问题、包装器异常）覆盖写入 `state\last-failure.json`；保留 `reason` 机器码（`preflight`、`events_export_exit_<N>`、`events_json_missing/invalid`、`agent_exit_1`、`agent_exit_0_but_failed_gt_0`、`report_missing`、`report_invalid_json`、`report_counts_do_not_add_up`、`report_results_count_mismatch`、`report_rows_status_mismatch`、`report_zero_but_events_present`、`agent_exit_2_no_report`、`wrapper_exception` 等）。
- **报告归档**：运行前把上一次顶层 `run-report.json` 归档为 `logs\snapshots\run-report-prev-<run_id>.json` 并移除，避免旧报告冒充本次；本次报告归档为 `run-report-<run_id>.json`，events.json 归档为 `events-<run_id>.json`。agent 自己的 `runs\<run_id>\` 历史**不删**。
- **日志**：`logs\run-<run_id>.log`（控制台同样输出）；子进程 stdout/stderr 落在 `logs\events-export-<id>.{out,err}.log` 与 `logs\evidence-agent-<id>.{out,err}.log`，各回显末 25 行（单行截断 500 字符）；每个事件输出 `RESULT` 行（error 截断 300 字符）；`QUARANTINE_NEW` 列出本次新增隔离文件。
- **不读取/不打印** session.json 或任何 token；只把配置里的 session_file 路径解析后做存在性检查。
- **ACL**：Windows 上运行结束（含提前 exit、`-PreflightOnly`，但 OutDir 拒绝在进入主流程前 exit 2、不触发 ACL）由 `finally` 统一收紧本次创建/修改的目录与文件（详见 §5.2）；默认 `probe\cs2\evidence-run` 若预先存在则**目录本身不被重收紧**（日志 `ACL_SKIP dir itself not modified`），但其流水线子目录（若存在）与本次修改/新建的文件会被收紧。失败只告警（`ACL_WARN`/`ACL_HARDEN_FAILED`）并计入 `last-run.json` 的 `acl_failures`，不改变证据成败。非 Windows 自动跳过；`-SkipAclHardening` 可关闭。

### 4.2 等价的手动两步命令（不经过包装器；均需在仓库根执行）

```powershell
Set-Location D:\AiProject\MijiaSentryVault

# 第 1 步：云 eventlist -> probe\cs2\events.json
.\probe\bin\events-export.exe -config .\probe\g1\camwatch-g1.yaml -out .\probe\cs2\events.json -hours 72 -limit 50

# 第 2 步：证据采集（正式证据目录，与 run-once 默认一致；待 lead 真机验收；flags 已由 -h 核实）
.\probe\bin\evidence-agent.exe `
  -events .\probe\cs2\events.json `
  -out .\probe\cs2\evidence-run `
  -sdprobe .\probe\bin\sdprobe.exe `
  -validate .\probe\bin\clip-validate.exe `
  -max-retries 3 -channel 0 -call-timeout 180s
"agent_exit=$LASTEXITCODE"
```

手动路径的注意点（包装器已代做）：
- 第 1 步退出 0 也可能是 0 事件；不要直接依赖第 2 步做空窗短路（新 agent 空事件不拨号，但仍会写 run_id/报告并动 outDir 状态；用包装器更稳）。
- 第 2 步对同一 `-out` 幂等：已有有效 manifest+clip 的事件在**复验通过后** `skipped`；被删/改的证据会重新抓取或失败，不会静默复用。
- 手动路径没有 last-success/last-failure、日志/snapshot、ACL 收紧；ACP 锁与 agent 锁都要自己注意（不要并发）。
- agent 退出码：`0` 全部 success/skipped（或空事件）；`1` 至少一个 failed（含 `failed_no_clip`）；`2` 致命错误（参数/工具/事件/索引/报告/锁/超时），可能没有 run-report。agent 失败时不会自动清理 `<out>\.evidence-agent.lock` 的陈旧残留（见 §6.4）。

### 4.3 计划任务（可选，未创建、未验证）

本交付**没有**在本机创建 Windows 计划任务。若需要每日轮询，以"拥有会话文件读权限、能访问境内网络"的账号运行，并确保不并发：

```powershell
# 仅示意，未执行；不要在任何命令/任务参数里写口令或 token
schtasks /Create /TN "MijiaEvidence" /SC DAILY /ST 03:20 /RL LIMITED `
  /TR "powershell.exe -NoProfile -ExecutionPolicy Bypass -File D:\AiProject\MijiaSentryVault\probe\cs2\deploy\run-once.ps1"
schtasks /Query /TN "MijiaEvidence" /FO LIST /V   # 看 Last Run Time / Last Result
```

注意：现在只要窗口内**有事件**（含已采集过的），每次运行都会调用 agent 复验（含 SD index）。72h 窗口 + 每日任务意味着同一事件会连续 2–3 天各触发一次 agent 运行；若想减少重复拨号可缩短 `-Hours`（如 24）或降低频率，但会缩短事件可见/补抓窗口；SD 卡覆盖保留时长**未测量**。

---

## 5. 产物目录、权限与保留

### 5.1 默认目录（证据在 `probe/cs2/evidence-run/`；脚本/日志/状态在 `probe/cs2/deploy/`）

```text
probe/cs2/
├─ evidence-run/                 ← agent 的 -out 默认值（正式证据目录；稳定；与直接运行 evidence-agent 一致）
│  ├─ clips/                     <did>_<eventTimeUTC>_<type>_<eventID token>_<sha16>.mp4（正式证据；以实际 manifest.final_file 为准）
│  ├─ manifests/                 <event_id>_<clipStart>.json（文件名不含 run_id；JSON 内含 run_id/final_file/sha256/size/attempts/validation/supersedes）
│  ├─ quarantine/                失败尝试（<event_id>_<clipStart>_attempt-N.mp4）/损坏件/被取代旧 clip（..._old-<run_id>.mp4）（保留）；quarantine/manifests/ 旧清单归档
│  ├─ index/                     sd-index-ch<N>.json（每次非空运行刷新）
│  ├─ .staging/                  临时下载（<run_id>/...；运行前后清理）
│  ├─ reports/                   agent 创建（当前未见写入内容）
│  ├─ runs/<run_id>/run-report.json  不可变的历史报告归档
│  └─ run-report.json            最近一次 agent 运行的报告副本（顶层）
├─ incidents/                    ← 事故归档（只读留存；不是证据输出；run-once 的 -OutDir 拒绝指向这里或其子树）
│  └─ 20261229-selftest-accidental-run/   INCIDENT.md、evidence-run/（原样）、logs/、state/
└─ deploy/                       ← 运维脚本/模板 + 运行日志/状态（deploy/.gitignore 覆盖 logs/、state/、evidence-run/（已退役）等）
   ├─ README.md / run-once.ps1 / emit-metrics.ps1 / selftest.ps1 / metrics-alert.md
   ├─ evidence-agent.service / evidence-agent.timer / evidence.env.example
   ├─ logs/                      run-<id>.log；events-export-<id>.{out,err}.log；
   │                             evidence-agent-<id>.{out,err}.log；snapshots/*.json
   ├─ state/                     last-run.json、last-success.json、last-failure.json、
   │                             last-no-events.json、captured-events.json（信息性；首次运行重建）、run.lock、
   │                             textfile/mijia_evidence.prom（emit-metrics 默认输出）
   └─ （deploy/evidence-run/ 已退役：事故产物移出后空目录已删除；run-once 拒绝 -OutDir 指向该路径）
```

说明：
- `events.json`（`probe/cs2/events.json`，在 deploy 之外）每次 events-export 原子覆盖；副本存于 `logs/snapshots/events-<id>.json`。含设备标识与事件元数据（无 token），按敏感取证元数据管理；其 ACL 不在包装器收紧范围内，按需自行处理。
- `state/captured-events.json` 只是**信息性缓存**（`out_dir` + 已采集 `event_id`），**不是证据，也不再决定跳过/成功**。删除安全；下次运行 agent 仍会全量复验。更换 `-Channel`/`-OutDir`/`-UniqueOutDir` 时它会被忽略（out_dir 不匹配）。**本目录现无该文件**：事故 run 的那份（`out_dir` 指向已退役的 `deploy/evidence-run`）已归档到事故目录 `state/captured-events.json`，避免误读为当前正式采集状态；缺失时 `pending_count` 记为全部事件，不影响是否调用 agent。
- `last-run.json` 每次运行覆盖；`last-success.json` 仅严格成功时写；`last-failure.json` 每次失败写；`last-no-events.json` 每次空事件观察写。三者各自独立，互不清除。
- 日志与 snapshots 不自动轮转/清理。
- 事故目录 `incidents/20261229-selftest-accidental-run/`（`INCIDENT.md`）：3 件真实片段在严格校验下通过，但属**测试误触、非正式验收、不采信为正式证据，仅留存**；详见 §10 与该目录 `INCIDENT.md`。它是归档区：不参与 agent 复验、不被包装器清理、也不应作为 `-OutDir`。

### 5.2 权限与 ACL

**Windows（本版默认自动收紧；仅 Windows、可用 `-SkipAclHardening` 关闭）**

`run-once.ps1` 在目录创建后（`finally` 内，含提前退出与 `-PreflightOnly`；**例外**：OutDir 拒绝在进入主流程前 exit 2，不创建任何目录/日志/状态，也不执行 ACL）对以下对象调用 `icacls`：
- 目标：`icacls <path> /inheritance:r /grant:r "*S-1-5-32-544:(OI)(CI)F" "*S-1-5-18:(OI)(CI)F" "*<当前用户SID>:(OI)(CI)F" /Q`（目录；文件用 `:F` 不带 OI/CI）。使用固定 SID 避免本地化账号名问题。
- **会被收紧的**（`OutDir` 默认 = 正式 `probe\cs2\evidence-run`；`LogDir`/`StateDir` 默认在 `probe\cs2\deploy` 下）：
  1. 本次运行**新建**的目录（`deploy\logs`、`deploy\state`、`OutDir`（默认 `probe\cs2\evidence-run`）若尚不存在及其缺失的父目录）——递归继承 `(OI)(CI)`；
  2. 位于 `probe\cs2\deploy` 下或本次新建的 `logs`/`state`/`OutDir` 目录本身（幂等重收紧）；
  3. `OutDir` 下的流水线子目录（若存在）：`clips`、`manifests`、`quarantine`、`index`、`staging`、`.staging`、`reports`、`runs`——**即使 OutDir 是位于 deploy 之外、预先存在的目录（默认正式目录就是这种情况），这些子目录仍会被重收紧**；
  4. 本次运行开始时间之后被修改/创建的文件与子目录：`logs`（含 `snapshots`）、`state`（含 `last-run.json`、`last-success.json`、`last-failure.json`、`last-no-events.json`、`captured-events.json`、`run.lock` 若本次写入）、`OutDir`（递归，含 agent 写的 clips/manifests/runs 等，以及本次复验/跳过涉及而被 agent 触及的文件）。旧文件（时间戳早于本次）不单独重收紧（但所在目录本身被收紧时，其继承 ACE 会按 Windows 继承规则传播到允许继承的子项）。
- **不会被修改的**：`probe\cs2\deploy` 本身及更上层目录；`probe\cs2\incidents\**`（默认运行完全不触碰；`-OutDir` 拒绝规则禁止指向）；`probe\cs2\clips`、`probe\cs2\repair-run`、`probe\cs2\events.json`、业务代码；`probe/g1/**`（含 `session.json`）；`probe\cs2\evidence-run` 目录本身若**预先存在**（默认 OutDir 位于 deploy 之外）——目录本身不动（日志有 `ACL_SKIP dir itself not modified`），只收紧其中本次产生的流水线子目录与本次修改/创建的文件。符号链接/联接点不跟随（`ACL_SKIP reparse point`）。
- **作用域与副作用**：只改 DACL（`/inheritance:r` 去掉继承 ACE，`/grant:r` 仅授权 Administrators/SYSTEM/当前运行账号完全控制），不改文件内容/哈希/所有者，不改 `probe\cs2\incidents` 归档、`events.json`、`session.json` 或业务代码。副作用：其它账号/工具（备份代理、其他运维账号、以别的身份运行的计划任务）可能失去对 logs/state/evidence 的访问；默认正式 `probe\cs2\evidence-run` 的 `clips/manifests/quarantine/index/reports/runs` 等子目录每次运行都会被重收紧（其目录本身若预先存在则不重收紧，可能仍继承较宽 ACL）；`-PreflightOnly` 也会执行收紧。
- **残余风险（不是防篡改）**：ACL 只缩小可访问主体，不能阻止同一账号、Administrators 或 SYSTEM 修改/删除证据与 manifest（见 §2.2）；不能证明证据未被替换（需独立可信基线：HMAC/只增式账本/受保护 state）；预存目录上的其它显式 ACE 不会被 `icacls` 自动剥离，只能事后告警 `ACL_RESIDUAL_ACE`；重解析点被跳过；`icacls` 失败或不在 PATH 只告警不阻断证据成功；`session.json` 未加固。**当前是研究原型，不是取证级不可伪造。**
- **语义**：`/inheritance:r` 去掉继承 ACE、`/grant:r` 把这三个 SID 的显式授权替换为完全控制。若预存目录上原本还有其它显式 ACE，`icacls` 不会自动剥离，收紧后会校验并输出 `ACL_RESIDUAL_ACE principal=<SID>` 警告（`acl_warnings` 计数），需人工核查。
- **失败处理**：任一路径 `icacls` 非 0 → `ACL_HARDEN_FAILED path=... icacls_exit=...` + 汇总 `ACL_WARN`；计入 `state\last-run.json` 的 `acl_failures` 与指标 `mijia_evidence_last_run_acl_failures`。**不把已完成的证据结果改成失败**，但属于需要人工处理的告警（受影响文件仍继承宽松 ACL）。`icacls.exe` 不在 PATH 时记 `ACL_HARDEN_UNAVAILABLE`。
- **幂等**：重复运行结果一致（自测对同一临时目录跑两次验证）。
- **回滚**（把被收紧目录恢复为继承父目录默认权限；**本手册未对真实产物目录执行**，需要时由运维确认后执行）：
  ```powershell
  # 仅示意；/reset 会移除显式 ACE、恢复从父目录继承（父目录仍需提供预期权限）
  icacls "D:\AiProject\MijiaSentryVault\probe\cs2\deploy\state" /reset /T
  icacls "D:\AiProject\MijiaSentryVault\probe\cs2\deploy\logs" /reset /T
  icacls "D:\AiProject\MijiaSentryVault\probe\cs2\evidence-run" /reset /T
  # 或只关闭后续自动收紧：运行 run-once.ps1 时加 -SkipAclHardening
  # 或临时给其它账号只读：icacls <path> /grant:r "BUILTIN\Users:(OI)(CI)RX"
  ```
  回滚后请重新跑一次 `-PreflightOnly`（建议在临时根或经确认的窗口内）确认权限不影响包装器写日志/状态。注意 `/reset /T` 会放宽正式证据目录下所有已收紧子项，仅在收紧确实影响其它流程时使用；一般只需用 `-SkipAclHardening` 停止后续收紧。
- **`session.json` 的 ACL 不由包装器修改**（只解析路径并检查存在）。当前 ACL 偏宽，建议仅保留运行账号、Administrators、SYSTEM。以下命令**未执行**，执行前确认没有其它工具/账号依赖该文件（可能影响现有 QR 登录/其它代理流程），并自担风险：
  ```powershell
  $f = "D:\AiProject\MijiaSentryVault\probe\g1\data\session.json"
  icacls $f /inheritance:r /grant:r "*S-1-5-32-544:F" "*S-1-5-18:F" "*$(([System.Security.Principal.WindowsIdentity]::GetCurrent().User.Value)):F"
  ```
  （上面的"未执行"只针对 `session.json`；包装器自动收紧的 `deploy/logs`、`deploy/state`、默认 `probe/cs2/evidence-run`（临时根）已在自测中验证（本轮 233 断言全过，含预存 OutDir 目录本身 `ACL_SKIP`、子目录/文件被收紧、`ACL_SKIP` 幂等）。上一轮曾在本机真实 `-PreflightOnly` 执行成功：`ACL_PASS dirs_ok=9 files_ok=2 failures=0 warnings=0`（当时默认 OutDir 为 `deploy/evidence-run`）；**本轮未对真实目录执行 PreflightOnly/ACL**。`session.json` 只做过"ACL 未被包装器改动"的临时目录等价验证。）

**Linux 模板（未验证，不支持生产）**：unit 以 `User=mijia-evidence`、`UMask=0077` 运行；`StateDirectory` 0700；会话 0600 归服务账号；`/etc/mijia-evidence/evidence.env` 0600（只放非敏感路径/配置）；camwatch 配置 0640 root:mijia-evidence；二进制 0755；unit/timer 0644。**任何 token/cookie 不得写入 env、unit、脚本或文档。**

### 5.3 保留建议（脚本不自动删除任何证据）

- `clips/`、`manifests/`、`quarantine/`（含 `quarantine/manifests/`）、`runs/`、`run-report.json`：**保留**，按调查/法务保全需要延长；quarantine 是失败尝试与旧证据的原件，勿删。
- `probe/cs2/incidents/20261229-selftest-accidental-run/`（事故归档）：**保留**为事故留存，**不采信为正式证据**，不参与复验；不得拷回 `probe/cs2/evidence-run/` 充当验收证据。其中 `evidence-run/manifests|run-report` 的路径字段为移动前路径，属预期（未改内容）。
- `logs/` 与 `logs/snapshots/`：建议至少 90 天（或覆盖完整事件调查周期）；人工归档。
- `index/` 随后续非空运行刷新覆盖；需要历史 SD 目录快照请运行后另存。
- `runs\<run_id>\` 会随每次 agent 运行增长（每次一个报告 JSON，很小）；不自动清理。
- `captured-events.json`、`last-run.json` 可重建；`last-success.json`/`last-failure.json`/`last-no-events.json` 可重建但会丢失历史心跳语义。`deploy/state/captured-events.json` 缺席是预期（已归档到事故目录），下次成功/失败运行后按需重建。
- 容量：探针观测单段 3.7–9.4 MB；失败重试每次尝试都可能新增一份 quarantine，损坏/被取代的旧 clip 也保留在 `quarantine/`。以实际目录大小为准。

---

## 6. 失败与告警判读

### 6.1 状态 / 退出码速查

| 现象（日志/状态） | 退出码 | 含义与首要动作 |
|---|---|---|
| `PREFLIGHT FAILED missing=...` / `status=preflight_failed` | 2 | 二进制、配置、session_file（来自配置）、ffmpeg/ffprobe 缺失或参数非法；本次未执行任何动作。补齐后重试 |
| `SESSION_FILE_UNRESOLVED ... degraded preflight` | 0（预检） | 配置里没解析到 `xiaomi.session_file`（键缺失/空值/流式写法等）：只检查配置存在并告警，不阻断；events-export 运行时自行读取。若实际运行因此失败按 export_failed 处理 |
| `EVENTS_EXPORT_FAILED` / `status=export_failed` | 3 | events-export 非 0（会话失效/过期、camwatch 配置错误、云网络/API 失败、**eventlist 满页到顶仍满页的硬失败**）或 events.json 缺失/非 JSON。看 `logs/events-export-<id>.err.log`。会话失效需人工 QR 重新登录；满页硬失败需缩小 `-hours` 分段重导（此路径**不写/不覆盖 events.json**）；不要打印/复制 token |
| `EVENTS_EMPTY` / `status=empty` | 0 | 窗口内 0 事件：正常空窗，不是摄像头/取证故障；未调用 agent、未拨号。写 `last-no-events.json`，不写 last-success。仍需外部心跳证明调度器活着 |
| `NO_EVENTS` / `status=no_events` | 0 | 仅 `-RunAgentOnEmptyEvents`：agent 空事件运行并报告 events_total=0（新 agent 不拨号）。写 `last-no-events.json`，不写 last-success |
| `EVIDENCE_VERIFIED` / `status=success` | 0 | 报告严格自洽、failed=0、events_total>0；写/刷新 `last-success.json`（`verification=strict`）。注意 success 里的 `skipped` 表示既有证据**复验通过**，不等于新抓取 |
| `EVIDENCE_FAILED` / `status=failed` | 1 | agent exit 1，或 exit 0 但报告 failed>0（含 failed_no_clip）。看 `RESULT` 行 / `run-report.json` 的 `results[].error` 与 `quarantine_new`。常见两类：校验/抓取失败（有 quarantine 或 error 含 validator/exit 1）、云超时时段（`sdprobe fetch exited with code 1`，无产物，见 §7.1；默认已内置重试）。失败事件下次仍为 pending 重试。写 `last-failure.json`；last-success 保留为上次真实成功 |
| `run-once: ERROR: refusing -OutDir ...`（不写日志/状态） | 2 | `-OutDir` 解析后等于退役的 `probe\cs2\deploy\evidence-run` 或位于 `probe\cs2\incidents` 之下（含 `..` 归一化）。**在创建任何目录/日志/状态/锁与子进程之前**拒绝；改用默认 `probe\cs2\evidence-run` 或其它非归档目录 |
| `REPORT_INCONSISTENT` / `status=report_inconsistent` | 4 | agent exit 0 但报告不自洽：空报告、行/汇总计数不符、有事件却报 events_total=0、字段缺失。绝不写 last-success；保留 `run-report.json` 与快照交人工排查（可能是实现回归） |
| `run-report.json missing or invalid` / `status=report_error` | 4 | agent exit 0/1 但报告缺失/JSON 非法（含顶层与 runs 归档均无）。先保留现场，再按报告缺失处理（可重跑；agent 幂等复验） |
| `AGENT_FATAL` / `status=agent_fatal` | 2 | agent 退出 2/其它非 0/1：参数/工具/events/索引/锁/超时。此路径不保证有 run-report；看 `logs/evidence-agent-<id>.err.log`（非敏感摘要） |
| `unexpected wrapper error` / `status=wrapper_error` | 4 | 包装器自身异常；看 `run-<id>.log` 与磁盘/权限 |
| `another run-once instance holds the lock` | 2 | 已有 run-once 实例在运行（`state\run.lock`）；不并发。**不写** last-run/last-failure（不覆盖运行中实例的状态） |
| `ACL_WARN` / `ACL_HARDEN_FAILED` / `ACL_RESIDUAL_ACE` | 不改退出码 | 本次 Windows ACL 收紧有路径失败/有残留显式 ACE：证据与状态文件可能仍继承宽松权限。按 §5.2 人工处理（修复 ACL 或改用具备权限的账号），并关注 `acl_failures`/`acl_warnings` 指标/字段 |
| `QUARANTINE_NEW` | 通常 1（若最终失败） | 本次新增失败/损坏原件或旧证据归档；即使最终成功也应抽查原因；**保留勿删** |

### 6.2 `run-report.json` 要点（源码/契约）

- 顶层字段：`run_id`、`started_at`、`finished_at`、`device`、`events_total`、`success`、`failed`、`skipped`、`retries`、`results[]`（新 agent 另有 `note`）；`results[]` 行：`event_id,type,event_unix,clip_start,status,attempts,file,manifest,error,reused`。
- manifest（`manifests\<event_id>_<clipStart>.json`，**文件名不含 run_id**）：字段含 `device`、`event`、`clip`、`final_file`、`sha256`、`size`、`duration_sec`、`frames`、`video`、`validation`、`attempts`、`fetched_at`、`run_id`、`supersedes`（可选，旧清单归档路径）。**最终 clip 名以 `final_file` 为准**（新命名见 §2.1；事故归档 3 件为旧命名）。
- `events_total`：去重后事件数（同 `event_id` 只保留首个；空 `event_id` 保留并判为单事件失败）。
- `success` / `skipped` / `failed`：`failed` 包含 `failed_no_clip`；`skipped` 表示已有证据**复验通过**（不是未检查）；`success` 表示本次新抓取并校验通过。**退出 0 只代表 failed=0，不代表有新片段**。
- 包装器的严格成功条件见 §4.1；不满足时看 `last-failure.json.reason`。
- 校验器 `clip-validate` 退出码：`0` 合格、`2` 不合格、`1` 用法/内部错误；agent 只在 `(0,valid=true)` 或 `(2,valid=false)` 一致时接受结论。`-mdat-tail-slack` 默认 0（严格）；正式运行不得传入非 0 值。

### 6.3 具体场景判读

- **`failed>0`**：先看 `failed_no_clip`（SD 无覆盖片段：检查 SD 同步/事件时间/窗口，必要时手工核对）还是抓取/校验失败（看 `error` 与 quarantine；网络/丢包可重试）。失败事件仍会在下次 pending 重试；提高 `-MaxRetries` 后重跑。失败后 last-success 仍是上次真实成功，`last-failure.json` 记录本次失败。
- **云 TLS 超时时段**：`results[].error` 为 `all N attempt(s) failed: attempt K: sdprobe fetch exited with code 1`，且无 quarantine/无 clip 产物，`sdprobe index` 成功 —— 多为小米云短时不可达（事故 run 的 4 个 failed 即此类，事后证实为 TLS 超时时段；见 §10 与事故目录）。现默认已内置云重试（§7.1）；仍失败则等待网络恢复后重跑同一命令即可，**不要**因此放宽 `clip-validate`。若 agent 在 index 阶段连续失败（3 次后 agent exit 2、无 run-report、`agent_fatal`），同样优先排查云网络/会话，而非证据损坏。
- **`status=success` 但 success=0、skipped=N**：本次没有新抓取，全部是复验通过的既有证据；若与 SD 索引/预期不符，看 `results[].error`（复验失败会转 failed 而不是 skipped）。
- **`quarantine/` 有文件**：可能来自本次失败尝试、复验失败的损坏件、或被新抓取取代的旧证据（`_old-<run_id>`）。`quarantine_new>0` 才代表本次新增；最终失败同时体现在 `failed>0`。**保留，勿删**。
- **SD 目录为空/索引失败**：`sdprobe index` 成功但索引为空 → 每个事件 `failed_no_clip` → agent exit 1、包装器 `failed`；`sdprobe index` 本身失败/超时/相机忙 → agent exit 2、无报告 → `agent_fatal`。先区分两者。
- **session/验证码失效**：events-export 报 auth 类错误非 0 退出（不自动刷新）；若 eventlist 仍能出但 P2P 阶段失败 → agent exit 2（index 失败）或事件重试耗尽。处理：人工重新 QR 登录，确认会话更新后先只跑 events-export，再跑 agent。不要把 token/验证码写进日志、脚本或工单。
- **调度器连续失败**：所有指标静止/`last-run.json` 陈旧 → 用外部心跳或 last-run 时间戳告警；`last-run.json` 每次覆盖，无"连续失败计数"，持续失败靠外部告警/日志聚合。`evidence-agent.timer` 需 `systemctl list-timers`/`is-failed`（§9，未验证）。
- **events-export 满页/警告**：**满页语义已改**——首页满页时自动倍增 limit（stderr 有 `eventlist returned N event(s) (limit X); re-querying with limit Y ...` 提示，非错误）；到上限（默认 1000）仍满页则返回错误 `eventlist returned N event(s), filling limit 1000; the API has no cursor/offset pagination, so the result cannot be guaranteed complete (narrow -hours to inspect)`，**events-export 非 0 退出且不写 `-out`**（不会输出可能不完整的集合；包装器 `export_failed` exit 3）。处理：缩小 `-hours` 分段重导。其它非致命提示：`synthesized event_id`（云端无 fileId）、`dropped ... outside window`。旧版 `hitting limit 1000 ... may be truncated` 软告警已不存在（仅保留在事故 run 之前的旧日志语境里）。
- **复验与旧证据**：`skipped` 前提是 hash+validator 都通过，但这只证明"当前文件对自洽"，不等于防篡改（见 §2.2）；旧探针 `probe/cs2/clips` 的 6 段（4 字节截断历史件）不要放进 `evidence-run` 当正式证据；事故归档 `probe/cs2/incidents/20261229-selftest-accidental-run/` 里的 3 件虽通过当前严格校验，仍**不采信为正式证据**、不得拷入正式目录充当验收证据。

### 6.4 agent 锁 / 陈旧锁

- `<out>\.evidence-agent.lock` 由 agent 启动时以独占创建方式写入（pid/started_at/run_id），正常结束在 defer 中删除。若已存在同名锁：agent 以 `exit 2` 退出，不碰证据、不拨号；包装器记 `agent_fatal`（`last-failure.json` 的 reason 为 `agent_exit_2_no_report` 或 `report_error`，看 stderr 日志中的 lock 信息）。
- **处理**：先确认没有 `evidence-agent.exe`/`run-once.ps1` 在运行（任务管理器/Get-Process；包装器锁 `state\run.lock` 也一并在确认后处理），再删除陈旧锁：
  ```powershell
  # 仅在确认没有 agent/run-once 进程后执行；不是常规操作
  Remove-Item -LiteralPath "D:\AiProject\MijiaSentryVault\probe\cs2\evidence-run\.evidence-agent.lock" -Force
  ```
  （默认 `<out>` 现为正式 `probe\cs2\evidence-run`；若显式 `-OutDir` 则用对应目录。）不清锁就重试会一直 `agent_fatal`（exit 2）。不要用删除 outDir 的方式"解锁"（会丢证据/历史）。

---

## 7. 重试 / 预算 / 人工兜底

### 7.1 重试语义（含云超时重试；均以最终二进制为准，本手册作者未真机验证）
- **每片段抓取**：最多 `-max-retries` 次**尝试**（默认 3）；每次尝试使用新的 `.staging\<run_id>\<clipStart>\attempt-N`，重新 `sdprobe fetch` + `clip-validate`；失败尝试移入 `quarantine\`（不覆盖已有同名文件，自动加后缀/run_id 区分）。evidence-agent 在两次尝试之间退避 **1s、2s、4s…**（`fetchRetryBaseWait=1s`，第 i 次尝试前等待 base×2^(i-2)；最后一次尝试后不再等待；`-max-retries` 仍是总尝试次数）。
- 校验失败触发重试是必要设计（探针记录显示首次抓取可能得到损坏/不完整 MP4）。`clip-validate` 现默认严格 BMFF（slack 0）；历史上 4 字节截断的探针片段不再默认接受。
- **sdprobe 云阶段重试**（`sdprobe` 内建，默认即启用）：`cloud.LoginWithToken` 与 `miss_get_vendor` 的 `cloud.Request` 各自最多尝试 **3 次**（`-retry-attempts` 默认 3）；退避指数增长 **2s、4s**（`-retry-delay` 默认 2s）；登录+取签总预算 **120s**（`-retry-budget` 默认 120s；`<=0` 关闭预算；等待下一次退避会越过预算则不再重试）。仅当本次调用返回错误时重试，成功立即返回；每次尝试失败向 stderr 写一行脱敏摘要（`sdprobe: <phase>: attempt i/N failed after ...`），全失败仍 exit 1。evidence-agent 不传这 3 个 flag，默认值生效；agent flags 未变。
- **sdprobe index**：evidence-agent 内最多重试 **3 次**（`indexAttempts=3`），失败间隔 **2s、4s**；全部失败 → agent exit 2、无 run-report（`agent_fatal` 语义不变）。sdprobe 自身 stdout/stderr 仍被丢弃，agent stderr 有每次失败摘要（不含敏感值）。
- **调用超时**：`-call-timeout` 默认 180s，作用于每次 sdprobe/clip-validate 调用；sdprobe 内部 120s 云预算低于该值（仍含后续拨号/Dial 时间）。探针观测单次抓取 11–21s（偶发 65s），需实跑校准。
- **包装器**：不重试 events-export / agent；失败事件留有记录，下次运行或人工重跑再试。
- **依据**：云重试细节见 `probe/cs2/retry-notes.md`（实现方单测/fake 验证：退避序列 [2s,4s]、index [2s,4s]、fetch [1s,2s]、预算耗尽提前停止等）；真实小米云恢复效果**未实测**（事故时段之后未经真机验证）。

### 7.2 预算（按默认值估算，数量级用途）
- 单次 agent（events>0）：index 最多 3 次尝试（每次 ≤ `call-timeout`，失败间隔 2s/4s）+ Σ每个待处理片段 `max-retries` 次 ×（1 次 sdprobe fetch（其中云阶段受 120s 预算且整体 ≤ `call-timeout`）+ 1 次 clip-validate（≤ `call-timeout`））+ 尝试间退避（每片段第 2/3 次尝试前 1s/2s）。已有有效证据复验只需 hash + validator（无 fetch；但仍需 SD index）。
- 极端上界示例：6 个新片段 × 3 次 × (180s+180s) + index 3×180s + 退避（6×3s + 6s）≈ 7044s ≈ **117 分钟**；实际成功抓取约 11–21s/段；云重试被 120s 预算截断，实际耗时通常远低于上界。systemd 模板 `TimeoutStartSec=7200` 按此量级，需按真实预算调整。
- 磁盘：每片段约 4–10 MB；失败重试/旧证据归档/损坏件都在 quarantine 或 clips 留存，建议预留 ≥ 数百 MB 并监控磁盘。
- 云端调用：每次运行 1 次 eventlist；**每次 events>0 的运行 agent 都会做 1 次 SD index P2P 会话**；72h 窗口+每日任务时同一事件会连续 2–3 天触发（见 §4.3）。
- 包装器现在**只在 events==0 时短路**；captured 状态不减少拨号次数（这是评审要求的安全性取舍）。

### 7.3 人工兜底步骤
1. **先止损**：暂停计划任务/定时器（§8），确认没有并发 P2P 消费者；保留 `probe/cs2/evidence-run/`（含 `runs/`、`quarantine/`）、`deploy/logs/`、`deploy/state/`（以及事故目录 `incidents/`，不得当证据用）。
2. **补窗口重导事件**：手动 events-export 加大 `-hours`（如 168，或分小窗口规避 1000 上限）；若满页硬失败，必须缩小窗口，不要依赖不完整导出。
3. **重跑证据采集**：`run-once.ps1`（默认输出正式 `probe/cs2/evidence-run`；每次都会复验已有证据、失败/未采集事件重试）；需要更多尝试时临时提高 `-MaxRetries`（4–5）并观察相机占用。**不需要**再为"已采集事件"设置 `-IgnoreCapturedState`（状态不再拦截）。若为云超时类失败（`sdprobe fetch exited with code 1`、无产物），默认重试已生效，等待云网络恢复后直接重跑；仍持续失败再排查会话/网络。
4. **先清陈旧锁**：若 `agent_fatal` 的 stderr 指向 `.evidence-agent.lock`，按 §6.4 确认无进程后删除锁再重跑。
5. **手工探针抓取**（已有能力，本手册未执行）：`sdprobe -action index/fetch -did <DEVICE_DID>` + `clip-validate`（见 §4.2 类似命令）；手工产物不写 manifests/run-report，不自动进入正式证据清单；正式证据以 agent 产出为准。
6. **会话失效**：按 `probe/g1` 既有 QR 登录流程人工重登；确认 events-export 0 退出后再重跑 agent。不自动刷新、不复制会话文件到别处。
7. **验证恢复**：`run-once.ps1 -PreflightOnly` → 一次真实运行 → 检查 `state\last-run.json.status=success`、`last-success.json.verification=strict`、`probe/cs2/evidence-run/run-report.json` 的 `failed=0` 且每行 success/skipped、manifest `sha256/final_file` 与实际 `clips/` 文件一致（manifest 文件名不含 run_id，clip 名以 `final_file` 为准）、`clip-validate -file <clip>`（默认严格）退出 0。（防篡改需另行做独立基线比对，见 §2.2。）
8. 需要摄像头端到端金丝雀：人工布置异动（间隔 >2 分钟、2–3 次）后走一次完整运行；会新增正常证据，不要与其它 P2P 使用者并发。

---

## 8. 回滚

变更最小、证据只增不删。回滚触发标准：连续失败且短期无法修复、怀疑干扰摄像头/其它使用、需要暂停自动取证、或 ACL 收紧影响其它流程。

- **停止定时任务（Linux 模板，未验证）**：`systemctl disable --now evidence-agent.timer`；`systemctl status evidence-agent.timer evidence-agent.service` 确认。正在运行等其结束，不中断写盘；确需中止 `systemctl stop evidence-agent.service`，保留其 .staging/quarantine/报告，不手动删除。
- **停止定时任务（Windows，若配置过）**：`schtasks /Change /TN "MijiaEvidence" /DISABLE`。本交付未创建计划任务/服务。
- **保留证据**：`probe/cs2/evidence-run/` 下的 `clips/`、`manifests/`、`quarantine/`、`index/`、`runs/`、`run-report.json`，以及 `deploy/logs/`、`deploy/logs/snapshots/` 不删；事故目录 `incidents/20261229-selftest-accidental-run/` 不删（仅留存、不采信）。脚本不自动清理证据；唯一删除是运行前把旧顶层 `run-report.json` 归档到 snapshots 后移除（其 `runs\<run_id>\` 归档仍在），以及本版归档时删除的空目录 `deploy/evidence-run`。
- **恢复脚本/配置**：仓库不是 git；修改前先复制备份（如 `run-once.ps1.bak-YYYYMMDD`），回滚即还原备份并重跑 `-PreflightOnly`。本次（22:15）对 `run-once.ps1`/`selftest.ps1`/`README.md` 的修订与事故归档的回滚步骤见事故目录 `INCIDENT.md` §6（默认 OutDir 改回、删除 OutDir 拒绝块、归档移回等）。
- **ACL 回滚**：见 §5.2（`icacls <dir> /reset /T` 恢复继承；或加 `-SkipAclHardening` 停止后续收紧）；`session.json` 未被包装器修改。
- **状态文件**：`captured-events.json` 可删（只影响 pending 统计）；`last-success.json`/`last-failure.json`/`last-no-events.json` 可删（指标回到"无记录"）；**不要**删除 `manifests/`（会失去幂等/复验依据并可能重复抓取）。回滚/升级后若想清掉旧语义的 last-success，删除 `state\last-success.json` 即可（emit-metrics 也会拒绝把无 `verification=strict` 的文件计为成功）。
- **陈旧锁**：仅确认无进程后删除 `.evidence-agent.lock` / `state\run.lock`（见 §6.4）。
- **卸载（不推荐作为常规回滚）**：保留证据目录，仅移除 `/etc/systemd/system/evidence-agent.{service,timer}` 并 `systemctl daemon-reload`；彻底删除证据须由保管责任方书面确认。

---

## 9. Linux systemd 模板（仅未验证脚手架）

> **状态：Linux 尚不支持生产。** `evidence-agent.service`、`evidence-agent.timer`、`evidence.env.example`、`metrics-alert.md` 中的 bash/jq 骨架均为**未在目标 Linux/VPS 部署或实测的模板/占位**，保留仅作上线前参考。不要直接用于生产取证。

**上线前必须项（缺一不可）**：

1. **Linux 二进制未构建**：`probe/bin` 只有 Windows `.exe`；`events-export`、`evidence-agent`、`sdprobe`、`clip-validate` 的 Linux 版本未构建/未验证。模板 `/opt/mijia-evidence/bin/*` 是占位。
2. **ffmpeg/ffprobe 传入方式缺失**：`evidence-agent` 调 `clip-validate` 时不传 `-ffmpeg/-ffprobe`（flags 未变），`clip-validate` 当前**没有**环境变量入口，默认路径是 Windows 专属的相对路径（`.tools/ffbin/node_modules/@ffmpeg-installer/win32-x64/ffmpeg.exe` 与 `@ffprobe-installer/.../ffprobe.exe`，从 cwd 向上 8 层或可执行文件祖先 3 层查找）。Linux 上需二选一：
   - **正式方案（待实现方）**：`clip-validate`/agent 支持 Linux 工具路径（环境变量或参数透传），或构建时按平台选择默认路径。
   - **部署侧权宜（不改代码；未验证）**：利用默认路径解析逻辑，在 `WorkingDirectory`（模板为 `/var/lib/mijia-evidence`）下按默认**相对布局**放置 Linux 版可执行文件/符号链接，例如 `/var/lib/mijia-evidence/.tools/ffbin/node_modules/@ffmpeg-installer/win32-x64/ffmpeg.exe -> /usr/bin/ffmpeg`（ffprobe 同理）。路径名带 `win32-x64` 只是字符串约定；这依赖内部实现细节，任何构建变化都可能失效，**不得作为生产长期方案**，仅用于把模板跑起来做验证。
3. **ACL/权限**：模板按 `User=mijia-evidence`、`UMask=0077`、`StateDirectoryMode=0700` 设计；需实际验证目录/证据/会话/日志权限与 `ProtectSystem=strict`、`ReadWritePaths`、`RestrictAddressFamilies` 等加固项在真实 Go 二进制上可用（未验证）。会话文件（`/var/lib/mijia-evidence/probe/g1/data/session.json`，0600，服务账号可读）与 camwatch `session_file` 指向同一文件；`sdprobe` 默认会话路径相对工作目录，agent 不传 `-session`。
4. **锁与单会话**：agent 的 outDir 锁（`.evidence-agent.lock`，陈旧需人工清理）与 `sdprobe`/米家 App 等其它 P2P 消费者都不被 systemd 感知；`Conflicts=` 需按实际 unit 名称核实后启用（模板中注释掉）。不要并发启动多个 agent/systemd 服务。
5. **空事件与包装**：agent 新契约下空 events 不拨号，因此模板直接跑 agent 也可空窗不拨号（以最终 Linux 构建为准，**未验证**）；但模板没有 captured 统计、last-success/last-failure、ACL 收紧、日志/snapshot。若需与 Windows 等价，须写等价 shell 包装器（**未提供/未实测**）。
6. **日志/告警实测**：journald 日志、`systemctl is-failed`、timer 触发、`OnFailure=` 通知、Prometheus textfile 接入（emit-metrics.ps1 依赖 Windows PowerShell + `state\*.json`，Linux 不适用；metrics-alert.md §5 的 bash+jq 骨架未实测）。systemd 直跑不生成 `state\last-run.json`，也没有 `last-success/last-failure/last-no-events` 语义。
7. **camwatch 配置/会话导入**：Linux 版 `camwatch-g1.yaml` 与会话需人工准备；本交付不含。`/etc/mijia-evidence/evidence.env` 仅非敏感路径（0600）。

参考部署步骤（**均未执行**，按目标机实际路径调整；不含凭据）：

```bash
# 1) 服务账号与目录（示例）
useradd --system --home-dir /var/lib/mijia-evidence --shell /usr/sbin/nologin mijia-evidence
install -d -m 0700 -o mijia-evidence -g mijia-evidence /var/lib/mijia-evidence /var/lib/mijia-evidence/probe/g1/data
install -d -m 0755 /opt/mijia-evidence/bin
install -d -m 0750 -o root -g mijia-evidence /etc/mijia-evidence
# 2) 放置 Linux 二进制（待构建）、会话(0600)、camwatch 配置、evidence.env(0600 root:root)
# 3) 安装单元
install -m 0644 evidence-agent.service evidence-agent.timer /etc/systemd/system/
systemctl daemon-reload
# 4) 先人工跑一次并检查，再启用 timer
systemctl start evidence-agent.service
systemctl status evidence-agent.service
journalctl -u evidence-agent --since -15min --no-pager
systemctl enable --now evidence-agent.timer
systemctl list-timers evidence-agent.timer
```

模板注释（service/timer 文件头）已标注"NOT deployed / NOT tested / template only"；`evidence.env.example` 只列非敏感变量。

---

## 10. 验证记录与未验证项

### 已实际执行并验证（本轮事故遗留处置：2026-12-29 22:00–22:15；并含上一轮 21:50 前后加固记录）

- **静态检查**（本轮重跑）：`run-once.ps1`、`emit-metrics.ps1`、`selftest.ps1` PowerShell AST 解析 **0 错误**；三者**纯 ASCII**（字节检查）。
- **mock 自测**（`probe\cs2\deploy\selftest.ps1`，临时根目录在 `%TEMP%`，mock 二进制由内置 C# 经 .NET Framework `csc.exe` 编译；不触网/不拨号/不读真实会话）：**233 项断言全部通过，0 失败**（退出码 0，临时目录已清理）。**本轮新增**（既有断言全部回归通过）：
  - 默认参数（在临时根内以脚本副本、不带任何参数运行）：Root 由脚本位置推导到临时根、`-OutDir` 默认 `<root>\probe\cs2\evidence-run`（正式证据目录）、`-LogDir`/`-StateDir` 仍为 `deploy\logs`/`deploy\state`；不创建 `deploy\evidence-run`；`probe\cs2\incidents\<fixture>\evidence-run` 诱饵目录与 clip 未被写入；agent 报告落在默认正式路径；
  - 预存默认 OutDir（位于 deploy 之外，模拟真实正式目录）：日志有 `ACL_SKIP dir itself not modified`、目录本身 ACL 身份列表不变；`clips` 子目录、clip、run-report 被收紧；无 `ACL_HARDEN_FAILED`；第二次 `-PreflightOnly` 仍跳过 OutDir 本身、不重复调用子进程、无失败；
  - OutDir 拒绝：退役 `probe\cs2\deploy\evidence-run`、`probe\cs2\incidents\...\evidence-run`、`probe\cs2\evidence-run\..\incidents\evil`（`..` 归一化）三种均 **exit 2**，不创建目录/日志/状态，子进程 0 次；
  - 显式 `-OutDir/-LogDir/-StateDir` 覆盖生效（自定义路径；默认正式目录与默认 StateDir 均未被创建/写入）——修复初始化块 `$script:OutDir/$LogDir/$StateDir = ''` 静默清空参数缺陷后的回归；
  - guard：真实 `probe\cs2\deploy`、正式 `probe\cs2\evidence-run`、`probe\cs2\incidents` 三棵树在自测前后逐项（路径/大小/LastWriteTimeUtc）不变；临时根在 `%TEMP%` 下且不在真实 `probe\cs2` 下；
  - agent 全 success / 全 skipped（均写 last-success，`verification=strict`）；
  - agent exit 1 部分失败（exit 1、`failed`、写 last-failure、**保留**上次 last-success 不变）；
  - `failed>0` 但 agent exit 0（包装器 exit 1、`failed`、不写 last-success、reason=`agent_exit_0_but_failed_gt_0`）；
  - 空报告（`report_inconsistent` exit 4、reason=`report_counts_do_not_add_up`、不写 last-success）；行/汇总不符（`report_rows_status_mismatch`）、计数不相加（`report_counts_do_not_add_up`）；
  - agent exit 2（`agent_fatal` exit 2、无 last-success）；报告非法 JSON（`report_error` exit 4、reason=`report_invalid_json`）；报告缺失（reason=`report_missing`）；有事件却报 events_total=0（`report_zero_but_events_present`）；
  - events-export 失败（exit 3、`export_failed`、agent 未被调用）；events.json 非法（exit 3、`events_json_invalid`）；缺二进制（exit 2、`preflight_failed`、无子进程）；
  - 空事件窗口（exit 0、`empty`、**不调用 agent**、写 `last-no-events.json`、不写 last-success）；`-RunAgentOnEmptyEvents` + 报告 events_total=0（exit 0、`no_events`、写 `last-no-events.json`、不写 last-success）；
  - captured 状态全命中时仍调用 agent（captured 状态仅影响 pending_count；后续失败不会被当成 `NO_NEW_EVENTS`/成功）；
  - 报告仅写 `runs\<run_id>\run-report.json` 时回退发现并归档/写 last-success；
  - 配置 `xiaomi.session_file` 解析：相对路径（按项目根）、带引号+行内注释、`-Config` 备用配置、缺失会话文件（预检失败并列路径）、键缺失（降级 `SESSION_FILE_UNRESOLVED` 仍通过）、配置文件缺失（失败）；
  - Windows ACL（临时目录）：`logs`/`state`/新建的默认 `probe\cs2\evidence-run` 及 `clips` 子目录、clip、last-run/last-success、run-report、run 日志均为受保护 DACL 且仅含 Administrators + SYSTEM + 当前用户；`probe\cs2\deploy` 父目录、camwatch 配置、mock 会话文件 ACL 未被改动；重复运行幂等；`-SkipAclHardening` 跳过并记录；真实 `deploy`/正式 `evidence-run`/`incidents` 三棵树在自测前后无变化（guard 断言）；
  - `emit-metrics.ps1`：在 success / failure-after-success / failed>0-exit0 / empty / no_events / legacy last-success / malformed last-success / 缺失 state 下均退出 0 且输出通过 Prometheus 文本格式校验（HELP/TYPE/样本/标签/有限数值）；`empty`/`no_events`/legacy/malformed 均不计成功（`last_capture_success_timestamp_seconds` 为 0 或仅来自严格有效 last-success）；失败运行不推进成功时间且 `last_failure_info{status,reason}` 正确。
- **事故归档校验（本轮）**：`evidence-run` 8 个文件移动前后逐项 sha256+size 对比 **diff=0**；3 个 clip 的 sha256/size 与对应 manifest 一致；`captured-events.json` 移入事故目录 `state/` 并从 `deploy/state` 移除（副本即原件）；`deploy/logs` 对应日志/快照原件保留；空目录 `deploy/evidence-run` 删除。
- **真实二进制预检**：**本轮未对真实仓库执行 `-PreflightOnly` 或任何真实流水线**；`-PreflightOnly` 仅由 selftest 在 `%TEMP%` 临时根内执行（含脚本副本默认参数与自定义目录）。上一轮（21:46:25）曾在真实仓库退出 0：`session_file resolved from config xiaomi.session_file: ...\probe\g1\data\session.json`、`preflight ok`、`ACL_PASS dirs_ok=9 files_ok=2 failures=0 warnings=0`、`last-run.json.status=preflight_ok`——该记录为历史，当时默认 OutDir 为 `deploy/evidence-run`，本轮默认已改为 `probe/cs2/evidence-run`。
- **只读核对**：`evidence-agent.exe -h`、`clip-validate.exe -h`（`-mdat-tail-slack` 默认 0）为上一轮记录；本轮只读核对：events-export 源码（满页到顶硬失败、不写 `-out`）、evidence-agent 源码 `types.go`/`workflow.go`/`main_test.go`（manifest 文件名不含 run_id、manifest 含 `run_id` 字段、新 clip 命名 `eventIDToken`）、`probe/cs2/retry-notes.md`、事故 run 的 `run-report.json`/manifests/logs 实物。
- **未执行**：`session.json` 的 ACL 修改（命令见 §5.2，标注未执行）；对真实产物目录的 ACL 回滚；Windows 计划任务；任何 Linux 命令。

### 事故记录（已归档；不采信为正式证据）

- 加固自测**第一轮**（约 21:35:30–21:40:06）中，`run-once.ps1` 顶部的 `$script:Root = ''` 在脚本作用域误清了 `-Root` 参数（PowerShell 中脚本作用域 `$script:Root` 与 `$Root` 是同一变量），使 mock 自测首个用例在**真实根目录**执行了一次真实流水线（run_id=`20261229-213529938`）：
  - `events-export.exe` 真实查询云端 eventlist 并重写 `probe\cs2\events.json`（内容不变：1,518 bytes，SHA256 与运行后快照一致）；
  - `evidence-agent.exe`（旧构建；当次为"旧 evidence-agent + 新 sdprobe"组合，早于 21:45 严格校验器与 21:57 重试版；事故二进制未单独留档）真实拨号抓取：`events_total=7 success=3 failed=4 skipped=0 retries=8`，`agent_exit=1`；3 个真实片段与 3 个 manifest、索引 `index\sd-index-ch0.json`、`run-report.json` 落入 `probe\cs2\deploy\evidence-run`，对应 `logs/`、`state/`（`last-failure.json`、`captured-events.json`）保留；`quarantine_new=0`；
  - 该次运行未修改 `probe/cs2/clips`、`probe/cs2/events.json` 内容、`session.json` 或业务代码；但**违反"不访问摄像头、不运行真实 P2P"的授权红线**，特此记录并上报 lead。
- **已归档（22:04–22:05）**：产物原样移至 `probe/cs2/incidents/20261229-selftest-accidental-run/`：`evidence-run/`（3 clip + 3 manifest + index + run-report，原样未改内容）、`logs/`（对应 run 日志与快照副本，原 `deploy/logs` 保留）、`state/`（从 `deploy/state` 移出的 `captured-events.json` 与 `last-failure.json` 副本）、`INCIDENT.md`。原 `deploy/evidence-run` 空目录已删除；`deploy/state/last-failure.json` 保留；**未删除任何事故证据/日志/清单/报告**。回滚步骤见 `INCIDENT.md` §6。
- **3 件成功片段（严格校验实测）**：security-auditor 用当前严格 `clip-validate`（`-mdat-tail-slack` 默认 0）实测 3 件**全部通过**（exit 0、valid=true、box_ok=true、decode_errors=0；8,082,047 / 3,747,025 / 1,100,799 bytes；dts_warnings 136/25/0；frames 983/959/820）；sha256/size 与 manifest 一致（本手册作者归档前后复核）。三件是**完整件**，不存在旧探针 6 段那种 4 字节尾部截断。但它们仍属测试误触产物：**不采信为正式证据，仅留存**；上一版"可能因 4 字节尾部差异不合格 → quarantine/重抓"的推测**已被实测否定，不再保留**。正式证据只以 `probe/cs2/evidence-run/` 为准，不得把这 3 件拷回充当验收证据。
- **4 件失败**：events `600000000000000001`、`600000000000000002`、`600000000000000003`、`600000000000000004`，各 `attempts=3`，error 均为 `all 3 attempt(s) failed: attempt 1/2/3: sdprobe fetch exited with code 1`；`quarantine_new=0`，无 clip/manifest 产物。**事后证实失败原因是当时小米云 TLS 超时时段**（短时故障），不是片段损坏、不是 4 字节问题、也不是校验器拒绝。`sdprobe index` 成功、3 个事件抓到即印证。重试已加入（§7.1），未真机验证。
- **已修复/加固**：删除 `$script:Root = ''`；`selftest.ps1` 显式钉住 `-Root/-BinDir/-Config/-EventsJson/-OutDir/-LogDir/-StateDir` 并加 guard（上轮 188 项通过）。**本轮**：移除 `$script:OutDir = ''`/`$script:LogDir = ''`/`$script:StateDir = ''`（同一类脚本作用域参数覆盖缺陷，导致显式 `-OutDir/-LogDir/-StateDir` 被静默丢弃并回落到默认值；已加回归用例）；默认 `-OutDir` 改为正式 `probe\cs2\evidence-run`；新增 OutDir 拒绝规则（退役路径/incidents 子树，创建任何东西前 exit 2）；selftest 扩到 **233 项全过**，guard 覆盖真实 `deploy`、正式 `evidence-run`、`incidents`。`probe/cs2/events.json` 被同内容重写（mtime 变），不属于本交付范围。

### 未验证 / 待验证（明确不声称已可用）

- **真实端到端验收**：由 lead 在授权下执行 events-export 真实导出与 evidence-agent 真机抓取/校验（包括新锁、复验跳过、历史保留、runs 归档、新 clip 命名、云重试、默认 OutDir=正式目录时 ACL 收紧对正式目录子目录的影响、显式路径覆盖的真实行为），之后更新本节。本手册作者本轮未执行任何真机/云调用。
- 并行实现方的新行为（§2.1：云重试、final clip 命名含 eventID token、runs 归档、quarantine 命名等）仅做了源码只读核对与包装器侧 mock 验证，**未真机验证**；另一实现方截至 22:09 仍在收尾（`evidence-agent.exe` 22:08:50 重建），具体命名/行为**以最终二进制与运行后 `manifest.final_file` 为准**。
- 事故归档 3 件的严格校验结论来自 security-auditor 实测记录；本手册作者仅复核 sha256/size 与移动完整性，本轮未重新运行 `clip-validate`。
- Linux 二进制、systemd 单元、加固指令、env、bash+jq 骨架、ffmpeg 替代布局方案均未验证。
- 真实耗时/限流/SD 卡保留时长/云端检出时延/长期稳定性/多事件并发未测量；云重试的真实恢复效果未测。
- Windows 计划任务、外部心跳脚本、Prometheus/Alertmanager 实际抓取与告警规则未实测（只有 textfile 语法级校验）。
- 真实 `state` 下的 last-success/last-failure 语义仅以 mock 状态与（上一轮）真实预检验证；emit-metrics 未在真实 Prometheus 抓取。
- 安全边界：未实现独立可信基线（HMAC/只增式账本/受保护 state），当前**不防**同一账号同时替换 manifest + clip（§2.2）；ACL 收紧不构成不可伪造性，当前是研究原型、不是取证级系统。
- 无任何 SLA/可用性/时效承诺；探针级工具，随时可能因固件/云端/鉴权变更失效。

### 交付物清单（脚本/文档位于 `probe/cs2/deploy/`；事故归档位于 `probe/cs2/incidents/20261229-selftest-accidental-run/`）

- `README.md`（本文件，已按事故遗留处置版同步）
- `run-once.ps1`（Windows 一次性编排；默认 `-OutDir`=正式 `probe\cs2\evidence-run`，`-LogDir`/`-StateDir` 仍在 `deploy`；拒绝退役/归档 OutDir；显式路径覆盖生效（修复初始化块清空参数的缺陷）；严格 last-success/last-failure/last-no-events、captured 仅信息性、session_file 从配置解析、Windows ACL 收紧、报告严格校验与 runs 回退发现）
- `emit-metrics.ps1`（state → Prometheus textfile；严格 last-success 校验，新增 last_success_file_valid / last_failure / last_no_events / acl_failures / report_consistent 指标）
- `selftest.ps1`（离线 mock 自测：233 断言；只动 `%TEMP%` 临时根——默认参数用例运行临时根内的脚本副本；guard 覆盖真实 `deploy`、正式 `evidence-run`、`incidents` 三棵树）
- `metrics-alert.md`（失败分级、PromQL 骨架、金丝雀/外部心跳、Linux 采集差异；已同步新状态/指标语义）
- `evidence-agent.service`、`evidence-agent.timer`、`evidence.env.example`（systemd 模板与非敏感 env 示例；头注标注未验证脚手架，Linux 不支持生产）
- `.gitignore`（logs/、state/、`evidence-run/`（已退役的 deploy 内路径）、`.selftest/`、session*、*.env 等；selftest.ps1 的临时根在系统 `%TEMP%`，不落仓库；`probe/cs2/evidence-run` 与 `probe/cs2/incidents` 不在该文件覆盖范围，将来 `git init` 需在仓库根 `.gitignore` 处理）
- 事故归档（`probe/cs2/incidents/20261229-selftest-accidental-run/`）：`INCIDENT.md`、`evidence-run/`（3 clip + 3 manifest + index + run-report，原样）、`logs/`、`state/`；**仅留存，不采信为正式证据**
