# 监控与告警接入（骨架）— devops-engineer

> 定位：探针级取证流水线的**建议**监控接入方式，不是已上线的生产监控，也没有任何 SLA 承诺。
> 本文件里的规则、cron、curl、bash 片段**均未在本会话的真实 Prometheus/Alertmanager/目标 VPS 上实测**；
> 只有 `emit-metrics.ps1` 在 Windows 本机用 **mock 二进制产生的自测状态**验证过输出格式与成功/失败/空事件语义（见文末"已验证/未验证"）。
> 本版随包装器加固同步：last-success 严格校验、last-failure/last-no-events 独立状态、`no_new_events` 退役、captured 状态仅信息性、新增 ACL 失败计数。

## 1. 数据来源（事实依据）

由 `run-once.ps1` + `evidence-agent.exe` 实际产生（字段来自源码审阅与 mock 自测，见 README）：

| 来源 | 路径（默认，相对 `probe/cs2/deploy/`） | 关键内容 |
|---|---|---|
| 包装器状态（每次运行覆盖） | `state/last-run.json` | `timestamp`、`run_id`、`status`、`exit_code`、`hours`、`events_count`、`pending_count`（仅信息性）、`events_export_exit`、`agent_exit`、`report_consistent`、`report{events_total,success,failed,skipped,retries,results_count,run_id}`、`quarantine_new`、`quarantine_total`、`acl_failures`、`acl_warnings`、`session_file`、`out_dir`、`run_report`、`log_file` |
| 最近一次**严格核验通过**的采集成功（仅满足全部条件的 agent exit 0 才覆盖） | `state/last-success.json` | `schema=2`、`verification="strict"`、`timestamp`、`run_id`、`events_total`（>0）、`success`、`skipped`、`failed=0`、`results_count`、`agent_exit=0`、`report_run_id` |
| 最近一次失败（每次失败/异常覆盖） | `state/last-failure.json` | `schema=1`、`timestamp`、`run_id`、`status`、`exit_code`、`reason`（机器码，如 `agent_exit_1`、`agent_exit_0_but_failed_gt_0`、`report_missing`、`report_invalid_json`、`report_counts_do_not_add_up`、`report_rows_status_mismatch`、`report_zero_but_events_present`、`agent_exit_2_no_report`、`events_export_exit_<N>`、`preflight`、`wrapper_exception`）、`agent_exit`、`events_total`、`failed`、`log_file`；**不清除** last-success |
| 最近一次零事件观察（**不是成功**） | `state/last-no-events.json` | `schema=1`、`timestamp`、`run_id`、`reason`（`events_empty` 或 `agent_zero_events`）、`events_total=0`、`exit_code=0` |
| agent 原始报告（每次 agent 运行刷新顶层；历史在 `runs/<run_id>/run-report.json`） | `evidence-run/run-report.json`（或 `-OutDir`） | `run_id`、`events_total`、`success`、`failed`、`skipped`、`retries`、`results[]`（`status` = `success` / `failed` / `failed_no_clip` / `skipped`，含 `error`）、`note`（新 agent） |
| wrapper 的 state/status 取值 | — | `success`、`empty`、`no_events`、`failed`、`report_inconsistent`、`agent_fatal`、`export_failed`、`preflight_failed`、`preflight_ok`、`report_error`、`wrapper_error`、`running`（`no_new_events` 已退役） |
| wrapper 退出码 | — | `0` 严格成功（`success`）或正常零事件（`empty`/`no_events`）；`1` 证据失败（agent exit 1，或 exit 0 但 failed>0）；`2` 预检失败/锁冲突/agent 致命退出 2；`3` events-export 失败或 events.json 不可解析；`4` 报告缺失/非法/不自洽（`report_error`/`report_inconsistent`）或包装器异常 |
| agent 自身退出码 | — | `0` 全部 success/skipped（或空事件，events_total=0）；`1` 至少一个 failed（含 `failed_no_clip`）；`2` 参数/二进制/事件/索引/报告/锁等致命错误（此时通常**没有** run-report.json） |

要点：
- **"退出 0" ≠ "有证据"**：`empty`（窗口内无事件，未调用 agent、未拨号）和 `no_events`（仅 `-RunAgentOnEmptyEvents`，agent 报 events_total=0）也是退出 0，但**不写** last-success，只写 `last-no-events.json`。`success` 也可能是 `success=0, skipped=N`（既有证据复验通过，无新抓取）。告警要看 `status`、`failed`、`quarantine_new`，不要只看退出码。
- **成功时间戳只来自严格有效记录**：`emit-metrics.ps1` 仅在 `last-success.json` 有 `verification=strict` 且 `events_total>0`、`failed==0`、`success+skipped==events_total` 时取值；旧版（无 verification）或损坏文件会被判无效（`mijia_evidence_last_success_file_valid 0`、时间戳 0），**不会**被计为成功。升级后建议删除旧 `state/last-success.json`（保留也不会误报，只是要到下次严格成功才刷新）。
- **失败不会清除/回退上次成功**：失败运行写 `last-failure.json`；`last_capture_success_timestamp_seconds` 仍指向上次真实成功，告警用 `last_failure_timestamp_seconds`/`last_failure_info` 与 `last_run_status_info` 判读。
- **"无事件" ≠ "摄像头健康"**：事件天然约 1–2 个月一次，不能靠空窗给设备健康背书；设备可用性只能靠人工布置异动的金丝雀验证（见 §5）。
- 告警状态持久性：`last-run.json` 每次运行覆盖（锁冲突的第二个实例不写）。一次失败若下一次运行为空窗，`last-run.json` 的 `exit_code`/`failed` 会被 0 覆盖，但 `last-failure.json` 仍保留最近失败、`last-success.json` 仍保留上次成功；需要"未解决失败必须人工确认"时，应把失败事件落到外部工单/告警去重系统，或在告警规则里结合 `last_failure_timestamp_seconds > last_capture_success_timestamp_seconds` 判读（仍非人工确认）。

## 2. 失败分级（建议）

| 级别 | 触发条件（示例） | 含义 | 建议动作 |
|---|---|---|---|
| **P1 紧急** | `status=failed` 且 `failed>0`（尤其窗口内确有事件时）；新 `quarantine_new>0` 且最终失败；`agent_exit=2`；`status=report_inconsistent` / `report_error`（退出 0/1 但报告缺失/非法/不自洽，证据无法核验）；疑似发生事件但 `events-export` 因会话失效失败 | 事件对应的片段没有拿到合格证据、证据无法核验，或链路在关键步骤中断 | 立即人工介入：查 `run-report.json`（及 `runs/<run_id>/run-report.json`）的 `results[].error` 与 `quarantine/`；保留 quarantine；检查会话/网络/摄像头占用；必要时按 README 人工兜底重跑或手工 `sdprobe` 抓取 |
| **P2 警告** | `status=export_failed`（无已知事件时）；`status=preflight_failed`（定时任务环境被改动/二进制缺失）；`status=agent_fatal`；调度器 > 1 个周期未运行（心跳过期）；`retries` 明显上升；事件已出现但 `failed_no_clip`；`acl_failures>0` 或 `ACL_WARN`/`ACL_RESIDUAL_ACE`（证据/状态可能仍继承宽松 ACL）；`last_failure_timestamp_seconds > last_capture_success_timestamp_seconds`（最近一次失败晚于最近成功，尚未看到更新的成功） | 自动链路不可用或质量退化，可能漏证或权限未收紧 | 当天处理：查 `logs/` 中 `events-export-*.err.log` / `evidence-agent-*.err.log`；必要时 QR 重新登录、恢复二进制/路径、按 README §5.2/§6.4 处理 ACL/陈旧锁 |
| **P3 信息** | `status=empty`；`status=no_events`；`skipped>0`（复验通过）；`quarantine` 只有旧的、已归因数次重试成功的文件或 `_old-*` 历史归档 | 正常空窗 / 零事件 / 既有证据复验通过（仍需外部心跳证明调度器活着） | 无需操作；定期抽查日志与磁盘 |

补充判读：
- `failed_no_clip`：SD 索引里没有覆盖事件时间的可用片段（索引为空、片段被过滤或事件超出片段范围）。不是网络错误，重试同一次通常无效 → 检查 SD 索引、事件与摄像头时间是否一致，必要时缩小/调整 `-hours` 重新导出或人工核对。
- `quarantine_new=0` 但 `failed>0`：可能失败发生在拨号前（如参数/事件缺字段）或 `sdprobe` 没产出文件；看 `results[].error` 与 agent stderr 日志。
- `quarantine_total` 是**稳定输出目录**下的累计值（默认 `evidence-run` 复用）；旧文件会保留，所以"有文件"要用 `quarantine_new` 判增量，不要因为存在历史 quarantine 永远告警。

## 3. Prometheus textfile 接入（Windows 本机已验证格式）

`emit-metrics.ps1` 读取 `state/last-run.json`、`last-success.json`（严格校验）、`last-failure.json`、`last-no-events.json`，原子写出 `mijia_evidence.prom`（UTF-8 无 BOM）：

```powershell
# 需要先至少成功执行过一次 run-once.ps1（或人工放入同结构 state 文件）
powershell -NoProfile -ExecutionPolicy Bypass -File D:\AiProject\MijiaSentryVault\probe\cs2\deploy\emit-metrics.ps1
# 自定义目录（例如交给 node_exporter textfile collector 的目录）：
powershell -NoProfile -ExecutionPolicy Bypass -File D:\AiProject\MijiaSentryVault\probe\cs2\deploy\emit-metrics.ps1 -StateDir D:\...\state -TextfileDir D:\...\textfile
```

输出指标（gauge；仅当对应状态存在时才输出该指标）：

| 指标 | 含义 |
|---|---|
| `mijia_evidence_state_present` | 1=last-run.json 存在且可解析；0=缺失（尚未运行/被删） |
| `mijia_evidence_last_run_timestamp_seconds` | 最近一次 run-once 运行的时间戳（任意状态；锁冲突实例不写） |
| `mijia_evidence_last_capture_success_timestamp_seconds` | 最近一次**严格核验通过**的采集成功时间（仅来自有效 last-success.json：`verification=strict`、`events_total>0`、`failed=0`、`success+skipped==events_total`）；从未成功、旧版/损坏记录或空事件均为 0 |
| `mijia_evidence_last_success_file_valid` | 1=last-success.json 存在且通过严格校验；0=缺失/旧版无 verification/计数不自洽/损坏（此时成功时间戳不计） |
| `mijia_evidence_last_no_events_timestamp_seconds` | 最近一次零事件观察时间（last-no-events.json：`events.json` 为空或 agent 报 events_total=0）。**不是成功**；无则 0 |
| `mijia_evidence_last_failure_timestamp_seconds` | 最近一次记录到失败的时间（last-failure.json）；不清除上次成功；无则 0 |
| `mijia_evidence_last_failure_info{status="...",reason="..."}` | 最近一次失败的 one-hot 描述（来自 last-failure.json 的 status/reason 机器码；仅存在时输出） |
| `mijia_evidence_last_run_status_info{status="..."}` | 最近一次状态 one-hot（取值见 §1） |
| `mijia_evidence_last_run_exit_code` | 包装器退出码（定义见 §1） |
| `mijia_evidence_last_agent_exit_code` | 最近一次 agent 退出码（仅当该次真正运行了 agent） |
| `mijia_evidence_last_run_events_observed` / `..._events_pending` | 窗口内事件数 / 未在 captured 缓存中的事件数（**仅信息性**；captured 不再决定跳过/成功，agent 每次都会复验） |
| `mijia_evidence_last_run_quarantine_new` / `..._quarantine_total` | 本次新增 quarantine 文件数 / 目录顶层累计数 |
| `mijia_evidence_last_run_acl_failures` | 最近一次运行 Windows ACL 收紧失败的路径数（非致命但需处理；见 README §5.2） |
| `mijia_evidence_last_run_report_consistent` | 1=最近一次 run-report 通过严格一致性检查（行与汇总一致、failed=0、events_total>0）；否则 0（仅 last-run.json 有该字段时输出） |
| `mijia_evidence_report_events_total` / `_success` / `_failed` / `_skipped` / `_retries` | 最近一次 run-report 的汇总（仅当本次报告具备必要字段时输出；`report_inconsistent`/`agent_fatal` 等可能缺省——所以告警必须同时看 `exit_code`/`status`/`report_consistent`） |

采集方式（任选其一，未在真实环境验证）：
- 把 `-TextfileDir` 指到 node_exporter 的 `--collector.textfile.directory`（Windows 用 windows_exporter 的 textfile collector，或由 agent 推送）。
- 定时刷新：例如每 5–15 分钟跑一次 `emit-metrics.ps1`；或紧随 `run-once.ps1` 之后执行。若做"心跳"告警，刷新任务本身也应被外部监控（否则 textfile 变陈旧无人知）。

## 4. PromQL 告警规则骨架（未实测）

```yaml
groups:
  - name: mijia-evidence
    rules:
      # 调度器/包装器心跳过期：每日一次的节奏，给 30h 宽限（含 72h 窗口与延迟抖动另算）
      - alert: MijiaEvidenceHeartbeatStale
        expr: |
          mijia_evidence_state_present == 0
          or (time() - mijia_evidence_last_run_timestamp_seconds) > 30 * 3600
        for: 10m
        labels: { severity: warning }
        annotations:
          summary: "mijia evidence run-once 超过 30h 没有运行记录"
      # 任意非成功/非正常零事件状态
      - alert: MijiaEvidenceRunAbnormal
        expr: mijia_evidence_last_run_status_info{status!~"success|empty|no_events"} == 1
        for: 5m
        labels: { severity: critical }
        annotations:
          summary: "evidence 运行异常，status={{ $labels.status }}，exit_code 见 last-run.json / logs"
      # 事件级失败（含 failed_no_clip）
      - alert: MijiaEvidenceEventsFailed
        expr: mijia_evidence_report_failed > 0
        for: 5m
        labels: { severity: critical }
        annotations:
          summary: "run-report failed={{ $value }}，检查 results[].error 与 quarantine/"
      # 报告不可核验（退出 0/1 但缺失/非法/不自洽）
      - alert: MijiaEvidenceReportNotVerifiable
        expr: mijia_evidence_last_run_status_info{status=~"report_error|report_inconsistent"} == 1
        for: 5m
        labels: { severity: critical }
        annotations:
          summary: "run-report 无法核验（{{ $labels.status }}），last-success 未被更新，见 logs/evidence-agent-*.err.log"
      # 最近一次失败晚于最近成功（结合 last-failure.json）
      - alert: MijiaEvidenceFailureSinceLastSuccess
        expr: mijia_evidence_last_failure_timestamp_seconds > mijia_evidence_last_capture_success_timestamp_seconds and mijia_evidence_last_failure_timestamp_seconds > 0
        for: 10m
        labels: { severity: warning }
        annotations:
          summary: "最近一次失败晚于最近一次严格成功（reason 见 last-failure.json / last_failure_info）"
      # Windows ACL 收紧失败
      - alert: MijiaEvidenceAclHardeningFailed
        expr: mijia_evidence_last_run_acl_failures > 0
        for: 5m
        labels: { severity: warning }
        annotations:
          summary: "{{ $value }} 个路径 ACL 未收紧，证据/状态可能仍继承宽松权限，按 README §5.2 处理"
      # 本次运行新增 quarantine（校验失败后重试仍失败，或曾失败后成功也应人工看一眼）
      - alert: MijiaEvidenceNewQuarantine
        expr: mijia_evidence_last_run_quarantine_new > 0
        for: 5m
        labels: { severity: warning }
        annotations:
          summary: "本次新增 {{ $value }} 个 quarantine 文件，保留勿删，按 README 判读"
```

注意：`MijiaEvidenceRunAbnormal` / `MijiaEvidenceEventsFailed` 依赖 `last-run.json` 保持最近一次状态；下一次正常空窗会使其恢复（但 `last-failure.json` 仍保留最近失败、`last-success.json` 仍保留上次成功）。若需要"失败未确认不得自动恢复"，请把失败事件转发到外部告警/工单系统，或按 §1 的说明扩展包装器（未实现）。`mijia_evidence_report_failed` 在报告缺失/字段不全时不存在（序列缺席），不要仅靠它判失败；`MijiaEvidenceRunAbnormal`/`MijiaEvidenceReportNotVerifiable` 覆盖这些状态。

## 5. 每日金丝雀与外部心跳

三层要分开看，任何一层都不能替代另一层：

1. **调度心跳（证明"任务跑了"）**：`mijia_evidence_last_run_timestamp_seconds` 不过期；或外部 Dead-man's-switch（Healthchecks.io / Uptime Kuma push / 自建心跳端点）。`run-once.ps1` 目前**不发送**外部心跳（避免引入网络依赖与凭据）。包装器/计划任务可在成功后追加一条受控心跳命令，骨架（**未实现**；URL/令牌只从环境变量或受保护文件读取，勿写入仓库）：
   ```powershell
   # 仅示意；HEARTBEAT_URL 之类的秘密放系统凭据/受保护环境变量，不写进脚本/仓库
   if ($LASTEXITCODE -eq 0 -and $env:MIJIA_HEARTBEAT_URL) {
       curl.exe -fsS -m 10 --retry 2 $env:MIJIA_HEARTBEAT_URL | Out-Null
   }
   ```
   心跳成功只代表"调度器与包装器跑到结束"，不代表摄像头/云端链路可用（空窗也是成功心跳）。
2. **云端事件通道（证明 eventlist 可用）**：`events-export` 退出 0。空窗时这是唯一自动信号；出现 `failed>0`、`agent_exit=2` 或会话失效要立即人工处理。
3. **端到端金丝雀（证明摄像头 P2P+SD 抓取+校验可用）**：真实事件约 1–2 个月一次，**不能**等自然事件。建议在变更后、以及固定周期（如每月一次）人工布置异动（按 g1 记录的方法：间隔 > 2 分钟做 2–3 次），然后运行 `run-once.ps1` 并核对：`events.json` 出现新事件 → `run-report.json` 该事件 `status=success` → `manifests/` 有对应清单且 sha256 与 `clips/` 文件一致 → `clip-validate -file <clip>` 退出 0。也可把该流程作为人工检查清单记录时间与结果。当前**没有**自动金丝雀脚本。

### systemd 部署时的采集
- **注意：Linux 模板仅为未验证脚手架，Linux 尚不支持生产**（详见 README §9：Linux 二进制未构建、ffmpeg/ffprobe 传入方式缺失、ACL/权限、锁与单会话、日志/告警均未实测）。
- 若直接用 `evidence-agent.service/.timer`（没有 run-once 包装器），**不会**生成 `state/last-run.json`/`last-success.json`/`last-failure.json`/`last-no-events.json`，`emit-metrics.ps1` 不适用。最低限度：
  - `systemctl is-failed evidence-agent.service` / `systemctl list-timers evidence-agent.timer`；
  - `journalctl -u evidence-agent --since -1d`（重点看 `evidence-agent: events_total=... failed=...` 与 `evidence-export:` 报错）；
  - 采集 `run-report.json`（`EVIDENCE_OUT` 下）的 `events_total/success/failed/skipped/retries`；
  - 外部心跳最可靠：给 unit 配 `OnFailure=` 通知单元，或用独立心跳监控 `last-run` 风格的状态文件。
- 新 agent 空事件不再取 SD 索引/不拨号（以最终 Linux 构建为准，未验证）；但它仍会写 `runs/<run_id>/run-report.json` 与顶层 `run-report.json`，并持有 `<out>/.evidence-agent.lock`（陈旧锁需人工清理，见 README §6.4）。
- 若在 Linux 上写 shell 包装器并让它输出与 `state/last-run.json` 相同的 JSON 结构（以及严格的 `last-success/last-failure/last-no-events`），可复用指标名。下面给出 bash+jq 骨架，**未实测**（本机无 Linux 目标环境），且**只读 last-run.json / last-success.json**、**不校验 last-success 的 `verification=strict`**（与 Windows `emit-metrics.ps1` 的严格语义不等价，生产化前必须补齐校验）：

```bash
#!/usr/bin/env bash
# emit-metrics.sh (SKELETON, untested). Reads last-run.json / last-success.json
# with the SAME schema as run-once.ps1 and writes a Prometheus textfile.
set -euo pipefail
STATE_DIR="${STATE_DIR:-/var/lib/mijia-evidence/state}"
OUT="${OUT:-/var/lib/node_exporter/textfile_collector/mijia_evidence.prom}"
LR="$STATE_DIR/last-run.json"; LS="$STATE_DIR/last-success.json"
to_epoch() { [ -n "${1:-}" ] && date -d "$1" +%s 2>/dev/null || echo 0; }
tmp="$(mktemp "${OUT}.XXXXXX")"; trap 'rm -f "$tmp"' EXIT
{
  echo '# TYPE mijia_evidence_state_present gauge'
  if [ -f "$LR" ] && command -v jq >/dev/null 2>&1; then
    echo 'mijia_evidence_state_present 1'
    echo '# TYPE mijia_evidence_last_run_timestamp_seconds gauge'
    echo "mijia_evidence_last_run_timestamp_seconds $(to_epoch "$(jq -r '.timestamp // ""' "$LR")")"
    echo '# TYPE mijia_evidence_last_capture_success_timestamp_seconds gauge'
    ls_ts=0; [ -f "$LS" ] && ls_ts="$(to_epoch "$(jq -r '.timestamp // ""' "$LS")")"
    echo "mijia_evidence_last_capture_success_timestamp_seconds $ls_ts"
    st="$(jq -r '.status // "unknown"' "$LR" | tr -c 'a-zA-Z0-9_' '_')"
    echo '# TYPE mijia_evidence_last_run_status_info gauge'
    echo "mijia_evidence_last_run_status_info{status=\"$st\"} 1"
    echo '# TYPE mijia_evidence_last_run_exit_code gauge'
    echo "mijia_evidence_last_run_exit_code $(jq -r '.exit_code // 0' "$LR")"
    echo '# TYPE mijia_evidence_last_run_events_observed gauge'
    echo "mijia_evidence_last_run_events_observed $(jq -r '.events_count // 0' "$LR")"
    echo '# TYPE mijia_evidence_last_run_events_pending gauge'
    echo "mijia_evidence_last_run_events_pending $(jq -r '.pending_count // 0' "$LR")"
    echo '# TYPE mijia_evidence_last_run_quarantine_new gauge'
    echo "mijia_evidence_last_run_quarantine_new $(jq -r '.quarantine_new // 0' "$LR")"
    echo '# TYPE mijia_evidence_last_run_quarantine_total gauge'
    echo "mijia_evidence_last_run_quarantine_total $(jq -r '.quarantine_total // 0' "$LR")"
    if jq -e '.agent_exit != null' "$LR" >/dev/null; then
      echo '# TYPE mijia_evidence_last_agent_exit_code gauge'
      echo "mijia_evidence_last_agent_exit_code $(jq -r '.agent_exit' "$LR")"
    fi
    if jq -e '.report != null' "$LR" >/dev/null; then
      for k in events_total success failed skipped retries; do
        echo "# TYPE mijia_evidence_report_${k} gauge"
        echo "mijia_evidence_report_${k} $(jq -r ".report.${k} // 0" "$LR")"
      done
    fi
  else
    echo 'mijia_evidence_state_present 0'
    echo 'mijia_evidence_last_run_timestamp_seconds 0'
    echo 'mijia_evidence_last_capture_success_timestamp_seconds 0'
  fi
} > "$tmp"
chmod 0644 "$tmp"; mv -f "$tmp" "$OUT"; trap - EXIT
```

## 6. 人工兜底与升级

- 收到 P1/P2 后先**停止定时任务**避免重复拨号（见 README 回滚），保留 `evidence-run/`、`quarantine/`、`logs/`（勿删）。
- 查看 `logs/run-<run_id>.log` 的 `RUN_REPORT` / `RESULT` 行，或直接读 `evidence-run/run-report.json` 的 `results[]`（`error` 字段给出尝试次数、超时、校验原因）。
- run-report 中的错误文本会包含校验器的 `reasons`（如解码错误数、时长不足、sha 不一致）；quarantine 文件即失败尝试原件，保留供分析。
- 重新登录会话（QR）是**人工**流程（按 `probe/g1` 既有方式，本交付不自动化，也没有自动刷新）；不要把任何 token 写进脚本、环境文件或工单。
- 手动重跑与预算见 README "重试 / 预算 / 人工兜底"。没有自动补抓历史缺失事件的机制，也没有 SLA。

## 7. 已验证 / 未验证

- **已验证（本机，mock 自测）**：`emit-metrics.ps1` 在 success / failure-after-success / failed>0-exit0 / empty / no_events / legacy last-success / malformed last-success / 缺失 state 输入下均退出 0、输出通过 Prometheus 文本格式校验（HELP/TYPE/样本/标签/有限数值）；空事件与旧版/损坏 last-success 不计成功（时间戳 0、valid 0）；失败运行不推进成功时间并记录 `last_failure_info{status,reason}`；成功运行时间戳为真实 epoch。`run-once.ps1`/`emit-metrics.ps1`/`selftest.ps1` AST 0 错误、ASCII；`selftest.ps1` 188/188 断言通过。
- **未验证**：真实 Prometheus/node_exporter 抓取与告警规则求值；alertmanager 路由；真实 Linux systemd 定时触发与日志；外部心跳脚本；bash+jq 骨架；`OnFailure=` 通知；真实 Windows 计划任务；真实状态下的指标（仅 mock 状态 + 真实 `-PreflightOnly` 产生的 last-run）。
