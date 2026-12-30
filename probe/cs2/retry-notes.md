# CS2 云请求重试/退避与错误脱敏说明（retry-notes）

> **公开整理说明（2026-12-30）**：本文中的设备标识、事件/片段 ID 与精确时间已替换为合成或脱敏值。另：`sdprobe -did` 现为必填参数，下文「无网络冒烟」两条命令在当时未带 `-did`，复现时请补 `-did <DEVICE_DID>`。

范围：仅改 `probe/go2rtc-cs2/cmd/sdprobe/**`、`probe/go2rtc-cs2/cmd/evidence-agent/**`，重编 `probe/bin/sdprobe.exe` 与 `probe/bin/evidence-agent.exe`。未改 `pkg/xiaomi/miss`、`pkg/xiaomi/sd`、clipvalidate、camwatch、deploy、docs、clips、repair-run、正式 evidence-run。

## 背景

小米云偶发 `net/http: TLS handshake timeout` / `miss_get_vendor ... context deadline exceeded (Client.Timeout exceeded while awaiting headers)`（进程内 HTTP client 超时 15s）。此前 evidence-agent 在 index 阶段一次失败即 `index: sdprobe index exited with code 1` 致命退出且无 run-report；抓取阶段 4 个事件连续 3 次失败后又自愈，说明属短时故障而非永久失败。

## sdprobe（cmd/sdprobe/main.go）

- 新增 flag（均有默认值，原有 flags 不变）：
  - `-retry-attempts` 默认 3：`cloud.LoginWithToken` 与 `miss_get_vendor` 的 `cloud.Request` 各自最多尝试次数。
  - `-retry-delay` 默认 2s：首次退避基准，指数增长（2s、4s）。
  - `-retry-budget` 默认 120s：云阶段（登录 + 取签）总预算；`<=0` 关闭预算。
- 仅当本次调用返回错误时重试；成功立即返回，不做额外等待。
- 登录每次尝试新建 `xiaomi.NewCloud("xiaomiio")`，避免同一对象上 `LoginWithToken` 中途失败留下半更新的 `ssecurity/cookies/passToken`；成功后再用该 Cloud 取签。
- `cloud.Request` 每次调用自行生成 nonce/签名、只读 auth 字段，重试同一已登录 Cloud 安全；`miss_get_vendor` 失败重试，但登录成功后的 15s TLS 超时若属账号/签名失效不在本改动范围。
- sign 仍只留在内存中拼 `xiaomi://` URL，不落盘。
- 预算判断：等待下一次退避会越过预算则不再重试。最坏预算内耗时估算：登录 3×(最多 2 个 15s 请求)+2s+4s，取签 3×15s+2s+4s；实际受 120s 预算约束，低于 evidence-agent 默认 180s `-call-timeout`（仍含后续拨号/Dial 时间，未做端到端真机计时）。
- 每次尝试的失败摘要写 stderr：`sdprobe: <阶段>: attempt i/N failed after <耗时>: <脱敏错误>[; retrying in 2s]`；全部失败仍 `fail(...)` → exit 1，错误信息为最后一次脱敏后的错误。

## 错误脱敏

- `fail` 改为经 `formatFailure` → `sanitizeErr` 输出。
- `sanitizeErr`：若错误链含 `*url.Error`，仅保留底层 cause（如 `net/http: TLS handshake timeout`、`context deadline exceeded (Client.Timeout exceeded while awaiting headers)`），天然不输出带 query 的 URL；其它错误文本先剥离任意 `http(s)://`、`xiaomi://` 的 `?query` 与 `#fragment`。
- `scrub`：对 `passToken/serviceToken/ssecurity/cookie/userId/cUserId/sign/signature/p2p_id/client_private/client_public/device_public/app_pubkey/deviceId/ick/token/nonce/_nonce/rc4_hash__` 等 `key=value` 置为 `[redacted]`；并用会话里的 `userId/passToken` 精确值做全文替换（长度 ≥4）。折叠空白为单行，超过 240 字符截断并追加 `...(truncated)`。
- 保留可诊断性：`sdprobe: passToken login: net/http: TLS handshake timeout`。
- 局限：不识别 `key:`/`"key": "value"` JSON 或其它自定义格式的敏感输出；该类输入目前来自小米响应体（`xiaomi: <body>`），若未来响应体可能含凭据，需再扩规则。

## evidence-agent（cmd/evidence-agent）

- index（`index.go`）：`sdprobe -action index` 非零退出或超时（exec 错误）重试，最多 3 次（`indexAttempts=3`），间隔 2s、4s（指数，`indexRetryBaseWait=2s`），仅失败时重试；全部失败返回 `sdprobe index exited with code N (after 3 attempt(s))`（或超时错误包装），上层仍 `fatal(stderr, "index", err)` → exit 2，无 run-report，语义不变。每次失败向 stderr 写一行摘要：`evidence-agent: index attempt i/3 failed: <err>; retrying in <delay>`；sdprobe 自身 stdout/stderr 仍丢弃，不改成全量打印（错误仅含退出码/超时，`runSDProbe` 不捕获子进程输出）。
- 抓取（`workflow.go` `fetchWithRetries`）：每个 attempt 开始前（i>1）退避 `1s、2s、4s…`（`fetchRetryBaseWait=1s`，`retryDelay(base, i-1)`）；`maxRetries` 仍是总尝试次数，groupFetch 每组只抓一次、失败隔离/隔离区/清理逻辑未动；最后一次尝试后不再睡。
- 测试可注入：`var retrySleep = time.Sleep`（index.go，同包），`TestMain` 置为 no-op；新测试用 `recordRetrySleeps` 断言退避序列。
- index 重试是同一 run 内的进程内重试；不在重试之间重新删除 index 文件（stale 清理只在进入 fetchIndex 时做一次）。
- 兼容性：未改 evidence-agent 任何 flag、退出码；新增仅 sdprobe 的 3 个可选 flag（旧调用方式默认即启用重试）。未引入外部依赖（仅标准库：errors/io/net/url/regexp/time）。

## 验证记录（2026-12-29，本机）

Go：`D:\AiProject\MijiaSentryVault\.tools\go\bin\go.exe`（go1.26.12 windows/amd64），工作目录 `probe/go2rtc-cs2`。

- `go fmt ./cmd/sdprobe ./cmd/evidence-agent ./cmd/evidence-agent/testdata/fakesdprobe`：仅格式化了改动的文件。
- `go vet ./cmd/sdprobe ./cmd/evidence-agent`：exit 0。
- `go test ./cmd/sdprobe -count=1 -v`：PASS（10 个用例：无失败不重试、瞬时失败两次后成功且退避 [2s,4s]、全失败只尝试 3 次且只退避 2 次、预算耗尽提前停止、attempts=0 兜底、url.Error 去 URL/query、敏感 key 脱敏、会话值精确脱敏、截断/折叠/保留短错误、formatFailure）。
- `go test ./cmd/evidence-agent -count=1`：ok（9.06s，全包通过，含新增：`TestRunIndexTransientFailureRetriedThenSucceeds`（fake index 失败 2 次后成功 → exit 0、index 调用 3 次、退避 [2s 4s]、stderr 逐次摘要且无敏感词）、`TestRunIndexFailureIsFatal`（扩展：3 次全失败 → exit 2、无 run-report、fetch=0）、`TestRunIndexNoBackoffWhenFirstAttemptSucceeds`、`TestRunFetchRetryBackoffBetweenAttempts`（[1s 2s]，fetch 3 次，maxRetries=3）、`TestRunFetchBackoffStopsAfterFinalAttempt`（[1s]，无末次退避）、`TestRetryDelaySchedule`）。
- 构建：`go build -trimpath -o ..\bin\sdprobe.exe ./cmd/sdprobe`、`go build -trimpath -o ..\bin\evidence-agent.exe ./cmd/evidence-agent` 均 exit 0；产物 `sdprobe.exe` 10,035,712 bytes、`evidence-agent.exe` 4,186,112 bytes。
- 二进制 `-h`：evidence-agent flags 与之前一致（`-events -out -sdprobe -validate -max-retries -channel -call-timeout`）；sdprobe 新增 `-retry-attempts/-retry-delay/-retry-budget` 默认 3/2s/2m0s。
- 无网络冒烟：`sdprobe.exe -session <不存在路径>` → exit 1，stderr `sdprobe: session: open ...: The system cannot find the path specified.`；`sdprobe.exe -retry-attempts 0` → exit 1，`sdprobe: flags: -retry-attempts must be >= 1, got 0`。
- fake 扩展：`fakesdprobe` 新增 `FAKE_SD_INDEX_FAIL_TIMES`（前 N 次 index 失败，之后成功；未设置时 `FAKE_SD_INDEX_EXIT` 仍恒失败）。

## 未验证项

- 真机/真实小米云调用未做（网络不可达，按红线禁止）：真实登录/取签重试与 120s 预算的实际耗时、真实 15s 超时触发路径、真实端到端 evidence-agent index 恢复均未实测；仅用单测与 fake 验证。
- 真实 `miss_get_vendor` 在登录后因服务端会话问题持续失败时，本改动只重试同一 Cloud 的 Request，不会重新登录；该场景未覆盖。
- 未测试真实 Windows 下 `exec` 超时重试的端到端时间线（已有 fake sleep 超时用例通过）。

置信度：高（逻辑/格式/单测/构建均已验证）；真实云恢复效果中等（依赖网络恢复后实测）。
