# 事故记录：自测缺陷导致的一次真实流水线运行（2026-12-29）

> **公开整理说明（2026-12-30）**：本文中的设备标识、事件/片段 ID 与精确时间已替换为合成或脱敏值；SHA-256、大小、时长等不可逆技术元数据保留。事故归档中的真实录像、manifest、索引、日志与 run-report 不在公开仓库内（仅保留本报告）。

- 归档目录：`probe/cs2/incidents/20261229-selftest-accidental-run/`
- 记档：devops-engineer（归档、文档与脚本修订）｜ 2026-12-29 约 22:15（Asia/Shanghai，Windows 本机）
- 归属树：tree-dc2f21376d3f8c92
- run_id：`20261229-213529938`
- 性质：**测试误触（自测脚本缺陷）导致的真实运行；不是正式验收，不采信为正式证据，仅留存。**
- 归档动作本身未做任何真机/云端调用；仅本机文件移动/复制/哈希校验与脚本/文档修改。

## 1. 经过与时间线

| 时间（+08:00） | 事件 |
|---|---|
| 21:35:30 | 加固自测第一轮在**真实仓库根**误启动 `run-once.ps1`（run_id=`20261229-213529938`）；`run-root=D:\AiProject\MijiaSentryVault` |
| 21:35:30–21:35:31 | `events-export.exe` 真实查询云端 eventlist，exit 0，7 个事件；`probe\cs2\events.json` 被同内容重写（1,518 bytes；快照 `events-20261229-213529938.json`） |
| 21:35:31–21:40:04 | `evidence-agent.exe` 真实拨号抓取：`events_total=7 success=3 failed=4 skipped=0 retries=8`，`quarantine_new=0` |
| 21:40:05 | `agent_exit=1`；包装器 `EVIDENCE_FAILED`、`status=failed exit=1`；写 `last-failure.json`（reason=`agent_exit_1`）与 `captured-events.json`（3 个 captured）；归档 `run-report.json` 快照 |
| 21:40:06 | ACL 收紧 `ACL_PASS dirs_ok=10 files_ok=19 failures=0 warnings=0` |
| 21:40:45 起 | 后续预检运行覆盖了 `state\last-run.json`（事故时的 last-run 不再单独留存，状态以 run 日志与 `last-failure.json` 为准） |
| 22:04–22:05 | devops-engineer 归档：`deploy\evidence-run` 整体移入本目录 `evidence-run\`；复制对应日志/快照/状态到本目录；空目录 `deploy\evidence-run` 删除；`deploy\state\captured-events.json` 移入本目录 `state\` |

**触发根因**：`run-once.ps1` 顶部 `$script:Root = ''` 在脚本作用域误清了 `-Root` 参数（脚本作用域 `$script:Root` 与 `$Root` 是同一变量），使 mock 自测首个用例在真实仓库根执行了一次真实流水线。该问题已在当轮修复（删除该赋值、selftest 显式钉住全部路径并加 guard）。

**当次版本**：当次为"旧 `evidence-agent` + 新 `sdprobe`"组合；`evidence-agent` 为旧构建（`deploy/README.md` 当时记为 21:06 构建），早于 21:45 的严格 `clip-validate`（`-mdat-tail-slack` 默认 0）和 21:57 的云重试版构建。事故当次所用二进制本身未单独留档，版本信息来自当轮 run 记录与交付说明，未复测。

## 2. 产物实测结论

`run-report.json`：`started_at=2026-12-29T13:35:31Z`、`finished_at=2026-12-29T13:40:04Z`、`events_total=7 success=3 failed=4 skipped=0 retries=8`；agent exit 1。

### 2.1 成功的 3 件（8 个归档文件中含 3 clip + 3 manifest + index + run-report）

| event_id | type | 片段文件（`evidence-run/clips/`） | size（bytes） | sha256 | 当前严格 clip-validate 实测 | manifest 内 validation |
|---|---|---|---|---:|---|---|---|
| 600000000000000005 | PeopleMotion | `1000000001_20261228T023841Z_PeopleMotion_786fd8404fdfd3da.mp4` | 8,082,047 | `786fd8404fdfd3dac6f814acabbdb62bb7f10706abb4df4c0787971b2adc8a8d` | **通过**（exit 0 / valid=true） | valid=true, box_ok=true, decode_errors=0, dts_warnings=136, frames=983, duration_sec=59.749267 |
| 600000000000000006 | PeopleMotion | `1000000001_20261228T024221Z_PeopleMotion_b8797ab1073676ed.mp4` | 3,747,025 | `b8797ab1073676ed8623d3ddb23dedf6ef00a4f155cf2fddb58382b076c27f39` | **通过**（exit 0 / valid=true） | valid=true, box_ok=true, decode_errors=0, dts_warnings=25, frames=959, duration_sec=62.88 |
| 600000000000000007 | ObjectMotion | `1000000001_20261229T015613Z_ObjectMotion_baa989d662bbb2b0.mp4` | 1,100,799 | `baa989d662bbb2b01a3147951225b14ef0fb6968860070187e4b4c321398c243` | **通过**（exit 0 / valid=true） | valid=true, box_ok=true, decode_errors=0, dts_warnings=0, frames=820, duration_sec=60.860367 |

- **实测结论**：security-auditor 已用**当前严格版** `clip-validate`（默认 `-mdat-tail-slack 0`）实测这 3 件**全部通过**（exit 0、valid=true）；三件均为完整件，不存在旧探针 6 段那种"末尾 mdat 多出 4 字节"的问题。
- devops-engineer 归档前后逐文件复核：3 个 clip 的 sha256 与 size 均与各自 manifest 的 `sha256`/`size` 一致；整套 `evidence-run`（8 个文件）移动前后 sha256+size 对比 **diff=0**，未改动任何文件内容。
- 这 3 件是真实摄像头片段，但**不是正式验收证据**（见 §3）。

### 2.2 失败的 4 个事件

| event_id | type | event_unix | clip_start | attempts | error |
|---|---|---:|---:|---:|---|
| 600000000000000001 | PeopleMotion | 1798423214 | 1798423200 | 3 | all 3 attempt(s) failed: attempt 1/2/3: sdprobe fetch exited with code 1 |
| 600000000000000002 | PeopleMotion | 1798423422 | 1798423383 | 3 | 同上 |
| 600000000000000003 | PeopleMotion | 1798424845 | 1798424831 | 3 | 同上 |
| 600000000000000004 | PeopleMotion | 1798425042 | 1798425013 | 3 | 同上 |

- **失败原因（事后证实）**：小米云当时处于 TLS 超时时段（`net/http: TLS handshake timeout` / 请求上下文超时类短时故障），`sdprobe fetch` 连续 3 次 exit 1；`sdprobe index` 本身成功、3 个事件成功抓到并校验通过，也说明不是会话/配置/校验器问题。
- 这 4 个事件**没有产生任何 clip、manifest 或 quarantine 文件**（`quarantine_new=0`），不是"片段损坏"、不是"4 字节截断"、也不是被校验器拒绝。上轮文档"3 段可能因 4 字节尾部差异不合格"的推测**已被实测否定，不再保留**。
- 短时云故障随后自愈；另一实现方已为 `sdprobe`/`evidence-agent` 增加云重试（见 §5 与 `deploy/README.md` §7.1），但本手册作者未真机验证。

## 3. 性质与采信

- **测试误触，非正式验收；不采信为正式证据，仅留存。**
- 正式证据以正式输出目录 `probe/cs2/evidence-run/`（`evidence-agent -out` 与 `run-once.ps1` 的默认值）为准；本目录任何内容都不得拷回正式目录充当验收证据。
- 本目录 `evidence-run/` 内的 `run-report.json` 与 manifests 中 `final_file`/`file`/`manifest` 字段仍是**移动前的绝对路径**（`...\probe\cs2\deploy\evidence-run\...`）。为满足"保留原样、不改内容"，归档时未改写这些 JSON 字段；实际文件现位于本目录 `evidence-run/` 下，完整性以 sha256/size 与文件内容为准。
- 该次运行未修改业务代码、`probe/cs2/clips`、`probe/cs2/repair-run`、`probe/cs2/evidence-run`、`session.json`；`probe/cs2/events.json` 被同内容重写（mtime 变化），不在本次归档动作范围内。

## 4. 归档清单与"未删除"说明

```text
probe/cs2/incidents/20261229-selftest-accidental-run/
├─ INCIDENT.md                        本文件
├─ evidence-run/                      原 deploy/evidence-run 全部内容原样移动（未改内容）
│  ├─ clips/                         3 个 clip（8,082,047 / 3,747,025 / 1,100,799 bytes）
│  ├─ manifests/                     3 个 manifest（600000000000000005_1798425466.json 等）
│  ├─ index/sd-index-ch0.json        81,284 bytes
│  ├─ run-report.json                3,435 bytes
│  ├─ quarantine/                    空目录（原样保留结构）
│  ├─ reports/                       空目录（原样保留结构）
│  └─ staging/                       空目录（原样保留结构）
├─ logs/                             事故 run 对应日志的副本（原 deploy/logs 保留未删）
│  ├─ run-20261229-213529938.log
│  ├─ events-export-20261229-213529938.out.log / .err.log
│  ├─ evidence-agent-20261229-213529938.out.log / .err.log
│  └─ snapshots/events-20261229-213529938.json、run-report-20261229-213529938.json
└─ state/
   ├─ captured-events.json           从 deploy/state 归档移出（原位置已删除；见下）
   └─ last-failure.json              副本（原 deploy/state/last-failure.json 保留）
```

- `deploy/evidence-run`：内容移出后为空目录，已按授权删除该空目录；`deploy/evidence-run` 路径自此退役，`run-once.ps1` 拒绝再把 `-OutDir` 指向它。
- `deploy/state/captured-events.json`：内容是事故 run（run_id=20261229-213529938）的 3 个 captured，`out_dir` 指向已退役的 `deploy/evidence-run`；为避免被误读为当前正式采集状态，**移入本目录 `state/`**（即归档而非删除），原位置现无此文件；首次正式运行会按需重建。它是信息性缓存，不决定是否调用 agent。
- `deploy/state/last-failure.json` 仍保留在原处（内容即本次事故 run 的失败记录：status=failed、exit_code=1、reason=agent_exit_1、events_total=7、failed=4）。
- **未删除任何事故证据/日志/清单/报告**；唯一从原位置移出的是 `captured-events.json` 信息性状态缓存（副本/原件即本目录 `state/captured-events.json`）。`deploy/logs` 下事故 run 的 5 个日志与 2 个快照、`deploy/state/last-failure.json` 全部保留。
- 归档移动前后对 `evidence-run` 全部 8 个文件做了 sha256+size 逐项对比：**一致（diff=0）**。

## 5. 后续处置（防止复发）

1. **默认输出目录统一**：`run-once.ps1` 默认 `-OutDir` 由 `probe\cs2\deploy\evidence-run` 改为正式目录 `probe\cs2\evidence-run`（与直接运行 `evidence-agent` 一致）；`-LogDir`/`-StateDir` 默认仍为 `probe\cs2\deploy\logs`、`probe\cs2\deploy\state`。
2. **同类参数覆盖缺陷已一并修复**：`run-once.ps1` 初始化块中的 `$script:OutDir = ''`、`$script:LogDir = ''`、`$script:StateDir = ''` 在脚本作用域同样会覆盖同名参数，导致显式 `-OutDir/-LogDir/-StateDir` 覆盖被静默丢弃（与 `$script:Root` 同一类错误）。已移除这三行，并在 `selftest.ps1` 新增"显式覆盖生效"回归用例。
3. **OutDir 拒绝规则**：`-OutDir`（含 `..` 归一化后）等于退役的 `probe\cs2\deploy\evidence-run`，或位于 `probe\cs2\incidents` 之下时，`run-once.ps1` 在创建任何目录/日志/状态/锁与子进程之前以 exit 2 拒绝；事故归档目录永远不会被当作证据输出。
4. **云超时重试**：`sdprobe` 云阶段最多 3 次、退避 2s/4s、预算 120s；`evidence-agent` `sdprobe index` 最多 3 次（间隔 2s/4s）；每片段 `fetch` 两次尝试间退避 1s/2s/4s；`-max-retries` 总尝试次数不变。均为实现方单测/fake 验证，未真机验证。
5. **文档与自测同步**：`deploy/README.md` 更新默认目录、事故章节、manifest/新 clip 命名（以实际 `manifest.final_file` 为准）、events-export 满页硬失败、安全边界与 ACL 作用域/回滚；`selftest.ps1` 全部 mock 在 `%TEMP%` 临时根（默认参数用例运行临时根内脚本副本），并 guard 真实 `deploy`、正式 `probe/cs2/evidence-run`、`probe/cs2/incidents` 三棵树在自测前后不变（本轮实测 233 断言全过）。

## 6. 回滚步骤（仅本归档/本次脚本修订需要时）

> 归档与脚本改动均在 `probe/cs2/deploy/**` 与 `probe/cs2/incidents/**` 内；未使用 git（本仓库无 `.git`），回滚靠文件移动与文本还原。执行前先确认没有 `run-once.ps1`/`evidence-agent.exe` 在运行，并避免对正式 `probe/cs2/evidence-run` 做写操作。

1. **归档回滚（把事故产物放回原路径）**：
   ```powershell
   $inc = 'D:\AiProject\MijiaSentryVault\probe\cs2\incidents\20261229-selftest-accidental-run'
   $dep = 'D:\AiProject\MijiaSentryVault\probe\cs2\deploy'
   # 前置确认：deploy\evidence-run 必须不存在（否则不要执行 Move-Item）
   Move-Item -LiteralPath (Join-Path $inc 'evidence-run') -Destination (Join-Path $dep 'evidence-run')
   Copy-Item -LiteralPath (Join-Path $inc 'state\captured-events.json') -Destination (Join-Path $dep 'state\captured-events.json')
   # 可选还原：Copy-Item (Join-Path $inc 'state\last-failure.json') (Join-Path $dep 'state\last-failure.json') -Force
   ```
   （不要使用 `-Recurse -Force` 覆盖任何现有文件；回滚前确认 `deploy\evidence-run` 不存在；若已存在则先人工核对，不要直接移动/合并。）
2. **脚本回滚**：`run-once.ps1` 默认 `-OutDir` 改回 `Join-Path $deployDir 'evidence-run'`；删除新增的 OutDir 拒绝代码块；如需恢复被移除的 `$script:OutDir/$script:LogDir/$script:StateDir = ''` 三行（**不推荐**，会重新引入参数被静默覆盖的缺陷）；`selftest.ps1` 同步回退默认目录断言与新增用例。回滚后重跑 `selftest.ps1`（临时根）与 AST/ASCII 检查。
3. **回滚触发标准**：默认目录指向正式 `probe/cs2/evidence-run` 造成非预期写入/ACL 收紧影响 lead 正式验收；或拒绝规则阻止了经确认的合法输出目录。
   **推荐替代**：不整体回滚，而是用 `run-once.ps1 -OutDir <其它非归档目录>` 或 `-SkipAclHardening` 规避（显式覆盖此前被静默丢弃，本轮已修复）。
