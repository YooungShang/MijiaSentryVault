# sdprobe 抓取完整性修复记录

> **公开整理说明（2026-12-30）**：本文中的设备标识、事件/片段 ID 与精确时间已替换为合成或脱敏值；SHA-256、大小、时长等不可逆技术元数据保留。真实录像、日志与运行产物不在公开仓库内。

日期：2026-12-29　署名：backend-engineer
范围：只改了 `probe/go2rtc-cs2/pkg/xiaomi/sd/**`，重编 `probe/bin/sdprobe.exe`；`cmd/sdprobe/main.go` 未改。`probe/cs2/clips/**`、`events.json`、`evidence-run/**`、`clipvalidate` 等均未改（6 段原件 SHA-256 与 `probe/cs2/clips/manifest.json` 仍逐一相等）。

## 结论

sdprobe 之前有两个独立的缺陷，都已定位并修复：

1. **每次都少最后 4 字节**（6 段已验收片段全部如此）：RDT 文件应答的声明长度 `want` 等于**完整 MP4 的长度**，但明文 payload 是 `4 字节零前缀 + MP4`；旧代码取 `payload[:want]` 再经 `MP4FromRDT` 裁掉 4 字节前缀，结果把 MP4 的最后 4 字节丢了。这 4 字节其实**已经收到**，只是落在声明长度之外，被旧的重组器当成"多余 4 字节"放进了不会被 flush 的 `collecting` 缓冲。
2. **间歇性在 offset 1302 起出现垃圾**：通道 1 的传输层 seq 乱序/晚到/重复。旧 `rdtPump` 按**到达顺序**把 tap 消息喂给 RDT 重组器，只丢了 `seq==0` 的重复，导致第一个晚到块之后 RDT 帧长度全部错位，重组失败；`FetchRecording` 等到 60s 超时后走 `bestScrape` 兜底，而兜底只看 `ftyp` 存在，于是把一份坏候选当成功件落盘。

修复后：重组器严格按 seq 顺序交付并去重；文件只在顶层 box 恰好闭合时才算完成；兜底候选也必须 box 完整，否则返回错误而不是写坏件。默认参数（不设 `SD_DEBUG`/`SD_DUMP`）下 1798423200 连续 6 次、1798425709 连续 3 次抓取全部严格校验通过且字节确定。

## 根因 1：最后 4 字节被丢

### 字节级证据（修前 `SD_DEBUG=1` 抓取 1798423200，`repair-run/baseline-01/debug.log`）

```
rdt: rdt message, cmd 1, 5176511 bytes
  text: ........ftypiso5....iso6mp41....free...
  hex:  00000000 00000018 66747970 69736f35 ...
rdt: rdt: 4 bytes past the declared end
  hex:  0cc93440
```

- 声明 `want = 5,176,511`。
- 明文 payload 开头是 4 字节 `00000000`，随后是 `ftyp` box 头（size `0x18` + `ftypiso5...`）。这 4 字节是相机加在 MP4 前面的前缀，不是文件内容。
- 旧路径：`body = payload[:want]`（= 4 字节前缀 + MP4 前 5,176,507 字节）→ `recordings.MP4FromRDT` 找到 `ftyp` 回退 4 字节，返回 5,176,507 字节 → 正好缺最后 4 字节。
- 声明长度之外的 `0cc93440` 被留在 `r.payload[want:]`，进入 `collecting`；4 字节不满足 `plausibleFile`（`ftyp` 或 >4096），`flushIfIdle` 永远不发射，于是丢弃。
- 6 段原件末 `mdat` 均声明比文件多 4 字节；每段 `offset + declared = filesize + 4`。把 `0cc93440` 补到 1798423200 的旧文件末尾得到 5,176,511 字节，`clip-validate -mdat-tail-slack 0`：`valid=true, box_ok=true, decode_errors=0, frames=881, duration=60.926322`（`repair-run/hypothesis-4byte/`）。新抓的 5,176,511 文件与旧 clip **前 5,176,507 字节完全相同**，只多末尾 `0c c9 34 40`；1798425709 同样（旧 3,747,021 → 新 3,747,025，末尾也是 `0c c9 34 40`）。

### 独立佐证：MP4 自己的 sample 尺寸也要求这 4 字节

解析最后一段 `moof` 的 `trun`（脚本 `repair-run/moof.py`）：

| clip | 最后 moof | mdat 起点/声明长度 | 视频 sample 区间 | 音频 sample 区间 | sample 数据终点 | 旧文件长 | 新文件长 |
|---|---|---|---|---|---|---|---|
| 1798423200 | @4,984,128 size 1,888 | @4,986,016 / 190,495 | 60 个，Σ182,802，从 4,984,128+6,608=4,990,736 起 | 155 个，Σ2,973，从 4,984,128+189,410=5,173,538 起 | **5,176,511** | 5,176,507 | 5,176,511 |
| 1798425709 | @3,602,725 size 1,768 | @3,604,493 / 142,532 | 75 个，Σ135,477，从 3,609,333 起 | 125 个，Σ2,215，从 3,744,810 起 | **3,747,025** | 3,747,021 | 3,747,025 |

`mdat` 声明边界与 `trun` 累加边界都恰好落在"旧文件 + 4"处。所以不是校验器口径问题，也不是相机把 mdat 长度多算 4，而是传输/抽取真的丢了 4 字节（最后一条音频 sample 的尾部）。旧 clip 是"4 字节截断件"，其 SHA-256（`6997…4284`、`d2e3…19d3`）是截断件的哈希。

### 修复

新文件 `pkg/xiaomi/sd/mp4.go`：

- `mp4Offset`：与 `recordings.MP4FromRDT` 同一规则，定位 `ftyp` 前 4 字节的 box 起点。
- `mp4Complete`：顶层 box 严格走查（32/64-bit size、size==0），要求 `ftyp`+`moov`+(`moof`|`mdat`) 且 box 恰好闭合到最后一个字节（等价 `clip-validate -mdat-tail-slack 0` 的边界规则，不放宽任何越界）。
- `fileBody(payload, want)`：**文件 = 从第一个 box 起、长度 `want` 的字节**（`payload[base:base+want]`），并把 4 字节前缀算作传输开销；对"声明长度包含前缀"的固件保留兼容分支（`payload[base:want]` 且 box 完整）。任一分支都要求 `mp4Complete`。

`rdt.go` 的 `drain`：`cmd==FileCommand` 时用 `fileBody` 取 body，取不到（box 尚未闭合）就继续等后续帧，不再在 `len(payload)>=want` 时立刻发射 `payload[:want]`。`consumed=base+want`，剩余的字节仍按原有 extra 逻辑处理。

`session.go`：`FetchRecording` 只接受 `mp4Complete(body) && len(body)>4096` 的应答；`bestScrape` 改用 `mp4Prefix`（只接受完整闭合的候选），超时兜底同样要求 `mp4Complete`，否则返回错误，不再把坏候选写盘。

## 根因 2：seq 晚到/乱序/重复导致间歇性损坏

### 修复前的失败抓取（`repair-run/diag-04`，60s 超时后落盘 5,151,495 字节坏件）

`SD_DEBUG=1` 收到的通道 1 tap 序列（`repair-run/analyze_tap.py`、`analyze_dup.py`）：

```
taps 5210  unique 5203  range 0..5202  missing []  missing_count 0
unique_total_bytes 5206859
dupe_groups {2616: 2, 2819: 4, 2887: 2, 3576: 2, 4151: 2}
anomaly idx=2737 prev=2736 seq=2616 exp=2737 len=1024     # 晚到 121 个消息
anomaly idx=2888 prev=2886 seq=2913 exp=2887 ...          # 提前到达
anomaly idx=2892..2894 seq=2819 x3 (原 idx=2820)          # 重传 4 次
anomaly idx=2953/3002 seq=2887 x2
anomaly idx=3698 seq=3576 (原 3581)、idx=4278 seq=4151 (原 4157)
```

- 重传副本与原件的长度、前 8 字节 head 全部相同；**没有缺 seq**；全部 5203 个唯一 seq 的字节数合计 **5,206,859**，与干净抓取（`baseline-01`：5214 个 seq、0..5213 无异常，合计同为 5,206,859）**逐字节等长**。即线路上的数据是完整的，坏的只是到达顺序。
- 旧 `rdtPump` 只在 `m.Seq==0` 时去重，其余按 `client.Tap()` 到达顺序 `assembler.push`。第一个晚到块（seq 2616 在 idx 2737）进入后，RDT 帧长度被读错：

```
rdt: resync skipped 1024 bytes
rdt: giving up on a stream claiming 4256786937 bytes
rdt: resync skipped 1036 bytes ... (反复)
```

- 最终没有发射任何 `cmd 1` 消息，60s 超时，`bestScrape` 选中 `skip4` 的 5,151,495 字节候选（仅含 `ftyp`），落盘后 validator 报 `box "?{\f\xf9" at offset 1302 declares size 4006403013`、`neither moof nor mdat`、`duration 0`——与 evidence-agent 自测 3 次隔离件（`evidence-run/.selftest-fetch/out/quarantine/*`，5,147,423–5,182,915 字节，全部在 offset 1302 处失效）同一模式。
- 为什么固定从 1302 开始：第一个 RDT 帧长度 `0x808`（2056），由 `tap seq0`（1024 = 4 长度 + 8 nonce + 1012 密文 → 解密出明文 0..1011）和 `seq1`（明文 1012..2035）拼成。MP4 第 1000 字节位于明文 1012（8 字节消息头 + 4 字节前缀之后），正是 `seq1` 贡献的第一个字节；`seq1` 一旦不在流里的第二位（晚到/被别的块顶替/重复），从该处起解密全错，`moov`（结束于 1302）之后立即是乱码。`diag-04` 坏件与好件的前 1000 字节完全一致，第 1000 字节起分歧。

### 修复

`rdt.go` 新增 `ch1Reorder`（`uint16` 回绕安全，复位后期望 `next=0`）：

- 按 `seq` 交付：`seq==next` 立即交付并连号 flush `pending`；`seq>next` 先缓存；`seq<next` 视为晚到重传/重复直接丢；同一 `seq` 缓存的第二份也丢。不再需要"只丢 seq=0"的特判；`seq=0` 的晚到副本（在 next=121 处）现在被统一按"已交付过的槽位"丢弃。
- 3 秒内没补上的缺口（`channelGapTimeout`）或缓存超过 8192 块 → 判定不可恢复，`assembler.reset()` 并经 `rdtMessage.Err` 把错误交给 `Recordings`/`FetchRecording` 立即返回错误（不计入坏件）；tap 环形缓冲溢出（`TapLost`）同样丢弃半条消息。
- `onTap`/`onPlain` 也只在按序交付后调用，兜底候选因此同样按序。

## 改动文件

| 文件 | 改动 |
|---|---|
| `probe/go2rtc-cs2/pkg/xiaomi/sd/mp4.go` | 新增：`mp4Offset`、`mp4Complete`、`fileBody`、`mp4Prefix` |
| `probe/go2rtc-cs2/pkg/xiaomi/sd/rdt.go` | `rdtMessage.Err`；`drain` 中 cmd 1 用 `fileBody`（保留超长字节作为后续消息）；新增 `ch1Reorder`/`seqChunk`；`rdtPump` 改为按 seq 交付、去重、缺口超时中止；删除只丢 `seq==0` 的特判与 `rdtStream.lost` |
| `probe/go2rtc-cs2/pkg/xiaomi/sd/session.go` | 传播 `Err`；文件消息与超时兜底都要求 `mp4Complete`；`bestScrape` 改用 `mp4Prefix` |
| `probe/go2rtc-cs2/pkg/xiaomi/sd/ch1_reorder_test.go` | 新增：顺序通过、晚到重复、早到缓存按序 flush、重复缓存、uint16 回绕、缺口超时 |
| `probe/go2rtc-cs2/pkg/xiaomi/sd/mp4_test.go` | 新增：box 完整性、4 字节前缀+声明为文件长度、4 字节短缺必须等待、兼容旧语义、`mp4Prefix`、`drain` 三条 RDT 帧重放完整文件 |
| `probe/bin/sdprobe.exe` | 重新编译（9,622,528 字节，最终源码构建后再次抓取验证，见 A6） |
| `probe/cs2/repair-notes.md` | 本文件 |

未改：`probe/go2rtc-cs2/cmd/sdprobe/main.go`、`pkg/xiaomi/recordings/**`、`pkg/xiaomi/miss/**`、`probe/cs2/clips/**`、`events.json`、`evidence-run/**`、`clipvalidate/**`、`docs/**`、`deploy/**`。`gofmt -l` 仍列出 `cmd/sdprobe/main.go`（既有的单行 if 风格，未触碰）。

## 构建 / 测试 / vet

工具链：Go 1.26.12（`.tools/go/bin/go.exe`）；`CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=https://goproxy.cn,direct GOSUMDB=sum.golang.google.cn`。

- `gofmt -l pkg\xiaomi\sd` → 无输出（干净）
- `go vet ./pkg/xiaomi/sd ./cmd/sdprobe` → exit 0，无输出
- `go test ./pkg/xiaomi/sd ./cmd/sdprobe` → `ok github.com/AlexxIT/go2rtc/pkg/xiaomi/sd 0.645s`；cmd 无测试文件；exit 0
- `go build -trimpath -o ..\bin\sdprobe.exe ./cmd/sdprobe` → exit 0

## 验证矩阵（全部默认参数、未设 SD_DEBUG/SD_DUMP，输出在 `probe/cs2/repair-run/`）

严格校验 = `probe\bin\clip-validate.exe -file <新文件> -mdat-tail-slack 0`。每行均 **exit 0、valid=true、box_ok=true、decode_errors=0**。

### A. clip start 1798423200

| run | 耗时 ms | size | sha256 | frames | duration | dts |
|---|---|---|---|---|---|---|
| A1 `accept-A1` | 13,381 | 5,176,511 | `b94d13b19b60d43a0b68b71e3cc3f6bde55c6aadb30c20b2fb2a4ea4162fd3d7` | 881 | 60.926322 | 0 |
| A2 `accept-A2` | 14,804 | 5,176,511 | 同上 | 881 | 60.926322 | 0 |
| A3 `accept-A3` | 14,071 | 5,176,511 | 同上 | 881 | 60.926322 | 0 |
| A4 `accept-A4` | 13,399 | 5,176,511 | 同上 | 881 | 60.926322 | 0 |
| A5 `accept-A5` | 15,348 | 5,176,511 | 同上 | 881 | 60.926322 | 0 |
| A6 `final-verify`（最终二进制） | 14,975 | 5,176,511 | 同上 | 881 | 60.926322 | 0 |

6/6 通过且 SHA-256 完全一致。

### B. clip start 1798425709

| run | 耗时 ms | size | sha256 | frames | duration | dts |
|---|---|---|---|---|---|---|
| B1 `accept-B1` | 10,854 | 3,747,025 | `b8797ab1073676ed8623d3ddb23dedf6ef00a4f155cf2fddb58382b076c27f39` | 959 | 62.88 | 25 |
| B2 `accept-B2` | 10,624 | 3,747,025 | 同上 | 959 | 62.88 | 25 |
| B3 `accept-B3` | 10,902 | 3,747,025 | 同上 | 959 | 62.88 | 25 |

3/3 通过；`dts_warnings=25` 为已知 M4S 时间戳告警，可接受。

### 修后带调试日志的回归（仅 SD_DEBUG=1 用于观察，不依赖它工作）

| run | 耗时 ms | 抓到 | 日志中丢弃的晚到/重复 | 重组结果 |
|---|---|---|---|---|
| `postdiag-1` | 13,013 | 5,176,511 / `b94d13b1…` | seq 0(next=3)、163(next=284)、210(next=331)×2、862(next=983) | `rdt message, cmd 1, 5176511 bytes` |
| `postdiag-2` | 12,853 | 同上 | seq 0(next=121) | 同上 |
| `postdiag-3` | 12,916 | 同上 | seq 0(next=121) | 同上 |
| `postdiag-4` | 12,951 | 同上 | seq 0(next=121)×2 | 同上 |

4/4 成功；`seq=0` 在 next≈121 处重传 1–2 次的现象与 lead 描述一致，现在被按序去重；未再出现 `resync` / `giving up` 行（`grep` 4 份日志均无）。

### 修复前对照（同一二进制修复前）

| run | 耗时 ms | 结果 |
|---|---|---|
| `baseline-01` | 13,660 | 5,176,507 / `6997…4284`，严格校验失败（末 mdat 多 4） |
| `diag-02` / `diag-03` | 13,403 / 13,359 | 同 baseline（运气好无乱序），同样严格失败 |
| `diag-04` | 63,870 | 超时兜底 5,151,495 / `b807026d…`，offset 1302 起垃圾（复现证据 agent 的坏件模式） |

## 需要 lead / 负责人处理的事项

1. **验收口径冲突**：任务 A 要求"严格校验通过 **且** size=5,176,507、sha256 与已知好件一致"，这在字节上不可能同时成立——严格校验通过需要最后 4 字节存在，文件就是 5,176,511 字节，哈希必然改变。修复后的完整件：1798423200 = 5,176,511 / `b94d13b1…3d7`；1798425709 = 3,747,025 / `b8797ab1…f39`。建议把这两组值作为新基线。
2. **6 段已验收 clip 全部是 4 字节截断件**（只读核对：SHA-256 与 manifest 一致，说明我未改它们；每段末 mdat 都多 4）。它们原来能过 `clip-validate` 只是因为默认 `-mdat-tail-slack 4` 容忍。需要负责人决定：重抓替换（工作区只允许写 `repair-run`，我未覆盖 `clips`）并更新 `manifest.json` 的 bytes/sha256，或继续保留旧件但把严格校验的失败记录在案。
3. `evidence-agent` 若把旧 manifest 的 size/sha256 当基线比对，重抓后会因 4 字节差异判失败；需负责方更新期望值或改用它自己的重抓清单。

## 剩余风险

- 重新排序基于"每次传输通道 1 的传输层 seq 从 0 开始、按 1 递增、uint16 回绕"这一观察（clean/post 日志均为 0..N 连续；修前 diag-04 也是 0..5202 全覆盖）。sdprobe 每个进程只发一个 RDT 请求，符合该前提；若将来在同一连接上先 index 后 fetch 或相机在同一连接重置 seq，需要重新评估 `ch1Reorder.reset()` 的时机（当前由 `FetchRecording` 的 reset 标志复位）。
- 如果某次传输真的永久丢了一个 seq（观测中没出现；所有重传都补上了），会在 3s 缺口超时或 8192 块缓存上限后返回错误，sdprobe 退出码非 0；调用方（evidence-agent）需按失败重试处理。不再静默写出坏件。
- `resyncRDT` 作为历史遗留的坏长度重同步仍保留；修复后未触发过。即使它错误地拼出候选，文件消息与超时兜底都要求 `mp4Complete`，不会通过验收。
- 只对 1798423200（6 次默认 + 4 次调试）和 1798425709（3 次默认）做了真机验证；其余 4 段未重抓。建议全量重抓后再更新基线。
- 1798425709 的 `dts_warnings=25` 属已知 M4S 时间戳告警，非本次改动引入；`decode_errors=0`。
- `ffprobe/ffmpeg` 只验证"可解码 + box 闭合"，不能替代与基线的哈希比对；新基线请以本文件与 `repair-run/results.txt` 为准。

## 复现命令

```powershell
cd D:\AiProject\MijiaSentryVault
.\probe\bin\sdprobe.exe -action fetch -did <DEVICE_DID> -start 1798423200 -channel 0 -out probe\cs2\repair-run\<dir>
.\probe\bin\clip-validate.exe -file probe\cs2\repair-run\<dir>\clip_1798423200_ch0.mp4 -mdat-tail-slack 0
```

调试证据：`repair-run/baseline-01/debug.log`、`repair-run/diag-04/debug.log`、`repair-run/postdiag-*/debug.log`、`repair-run/index-diag/debug.log`；分析脚本 `repair-run/analyze_tap.py`、`analyze_dup.py`、`moof.py`；汇总 `repair-run/results.txt`。
