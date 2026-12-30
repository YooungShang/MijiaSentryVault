# CS2 证据采集最小闭环实测（evidence-run）

> **公开整理说明（2026-12-30）**：本文中的设备标识、事件/片段 ID 与精确时间已替换为合成或脱敏值；SHA-256、大小、时长等不可逆技术元数据保留。真实录像、manifest、索引、日志与 run-report 不在公开仓库内（本目录仅保留脱敏报告）。

> 日期：2026-12-29 晚（Asia/Shanghai）｜ 整理：tech-writer｜ 归属树：tree-dc2f21376d3f8c92
> 数据来源：本目录 `run-report.json`、`runs/*/run-report.json`、`manifests/*.json` 与 `clips/` 实物；本文件只记录已实测结果，**不构成生产或取证级承诺**。

## 1. 结论

- 最小闭环 `events-export` → `evidence-agent` → `sdprobe`（经 CS2 云中继从摄像头 SD 卡抓取）→ `clip-validate`（严格校验）已在 `probe/` 工具层跑通：7 个事件 7/7 成功，重跑 7 条全部复验通过（`skipped`），7 段原件在严格校验口径下 0 解码错误。
- **首次正式运行**：`evidence-agent.exe -events .\probe\cs2\events.json -out .\probe\cs2\evidence-run` → exit 0，约 172.6 s，`run_id=20261229T141338Z-94537c26`，`events_total=7 success=7 failed=0 skipped=0 retries=0`，7 段均 `attempts=1`。
- **同一命令重跑**：exit 0，约 75 s，`run_id=20261229T141752Z-fcdda1b1`，`events_total=7 success=0 failed=0 skipped=7 retries=0`，7 段均 `attempts=0`；7 个最终文件 SHA-256 未变（`skipped` 表示既有 `manifest + clip` 复验通过，不是未处理）。
- **严格校验**：lead 逐件运行 `probe\bin\clip-validate.exe -file <file>`（`-mdat-tail-slack` 默认 0），7/7 exit 0、`valid=true`、`box_ok=true`、`decode_errors=0`、HEVC 2880×1620；tech-writer 2026-12-29 晚按 manifest 再次逐件核对 SHA-256、字节数并复跑 `clip-validate`，结果一致（7/7 exit 0，manifest 的 `sha256`/`size` 与实文件相符）。
- **定位**：研究原型的最小闭环（单设备、单通道、单会话）；**非生产、非取证级**，边界见 §8。

## 2. 设备与范围

| 项 | 值 |
|---|---|
| 设备 model | `xiaomi.camera.093ac1` |
| DID | `1000000001` |
| region | `cn` |
| vendor | 4（CS2，经 `miss_get_vendor` 取签） |
| 事件来源 | `events-export` 导出 `probe/cs2/events.json`（`window_hours=72`，文件记录 `fetched_at=2026-12-29T21:35:30+08:00`） |
| 事件数 | 7 条：6 条 `PeopleMotion`（2026-12-28 10:00:14…10:42:21 +08）+ 1 条 `ObjectMotion`（2026-12-29 09:56:13 +08，unix 1798509373） |
| 抓取通道 | SD 通道 0（索引快照 `index/sd-index-ch0.json`） |

## 3. 正式运行记录

运行命令（工作目录 `D:\AiProject\MijiaSentryVault`）：

```powershell
.\probe\bin\evidence-agent.exe -events .\probe\cs2\events.json -out .\probe\cs2\evidence-run
```

| 次序 | run_id | 报告起止（UTC） | 对应 +08 | exit | events_total | success | failed | skipped | retries | 每段 attempts |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|---|
| 首次（正式） | `20261229T141338Z-94537c26` | 14:13:38Z–14:16:30Z | 22:13:38–22:16:30 | 0 | 7 | 7 | 0 | 0 | 0 | 1 |
| 重跑 | `20261229T141752Z-fcdda1b1` | 14:17:52Z–14:19:07Z | 22:17:52–22:19:07 | 0 | 7 | 0 | 0 | 7 | 0 | 0 |

- 首次运行耗时约 172.6 s（lead 计时；报告起止秒级为 172 s），重跑约 75 s。
- 顶层 `run-report.json` 是**最近一次**（重跑）的报告，内容与 `runs/20261229T141752Z-fcdda1b1/run-report.json` 相同；成功报告归档在 `runs/20261229T141338Z-94537c26/run-report.json`。
- 重跑时 7 条均为 `skipped`、`error` 为空，7 个最终文件原样保留（未重新写入、SHA-256 未变）。

## 4. 7 段结果

全部为 `clips/` 下的最终文件，`video` 均为 HEVC 2880×1620；7 段 `valid=true`、`box_ok=true`、`decode_errors=0`；`duration_sec`、`frames` 为 `clip-validate` 对实文件的解码统计。

| # | event_id | 类型 | 事件时间（+08） | clip_start（unix / +08） | 文件（`clips/` 下） | 字节 | SHA-256 | 时长 (s) | 帧 | 解码错误 | DTS 告警 |
|---:|---|---|---|---|---|---:|---|---:|---:|---:|---:|
| 1 | 600000000000000001 | PeopleMotion | 2026-12-28T10:00:14+08:00 | 1798423200 / 10:00:00 | `1000000001_20261228T020014Z_PeopleMotion_600000000000000001-2ea641eccd91_b94d13b19b60d43a.mp4` | 5,176,511 | `b94d13b19b60d43a0b68b71e3cc3f6bde55c6aadb30c20b2fb2a4ea4162fd3d7` | 60.926322 | 881 | 0 | 0 |
| 2 | 600000000000000002 | PeopleMotion | 2026-12-28T10:03:42+08:00 | 1798423383 / 10:03:03 | `1000000001_20261228T020342Z_PeopleMotion_600000000000000002-a8613b3841fd_09953c1d23b4c20d.mp4` | 5,316,178 | `09953c1d23b4c20d5ac3922d02f665770e7bad55b55acb6bac0830ffd3222cb4` | 59.5266 | 756 | 0 | 0 |
| 3 | 600000000000000003 | PeopleMotion | 2026-12-28T10:27:25+08:00 | 1798424831 / 10:27:11 | `1000000001_20261228T022725Z_PeopleMotion_600000000000000003-22499178281b_ca1303d756bec475.mp4` | 6,895,046 | `ca1303d756bec4758da193f258fd8d4e86dea6b62a4c986a6dedefef4606045b` | 61.72 | 799 | 0 | 0 |
| 4 | 600000000000000004 | PeopleMotion | 2026-12-28T10:30:42+08:00 | 1798425013 / 10:30:13 | `1000000001_20261228T023042Z_PeopleMotion_600000000000000004-bdda92084cd8_34178b49773f16a1.mp4` | 9,357,044 | `34178b49773f16a1d2d688bacbc3594202491c463111bbb78d5094f9d6ccdbbc` | 60.934656 | 1184 | 0 | 0 |
| 5 | 600000000000000005 | PeopleMotion | 2026-12-28T10:38:41+08:00 | 1798425466 / 10:37:46 | `1000000001_20261228T023841Z_PeopleMotion_600000000000000005-c1c2daed9116_786fd8404fdfd3da.mp4` | 8,082,047 | `786fd8404fdfd3dac6f814acabbdb62bb7f10706abb4df4c0787971b2adc8a8d` | 59.749267 | 983 | 0 | 136 |
| 6 | 600000000000000006 | PeopleMotion | 2026-12-28T10:42:21+08:00 | 1798425709 / 10:41:49 | `1000000001_20261228T024221Z_PeopleMotion_600000000000000006-1b343733e654_b8797ab1073676ed.mp4` | 3,747,025 | `b8797ab1073676ed8623d3ddb23dedf6ef00a4f155cf2fddb58382b076c27f39` | 62.88 | 959 | 0 | 25 |
| 7 | 600000000000000007 | ObjectMotion | 2026-12-29T09:56:13+08:00 | 1798509355 / 09:55:55 | `1000000001_20261229T015613Z_ObjectMotion_600000000000000007-ba4c055ad4ff_baa989d662bbb2b0.mp4` | 1,100,799 | `baa989d662bbb2b01a3147951225b14ef0fb6968860070187e4b4c321398c243` | 60.860367 | 820 | 0 | 0 |

- 第 5 段 `dts_warnings=136`、第 6 段 `dts_warnings=25`，属已知 fMP4/M4S 时间戳告警（`non monotonically increasing dts` 等），`clip-validate` 只计入 `dts_warnings`、不算解码错误；原件保留、未 remux。其余 5 段 DTS 告警为 0。
- `clip_start` 的 +08 本地时间由对应 unix 换算；第 7 段事件时间比片段起点晚 18 s（09:55:55 → 09:56:13），文件名中的 `20261229T015613Z` 是**事件时间**的 UTC 表示、不是 clip_start。最终文件名以各 manifest 的 `final_file` 为准。

## 5. 事件 → 片段匹配说明

`evidence-agent` 先调用 `sdprobe -action index` 取 SD 目录（写入 `index/sd-index-ch0.json`），再对每条事件按 `event_unix` 匹配**覆盖它**的片段：`clip.start <= event_unix < clip.start + clip.duration`。索引文件是 JSON 数组，本次共 1,571 项，条目形如 `{"start": 1798423200, "duration": 61, "event": true}`（`event` 字段不一定存在）；7 个事件各自命中了 1 段。

| event_id | 类型 | event_unix | clip.start | clip.duration | 事件时刻 − clip.start | 是否落在片段内 |
|---|---|---:|---:|---:|---:|---|
| 600000000000000001 | PeopleMotion | 1798423214 | 1798423200 | 61 | +14 s | 是 |
| 600000000000000002 | PeopleMotion | 1798423422 | 1798423383 | 59 | +39 s | 是 |
| 600000000000000003 | PeopleMotion | 1798424845 | 1798424831 | 62 | +14 s | 是 |
| 600000000000000004 | PeopleMotion | 1798425042 | 1798425013 | 61 | +29 s | 是 |
| 600000000000000005 | PeopleMotion | 1798425521 | 1798425466 | 59 | +55 s | 是 |
| 600000000000000006 | PeopleMotion | 1798425741 | 1798425709 | 63 | +32 s | 是 |
| 600000000000000007 | ObjectMotion | 1798509373 | 1798509355 | 61 | +18 s | 是 |

## 6. 目录与字段

```text
probe/cs2/evidence-run/
├─ run-report.json                     最近一次运行报告（现为重跑 skipped 报告；与 runs/20261229T141752Z-fcdda1b1/ 下相同）
├─ clips/                              7 个最终 MP4（完整件）
├─ manifests/                          7 个 manifest：<event_id>_<clip_start>.json
├─ index/sd-index-ch0.json             SD 目录快照（JSON 数组，1,571 项）
├─ runs/
│  ├─ 20261229T141338Z-94537c26/run-report.json   首次成功报告（success=7）
│  └─ 20261229T141752Z-fcdda1b1/run-report.json   重跑报告（skipped=7）
├─ reports/                            空
├─ quarantine/                         空（仅 manifests/ 空目录）；本轮正式运行未产生隔离件
└─ .staging/                           空（抓取临时目录）
```

- **manifest**（`manifests/<event_id>_<clip_start>.json`）：`device{did,model,region}`；`event{event_id,type,unix,time,file_id}`；`clip{start,duration,event}`；`final_file`（绝对路径）；`sha256`；`size`；`duration_sec`；`frames`；`video{codec,width,height}`；`validation{valid,sha256,size,duration_sec,frames,video,decode_errors,dts_warnings,box_ok,reasons}`；`attempts`；`fetched_at`；`run_id`。本次 7 个 manifest 的 `run_id` 均为 `20261229T141338Z-94537c26`（重跑 skipped 未改写 manifest）。
- **run-report.json**：`run_id`、`started_at`、`finished_at`、`device{did,model,region}`、`events_total`、`success`、`failed`、`skipped`、`retries`、`results[]`；每行 `event_id`、`type`、`event_unix`、`clip_start`、`status`（`success`/`skipped`/`failed`）、`attempts`、`file`、`manifest`、`error`。`file`/`manifest`/`final_file` 为工作区绝对路径。
- `runs/<run_id>/run-report.json` 按 run 归档每次报告；`run-report.json`（顶层）指向最近一次。重跑会刷新顶层报告并新增 `runs/<run_id>/`。
- 命名规则（按实测观察）：`<DID>_<事件时间 UTC，如 20261228T020014Z>_<类型>_<event_id>-<标识>_<sha256 前缀>.mp4`；以 manifest `final_file` 为准。

## 7. 复验命令

工作目录 `D:\AiProject\MijiaSentryVault`。

严格校验（`-mdat-tail-slack` 默认 0，正式证据**不得**传入非零 slack）：

```powershell
Get-ChildItem .\probe\cs2\evidence-run\clips\*.mp4 | ForEach-Object {
  & .\probe\bin\clip-validate.exe -file $_.FullName
  "exit=$LASTEXITCODE  $($_.Name)"
}
```

单件预期输出（以第 1 段为例，实测）：

```json
{"valid":true,"sha256":"b94d13b19b60d43a0b68b71e3cc3f6bde55c6aadb30c20b2fb2a4ea4162fd3d7","size":5176511,"duration_sec":60.926322,"frames":881,"video":{"codec":"hevc","width":2880,"height":1620},"decode_errors":0,"dts_warnings":0,"box_ok":true,"reasons":[]}
```

核对文件与 manifest（实测 7/7 `sha/size` 均为 True）：

```powershell
Get-ChildItem .\probe\cs2\evidence-run\manifests\*.json | ForEach-Object {
  $m = Get-Content $_.FullName -Raw | ConvertFrom-Json
  $h = (Get-FileHash -LiteralPath $m.final_file -Algorithm SHA256).Hash.ToLower()
  "{0} sha={1} size={2}" -f $_.Name, ($h -eq $m.sha256), ((Get-Item -LiteralPath $m.final_file).Length -eq $m.size)
}
```

重跑同一命令（**会访问小米云与摄像头 SD**；仅在允许真机/云端访问时执行）：

```powershell
.\probe\bin\evidence-agent.exe -events .\probe\cs2\events.json -out .\probe\cs2\evidence-run
```

在证据目录与文件未被改动的同一环境下，期望：exit 0、`success=0`、`skipped=7`、`failed=0`、`retries=0`、每行 `attempts=0`，7 个最终文件 SHA-256 不变（即 lead 第二次运行的实测结果）。若某个 `manifest + clip` 复验失败（哈希/字节/严格校验不符），agent 不会把它记为 `skipped`，而是将失效件移入 `quarantine/` 后重新抓取（见 `probe/cs2/deploy/README.md` §2.1）。tech-writer 本次整理**未重跑**该命令（不访问摄像头/云），只做本机文件校验。

## 8. 已知边界（不夸大）

- **研究原型，非生产、非取证级**：这是 `probe/` 工具层的最小闭环，不是后端服务；`manifest`/哈希/校验只说明“当前文件对自洽且可解码”，**不提供不可伪造性**，SHA-256 也不等于法院采信。
- **不防同账号篡改**：`manifest` 与 `clip` 在同一个可写目录。同一账号或管理员同时替换两者并改写 manifest 的哈希/大小后，重跑的复验仍可能给出 `skipped`；`clip-validate` 只证明容器完整、可解码，不证明内容未被替换（见 `deploy/README.md` §2.2）。`skipped` 不等于防篡改。
- **单会话、单设备、单通道**：每次运行先做 1 次 SD index P2P 会话，再逐段串行 fetch + validate；未与米家 App 直播并发验证，未做多设备/多片段并发、未做不同固件或机型验证；链路为逆向/非官方，随时可能因固件或云端变更失效。
- **重试与退避（仅配置/单测级验证）**：`sdprobe` 云阶段（登录 + 取签）最多 3 次、退避 2 s/4 s、总预算 120 s；`evidence-agent` 的 `sdprobe index` 最多 3 次、失败间隔 2 s/4 s；每片段两次 fetch 尝试之间退避 1 s、2 s、4 s…，`-max-retries` 默认 3 为总尝试次数。本轮两次正式运行 `retries=0`（attempts 为 1 或 0），重试路径**未被真实触发**；细节与依据（实现方单测/fake）见 `probe/cs2/deploy/README.md` §7.1 与 `probe/cs2/retry-notes.md`。
- **云 TLS 超时风险**：2026-12-29 事故运行（21:35–21:40 +08）期间，小米云出现 TLS handshake timeout，4 个事件在 `sdprobe fetch` 连续失败、无任何产物；随后云恢复，22:13 +08 的正式运行 7/7 成功。短时云不可达仍可能出现，持续不可达会导致失败、需等待恢复后重跑；不要因此放宽校验口径。
- **DTS 告警仅时间戳问题**：2/7 段有 `dts_warnings`（136、25），`decode_errors=0`、`valid=true`；未重封装，原件时间戳保持相机原样。它不影响本次“可完整解码”的判断，但说明 fMP4 时间戳并非严格单调，后续若做剪辑/时间线对齐需另行处理。
- **未长期浸泡、未接入后端**：仅单设备 72 h 窗口内的 7 个真实事件、两次运行（间隔数分钟）；没有长期连续运行、金丝雀、容量/覆盖保留期、失败注入等测试。尚未与既有后端的认证、队列、存储、告警集成；`deploy/` 下的包装脚本与 systemd 模板不在本次正式证据链路内，模板未验证。
- **时间与匹配**：事件→片段匹配依赖 event unix 落在片段区间内；本次 7 条全部命中，未验证事件延迟到达、SD 卡覆盖、片段缺失等情况。

## 9. 旧 `probe/cs2/clips/` 的 4 字节截断说明

- 旧探针 `probe/cs2/clips/` 的 6 段是旧 `sdprobe` 丢掉 MP4 末尾 4 字节的**截断历史件**（例：5,176,507 → 完整件 5,176,511）。当时能过校验只是因为旧校验器默认容忍 `-mdat-tail-slack 4`。
- 在现严格校验器（默认 slack=0）下，tech-writer 2026-12-29 晚实测旧 6 段全部 **exit 2、`valid=false`、`box_ok=false`**，原因均为末 `mdat` 声明长度比文件实际剩余多 4 字节（如第 1 段 `box "mdat" at offset 4986016 declares size 190495, exceeding remaining file size 190491`）；其中 1798424831 旧件还报告 `decode_errors=1`。**旧 6 段不得当作正式证据，也不要拷入本目录。**
- 旧文件与 `probe/cs2/clips/manifest.json` 均保留原位未删；该 manifest 的 `bytes`/`sha256` 记录的仍是截断件。正式证据以本目录 7 段完整件为准。根因（RDT 应答声明长度含 4 字节前缀、旧路径裁掉末尾 4 字节）与修复见 [repair-notes.md](../repair-notes.md)。

| clip_start | 旧件（`clips/`，字节） | 旧件 SHA-256（仍在旧 manifest 中） | 完整件（`evidence-run/clips/`，字节） | 完整件 SHA-256 |
|---:|---:|---|---:|---|
| 1798423200 | 5,176,507 | `699724385b0bf1fcb3ffc68e10702d14508fe7399d51e895a1b11e4f6fbf4284` | 5,176,511 | `b94d13b19b60d43a0b68b71e3cc3f6bde55c6aadb30c20b2fb2a4ea4162fd3d7` |
| 1798423383 | 5,316,174 | `eeddf56c672d3195da4631641a2941097a26d0b9cb9d962797ddd8d58009efdb` | 5,316,178 | `09953c1d23b4c20d5ac3922d02f665770e7bad55b55acb6bac0830ffd3222cb4` |
| 1798424831 | 6,895,042 | `32d1d8256cc1aa75aacbd739b8d98dce303bf2e2d976974cbf8c1731edc669d9` | 6,895,046 | `ca1303d756bec4758da193f258fd8d4e86dea6b62a4c986a6dedefef4606045b` |
| 1798425013 | 9,357,040 | `57fdb42c4c54a6fb27c5c7d9168151595c1cd1a8f41f0dbf0f65609dd44718b8` | 9,357,044 | `34178b49773f16a1d2d688bacbc3594202491c463111bbb78d5094f9d6ccdbbc` |
| 1798425466 | 8,082,043 | `d48f9990be3e3aa29cdbfdcb106d284a5e0a97f9df6266d996e59feaa9dcb3b1` | 8,082,047 | `786fd8404fdfd3dac6f814acabbdb62bb7f10706abb4df4c0787971b2adc8a8d` |
| 1798425709 | 3,747,021 | `d2e3086edd76d8fceb950f546668bb031304d8d3ca36891541bc1d50caf019d3` | 3,747,025 | `b8797ab1073676ed8623d3ddb23dedf6ef00a4f155cf2fddb58382b076c27f39` |

每对旧/新件恰好相差末尾 4 字节；旧 6 段当时对应的事件时间、片段头与旧记录见 [g2g3-record.md](../g2g3-record.md)（正文保留，顶部有勘误）。

## 10. 事故归档说明

- `probe/cs2/incidents/20261229-selftest-accidental-run/` 是 2026-12-29 21:35–21:40（+08）一次**自测脚本缺陷误触发的真实流水线运行**（run_id `20261229-213529938`）：3 个事件成功、4 个失败（失败原因是当时小米云 TLS 超时，无 clip/manifest/quarantine 产物）。详见该目录 `INCIDENT.md`。
- 该次产物（3 成功 clip + manifest + index + run-report、日志与状态）已移出正式目录、原样归档；**性质是事故留存，不是正式验收证据，不采信为正式证据，不得拷回本目录**。正式证据只以本目录为准。归档中的 3 个文件名是旧命名（不含 event ID token），同样以 `INCIDENT.md` 记录为准。

## 11. 相关文档

- [G2/G3 实测记录](../g2g3-record.md)（旧 6 段历史记录，顶部已加勘误）
- [sdprobe 抓取完整性修复记录](../repair-notes.md)（4 字节截断根因与修复验证）
- [云重试记录](../retry-notes.md)
- [证据流水线部署/行为说明](../deploy/README.md)（§2.1 幂等与命名、§2.2 安全边界、§7.1 重试、§10 事故）
- [事故记录](../incidents/20261229-selftest-accidental-run/INCIDENT.md)
- [可行性风险报告](../../../docs/小米摄像头3-4G-取证后端可行性风险报告.md)、[后端方案](../../../docs/小米摄像头3-4G-取证下载后端方案.md)、[Phase 0 验证手册](../../../docs/Phase0-可行性验证手册.md)
