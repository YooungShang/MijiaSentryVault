# 片段校验工具 clip-validate 验证测试报告（证据级严格口径）

> **公开整理说明（2026-12-30）**：本文中的设备标识、事件/片段 ID 与精确时间已替换为合成或脱敏值；SHA-256、大小、时长等不可逆技术元数据保留。真实录像、日志与运行产物不在公开仓库内。

- 日期：2026-12-29（工作区本地时间）
- 执行/署名：qa-test-engineer
- 范围：仅修改 `probe/clipvalidate/**`（`main.go`、`validate.go`、`*_test.go`、`README.md`）、重编 `probe/bin/clip-validate.exe`、重写本报告。未改动 `probe/cs2/clips/**`、`probe/cs2/repair-run/**`、evidence-agent、sdprobe、camwatch、deploy、docs；未访问任何摄像头；未删除仓库内任何文件；所有破坏性样本与日志仅写入系统临时目录 `%TEMP%\cv_strict_qa\`。测试前后只读复核了 6 段旧件、2 段修复后完整件与 `test-insert-raw.mp4` 的 size/sha256，均未变化（见 §5）。
- 工具链：`go version go1.26.12 windows/amd64`（`CGO_ENABLED=0`，`GOTOOLCHAIN=local`）；ffmpeg `N-92722-gf22fcd4483`（2018）；ffprobe `2023-02-13-git-2296078397-essentials_build`（均为 `.tools\ffbin` 自带）。

## 1. 结论

1. **默认口径已从宽松改为严格**：`-mdat-tail-slack` 默认值由 `4` 改为 `0`；flag 保留，仅用于显式书面豁免（旧件取证复核），正式证据流程不传。`main.go` help、`README.md` 已同步。
2. **旧 6 段在默认严格模式下全部 `valid=false`、退出码 2**：每段末 `mdat` 声明长度比文件实际多恰好 4 字节（4 字节截断件）。其中 **5 段仅 `box_ok=false`**（reasons 只有 4 字节越界一条）；**`clip_1798424831` 另有 1 行 ffmpeg `-v error` 输出 `The cu_qp_delta -80 is outside the valid range [-26, 25].`**，按新从严分类计入 `decode_errors=1`，故它还带两条 ffmpeg reason。这是实测事实，与“旧 6 段仅 box_ok=false”的预期在 4831 上有差异。旧 6 段原样保留、未删未改；正式 evidence-run 将重抓替代。
3. **修复后 sdprobe 完整件通过严格默认**：`repair-run/final-verify/clip_1798423200_ch0.mp4`（5,176,511 bytes）与 `repair-run/accept-B1/clip_1798425709_ch0.mp4`（3,747,025 bytes）在**默认（slack 0）**和**显式 `-mdat-tail-slack 0`** 下均 `valid=true`、exit 0、`box_ok=true`、`decode_errors=0`；3200 为 `frames=881`/`dts_warnings=0`，5709 为 `frames=959`/`dts_warnings=25`。DTS 告警只计 `dts_warnings`，不误杀。
4. **ffmpeg stderr 已逐行严格分类**：两条已知时间戳告警短语只计 `dts_warnings`；7 个已知解码/NAL/容器关键词计 `decode_errors`；**其余任何非空 stderr 行按从严计 `decode_errors`，并在 `reasons` 注明未识别行数**。实测证明该规则有效：`test-insert-raw.mp4` 的 `decode_errors` 由旧口径 111 升为 **136**（补齐 25 行 `[opus ...] Error decoding a SILK/Opus frame.`）；截断件由 11 升为 **22**（补齐 11 行 `partial file`）；旧件 4831 捕获 1 行 `cu_qp_delta` 越界；4 组视频载荷翻转全部由“漏判”变为 invalid（各 1 行 `cu_qp_delta` 未识别错误）。完整件 3200/5709 的未识别行数均为 0，无误杀。
5. **输出 JSON 契约不变**（无新增字段，字段名/顺序不变）：未识别行计入 `decode_errors`，并通过 `reasons` 中的 `ffmpeg reported N unrecognised stderr line(s) treated as decode errors` 明确说明。
6. **构建/静态检查/测试全部通过**：gofmt 无输出；`go vet` exit 0；两次 `go build -trimpath` 产物 hash 一致（`fc9833675bda353e7f4e82b9e719be7b037e3316f05e012c086bec28f9765318`）；`go test -count=1 ./...` **exit 0：顶层 25 个测试、147 个子测试、合计 172 个全部 pass，0 fail、0 skip，耗时 175.18 s**。`-short` 模式 exit 0（0.650 s）。
7. **能力边界**：校验器**不能证明内容未被篡改**。对完整件 5709 副本做 `free`/`uuid`/`ftyp` 载荷各翻转 1 字节，仍 `valid=true`、exit 0、`decode_errors=0`、`box_ok=true`（仅 `sha256` 变化）；完整性必须由调用方把 `sha256` 与 `manifest.json`/入库基线比对。另有未设超时、无文件锁等限制（§7）。
8. **未验证项**：其余 4 段（3383/4831/5013/5466）的修复后完整件不存在于当前工作区，未实测，待正式 evidence-run 重抓后复验；尤其 4831 的 `cu_qp_delta` 行是否在完整件中仍出现需在复验时确认（若仍出现，严格口径会判 invalid）。

## 2. 口径变更与实现

### 2.1 `-mdat-tail-slack` 默认值

- `main.go`：`const defaultMdatTailSlack = 4` → `= 0`。
- flag 保留：`-mdat-tail-slack` 默认 `0`；help 明确 “default 0 = strict ISO BMFF. Non-zero is only for a documented, written exemption (e.g. forensic review of retained legacy clips); formal evidence runs must not pass it”。
- 语义不变：仅当越界的是**最后一个顶层 box**、类型为 `mdat`、越界量 ≤ slack 时接受；其他 box 类型/位置/更大越界仍 `box_ok=false`。`< 0` 仍为用法错误 exit 1。
- help 另增 3 行说明 ffmpeg stderr 分类规则；`-h` 仍 exit 1、stdout 空。

### 2.2 ffmpeg stderr 逐行分类（`classifyFFmpegStderr`）

stderr 来自 `-hide_banner -v error -i <file> -f null -`。逐行 `TrimSpace` + 转小写；空行忽略；每行按下述顺序**只归入一类**：

| 顺序 | 条件（忽略大小写） | 计入 | 是否使 valid=false |
|---|---|---|---|
| 1 | 行内含 `non monotonically increasing dts` 或 `Application provided invalid` | 仅 `dts_warnings`（即使同行还有解码关键词） | 否 |
| 2 | 行内含 `Invalid NAL`、`Error splitting`、`Could not find ref`、`Error parsing`、`Invalid data found`、`corrupt`、`Header missing` 任一 | `decode_errors` | 是 |
| 3 | 其他任何非空行（未识别） | `decode_errors` + 单独 `reasons` 计数 | 是 |

- `decode_errors` = 第 2 类行数 + 第 3 类行数；`unknownLines` 是第 3 类行数（不新增 JSON 字段）。
- `reasons`：`decode_errors > 0` 时追加 `ffmpeg reported N decode error line(s)`；未识别行 > 0 时再追加 `ffmpeg reported K unrecognised stderr line(s) treated as decode errors`。
- 判定公式不变：`valid = box_ok && ffprobeOK && hasVideo && ffmpegOK && duration_sec>0 && duration_sec>=min_duration && decode_errors==0`（`decode_errors` 已含未识别行）；ffmpeg 非 0 退出仍判 invalid。
- 变化点：`Non-monotonous DTS ...`（连字符写法）不再被当作 dts 告警，而是未识别行 → 计错（从严）；只有上表两条短语被容忍。
- 实测中所有未识别行都是 ffmpeg error 级别的真实错误信息（Opus 解码失败、文件截断 `partial file`、HEVC `cu_qp_delta` 越界、`Too many packets buffered for output stream 0:1.`），**未发现旧 ffmpeg 在 `-v error` 下输出无关键词但非错误的行**；完整件 3200/5709 更无任何未识别行（§6）。因此按从严计错不误杀正常件。

### 2.3 测试与文档同步

- `validate_test.go`：`TestCountFFmpegWarnings` → `TestClassifyFFmpegStderr`（返回 decode/dts/unknown 三值，23 个子用例）。
- `main_test.go`：新增默认严格 0 拒绝 4 字节截断件、显式 slack 4 豁免、未识别 stderr 行（单类/已知+未知混合/警告含关键词）、默认值常量与帮助文本断言。
- `binary_test.go`：旧 6 段改为断言默认严格拒收；新增完整件默认/显式 0 通过、显式 slack 4 豁免；坏件基座改为修复后完整件 5709；更新 `test-insert-raw`（136）、截断（22）、moov 翻转等期望；新增 moov 翻转与帮助文本断言。
- `README.md`：参数表、分类规则、`-mdat-tail-slack` 口径说明、测试覆盖表、已知限制全部更新为严格口径。

## 3. 产物与构建

| 产物 | 说明 |
|---|---|
| `probe/clipvalidate/main.go` | 默认严格 0、help 口径、分类说明 |
| `probe/clipvalidate/validate.go` | `classifyFFmpegStderr` 三分类、未识别行严格计错与 reason、注释口径 |
| `probe/clipvalidate/{box,validate,main,binary}_test.go` | 严格口径单测/假 runner/真实二进制测试 |
| `probe/clipvalidate/README.md` | 用法、规则、限制 |
| `probe/bin/clip-validate.exe` | **3,906,560 bytes**，SHA-256 `fc9833675bda353e7f4e82b9e719be7b037e3316f05e012c086bec28f9765318`（两次重建一致） |

构建命令（仓库根，已验证两次产物 hash 相同）：

```powershell
.\.tools\go\bin\go.exe -C probe\clipvalidate build -trimpath -o ..\bin\clip-validate.exe .
```

静态与测试命令（结果见 §8）：

```powershell
.\.tools\go\bin\gofmt.exe -l probe\clipvalidate                  # 无输出
.\.tools\go\bin\go.exe -C probe\clipvalidate vet ./...            # exit 0
.\.tools\go\bin\go.exe -C probe\clipvalidate test -count=1 ./...  # exit 0；175.18 s
```

## 4. 抽检矩阵（真实二进制、真实 ffmpeg/ffprobe、cwd=仓库根）

### 4.1 旧 6 段（`probe/cs2/clips/`，默认参数，严格 0）→ 全部 invalid / exit 2

| 文件 | exit | valid | box_ok | decode_errors | dts_warnings | frames | sha256 / size | reasons |
|---|---:|---|---|---:|---:|---:|---|---|
| clip_1798423200_ch0.mp4 | 2 | false | false | 0 | 0 | 881 | `69972438…f4284` / 5,176,507 | `box: box "mdat" at offset 4986016 declares size 190495, exceeding remaining file size 190491` |
| clip_1798423383_ch0.mp4 | 2 | false | false | 0 | 0 | 756 | `eeddf56c…efdb` / 5,316,174 | `box: box "mdat" at offset 4997962 declares size 318216, exceeding remaining file size 318212` |
| clip_1798424831_ch0.mp4 | 2 | false | false | **1** | 0 | 799 | `32d1d825…69d9` / 6,895,042 | ① 同上类 4 字节越界：`box "mdat" at offset 6707467 declares size 187579, exceeding remaining file size 187575`；② `ffmpeg reported 1 decode error line(s)`；③ `ffmpeg reported 1 unrecognised stderr line(s) treated as decode errors`（未识别行：`[hevc @ …] The cu_qp_delta -80 is outside the valid range [-26, 25].`） |
| clip_1798425013_ch0.mp4 | 2 | false | false | 0 | 0 | 1184 | `57fdb42c…18b8` / 9,357,040 | `box: box "mdat" at offset 8414282 declares size 942762, exceeding remaining file size 942758` |
| clip_1798425466_ch0.mp4 | 2 | false | false | 0 | 136 | 983 | `d48f9990…b3b1` / 8,082,043 | `box: box "mdat" at offset 7256620 declares size 825427, exceeding remaining file size 825423` |
| clip_1798425709_ch0.mp4 | 2 | false | false | 0 | 25 | 959 | `d2e3086e…19d3` / 3,747,021 | `box: box "mdat" at offset 3604493 declares size 142532, exceeding remaining file size 142528` |

- 6 段 `duration_sec` 依次为 60.926322 / 59.5266 / 61.72 / 60.934656 / 59.749267 / 62.88；`video` 均为 `hevc 2880×1620`；正常校验 stderr 均为 0 字节。
- 失败原因均为**末尾 mdat 声明长度超出文件 4 字节**（文件是截断件）。旧件 `3200` 与 `5709` 已验证是修复后完整件的**严格前缀**，完整件在末尾多出 4 字节 `0c c9 34 40`（旧 3200：5,176,507 + 4 = 5,176,511；旧 5709：3,747,021 + 4 = 3,747,025）。sdprobe 根因修复已由 sdprobe/lead 侧验证，本次只读比对与严格校验结果与之吻合。
- 旧件 4831 的完整原始 stdout（默认参数）：

```json
{"valid":false,"sha256":"32d1d8256cc1aa75aacbd739b8d98dce303bf2e2d976974cbf8c1731edc669d9","size":6895042,"duration_sec":61.72,"frames":799,"video":{"codec":"hevc","width":2880,"height":1620},"decode_errors":1,"dts_warnings":0,"box_ok":false,"reasons":["box: box \"mdat\" at offset 6707467 declares size 187579, exceeding remaining file size 187575","ffmpeg reported 1 decode error line(s)","ffmpeg reported 1 unrecognised stderr line(s) treated as decode errors"]}
```

### 4.2 修复后完整件（默认严格 0 与显式 `-mdat-tail-slack 0`）→ 全部 valid / exit 0

| 完整件 | 参数 | exit | valid | box_ok | decode_errors | dts_warnings | frames | duration_sec | sha256 / size |
|---|---|---:|---|---|---:|---:|---:|---:|---|
| `repair-run/final-verify/clip_1798423200_ch0.mp4` | 默认（严格 0） | 0 | true | true | 0 | 0 | 881 | 60.926322 | `b94d13b19b60d43a0b68b71e3cc3f6bde55c6aadb30c20b2fb2a4ea4162fd3d7` / 5,176,511 |
| 同上 | `-mdat-tail-slack 0` | 0 | true | true | 0 | 0 | 881 | 60.926322 | 同上 |
| `repair-run/accept-B1/clip_1798425709_ch0.mp4` | 默认（严格 0） | 0 | true | true | 0 | 25 | 959 | 62.88 | `b8797ab1073676ed8623d3ddb23dedf6ef00a4f155cf2fddb58382b076c27f39` / 3,747,025 |
| 同上 | `-mdat-tail-slack 0` | 0 | true | true | 0 | 25 | 959 | 62.88 | 同上 |

- 两段 `video` 均为 `hevc 2880×1620`，`reasons=[]`，stderr 0 字节。
- 原始 stdout（默认参数）：

```json
{"valid":true,"sha256":"b94d13b19b60d43a0b68b71e3cc3f6bde55c6aadb30c20b2fb2a4ea4162fd3d7","size":5176511,"duration_sec":60.926322,"frames":881,"video":{"codec":"hevc","width":2880,"height":1620},"decode_errors":0,"dts_warnings":0,"box_ok":true,"reasons":[]}
{"valid":true,"sha256":"b8797ab1073676ed8623d3ddb23dedf6ef00a4f155cf2fddb58382b076c27f39","size":3747025,"duration_sec":62.88,"frames":959,"video":{"codec":"hevc","width":2880,"height":1620},"decode_errors":0,"dts_warnings":25,"box_ok":true,"reasons":[]}
```

- `accept-B1..B3` 的 5709 完整件、`accept-A1..A5` 与 `final-verify` 的 3200 完整件均为同尺寸；本次以 `final-verify`（3200）与 `accept-B1`（5709）为抽检代表，并由自动化测试 `TestBinaryCompleteClipsStrictAccepted` 覆盖。

### 4.3 显式书面豁免 `-mdat-tail-slack 4`（仅旧件取证复核）

| 文件 | exit | valid | box_ok | decode_errors | dts_warnings | frames | reasons |
|---|---:|---|---|---:|---:|---:|---|
| 旧 3200 | 0 | true | true | 0 | 0 | 881 | `[]` |
| 旧 5709 | 0 | true | true | 0 | 25 | 959 | `[]` |
| 旧 4831 | 2 | false | true | **1** | 0 | 799 | `ffmpeg reported 1 decode error line(s)`；`ffmpeg reported 1 unrecognised stderr line(s) treated as decode errors`（box 被豁免后仍因 `cu_qp_delta` 未识别行 invalid） |

说明：flag 仅放行 mdat 4 字节越界，不放行 ffmpeg 错误行；旧 4831 即使传 4 也不 valid。正式证据流程不传该参数。

### 4.4 坏件与边界（基座为修复后完整 5709，除注明外默认参数）

| 样本 / 场景 | 构造 | exit | valid | box_ok | duration | frames | decode_errors | dts_warnings | reasons（摘要） |
|---|---|---:|---|---|---:|---:|---:|---:|---|
| `probe/cs2/test-insert-raw.mp4` | 现成坏件 | 2 | false | false | 6 | 83 | **136** | 0 | box `"\xffLh\x88"` offset 129229 size 944452254 > remainder 3618816；`ffmpeg reported 136 decode error line(s)`；`ffmpeg reported 25 unrecognised stderr line(s) treated as decode errors`（25 行 Opus） |
| 截断到 1,000,000 bytes | 完整 5709 前 1,000,000 字节 | 2 | false | false | 33 | 495 | **22** | 0 | box `mdat` offset 806745 declared 196030 > remainder 193255；22 条解码错误；11 条未识别（`partial file`） |
| 翻转末 mdat size 首字节 | offset 3604493: 0x00→0xFF | 2 | false | false | 62.88 | 959 | 0 | 25 | `box: box "mdat" at offset 3604493 declares size 4278332612, exceeding remaining file size 142532`（解码正常，仅 box 边界暴露） |
| 追加 5 字节垃圾 | 完整件末尾 + `DE AD BE EF 01` | 2 | false | false | 62.88 | 959 | 0 | 25 | `box: truncated box header at offset 3747025 (5 trailing byte(s))` |
| 翻转末尾 64 字节载荷 | 完整件最后 64 字节取反 | 2 | false | true | 62.88 | 959 | 8 | 25 | `ffmpeg reported 8 decode error line(s)` |
| 翻转 moov 16 字节载荷 | offset 300 起 16 字节取反 | 2 | false | true | 62.88 | 0 | 1 | 0 | `ffmpeg exited with code 1`；1 条解码错误；1 条未识别（`Too many packets buffered for output stream 0:1.`） |
| 完整 5709 + `-min-duration 100` | 阈值高于 62.88 s | 2 | false | true | 62.88 | 959 | 0 | 25 | `duration 62.88 s is below min-duration 100 s`（自动化断言，`TestBinaryBadFiles`） |
| 空文件 | 0 字节 | 2 | false | false | 0 | 0 | 0 | 0 | `file is empty`，未调用外部工具（自动化断言） |
| 不存在的文件 | 临时目录路径 | 2 | false | false | 0 | 0 | 0 | 0 | `file not found: <path>`（自动化断言） |
| 用法错误（缺 `-file`） | `-min-duration 5` | 1 | — | — | — | — | — | — | stdout 空；stderr 含 `-file is required` + usage（自动化断言） |
| `-h` | 帮助 | 1 | — | — | — | — | — | — | stdout 空；stderr 含严格默认 0、书面豁免、分类规则说明（自动化断言） |

`test-insert-raw.mp4` 完整 stdout：

```json
{"valid":false,"sha256":"d8be2e8dee311f9f986c537df30f58aadcd61b826c00a11e1d9b08764927e21b","size":3748045,"duration_sec":6,"frames":83,"video":{"codec":"hevc","width":2880,"height":1620},"decode_errors":136,"dts_warnings":0,"box_ok":false,"reasons":["box: box \"\\xffLh\\x88\" at offset 129229 declares size 944452254, exceeding remaining file size 3618816","ffmpeg reported 136 decode error line(s)","ffmpeg reported 25 unrecognised stderr line(s) treated as decode errors"]}
```

### 4.5 载荷翻转（限制与改进证据，均基于完整 5709 副本，默认参数）

| 翻转位置/长度 | exit | valid | box_ok | decode_errors | dts_warnings | 该副本 sha256 | 说明 |
|---|---:|---|---|---:|---:|---|---|
| offset 8000，64 字节 | 2 | false | true | 1 | 25 | `cd13fe9e…ffbd` | 未识别行（cu_qp_delta 越界）→ 严格口径判错；旧口径曾判 valid |
| offset 8000，4096 字节 | 2 | false | true | 1 | 25 | `57c5911d…c9db` | 同上 |
| offset 9000，1 字节 | 2 | false | true | 1 | 25 | `c3c1630f…01da` | ffmpeg 输出 `The cu_qp_delta -47 is outside the valid range [-26, 25].` |
| offset 1,500,000，64 字节 | 2 | false | true | 1 | 25 | `945d6715…a86c` | 同上 |
| `free` box 载荷 offset 40，1 字节 | **0** | **true** | true | 0 | 25 | `ceee2561…97b3` | `decode_errors=0`，`reasons=[]`，**未被发现** |
| `uuid` box 载荷 offset 1310，1 字节 | **0** | **true** | true | 0 | 25 | `e0bf96cf…72df` | 同上，**未被发现** |
| `ftyp` 载荷 offset 16，1 字节 | **0** | **true** | true | 0 | 25 | `2fd6d642…ac52` | 同上，**未被发现** |

结论：严格分类器显著提升了对视频码流翻转的检出（旧报告 4 组视频翻转全部漏判，本次 4/4 判 invalid），但**不是任意比特翻转都能发现**——不触碰 box 边界且不触发 ffmpeg error 行的元数据/空闲区翻转仍 `valid=true`。**必须用 `sha256` 与外部基线比对，校验器不能证明内容未被篡改。**

## 5. 只读输入复核（测试前后一致）

| 文件 | size | sha256 |
|---|---:|---|
| probe/cs2/clips/clip_1798423200_ch0.mp4 | 5,176,507 | `699724385b0bf1fcb3ffc68e10702d14508fe7399d51e895a1b11e4f6fbf4284` |
| probe/cs2/clips/clip_1798423383_ch0.mp4 | 5,316,174 | `eeddf56c672d3195da4631641a2941097a26d0b9cb9d962797ddd8d58009efdb` |
| probe/cs2/clips/clip_1798424831_ch0.mp4 | 6,895,042 | `32d1d8256cc1aa75aacbd739b8d98dce303bf2e2d976974cbf8c1731edc669d9` |
| probe/cs2/clips/clip_1798425013_ch0.mp4 | 9,357,040 | `57fdb42c4c54a6fb27c5c7d9168151595c1cd1a8f41f0dbf0f65609dd44718b8` |
| probe/cs2/clips/clip_1798425466_ch0.mp4 | 8,082,043 | `d48f9990be3e3aa29cdbfdcb106d284a5e0a97f9df6266d996e59feaa9dcb3b1` |
| probe/cs2/clips/clip_1798425709_ch0.mp4 | 3,747,021 | `d2e3086edd76d8fceb950f546668bb031304d8d3ca36891541bc1d50caf019d3` |
| probe/cs2/repair-run/final-verify/clip_1798423200_ch0.mp4 | 5,176,511 | `b94d13b19b60d43a0b68b71e3cc3f6bde55c6aadb30c20b2fb2a4ea4162fd3d7` |
| probe/cs2/repair-run/accept-B1/clip_1798425709_ch0.mp4 | 3,747,025 | `b8797ab1073676ed8623d3ddb23dedf6ef00a4f155cf2fddb58382b076c27f39` |
| probe/cs2/test-insert-raw.mp4 | 3,748,045 | `d8be2e8dee311f9f986c537df30f58aadcd61b826c00a11e1d9b08764927e21b` |

## 6. ffmpeg stderr 分类实测证据

对每条片段直接用 `ffmpeg -hide_banner -v error -i <file> -f null -` 捕获 stderr（临时文件在 `%TEMP%\cv_strict_qa`），逐行按 §2.2 归类：

| 片段/样本 | 非空行数 | known dts | known decode | 未识别行 | 未识别行示例 |
|---|---:|---:|---:|---:|---|
| 完整 3200（final-verify） | 0 | 0 | 0 | 0 | — |
| 完整 5709（accept-B1，及 accept-B3） | 25 | 25 | 0 | 0 | — |
| 旧 3200 | 0 | 0 | 0 | 0 | — |
| 旧 3383 | 0 | 0 | 0 | 0 | — |
| 旧 4831 | 1 | 0 | 0 | 1 | `[hevc @ …] The cu_qp_delta -80 is outside the valid range [-26, 25].` |
| 旧 5013 | 0 | 0 | 0 | 0 | — |
| 旧 5466 | 136 | 136 | 0 | 0 | — |
| 旧 5709 | 25 | 25 | 0 | 0 | — |
| `test-insert-raw.mp4` | 136 | 0 | 111 | 25 | `[opus @ …] Error decoding a SILK frame.` / `Error decoding an Opus frame.` |
| 完整 5709 截断到 1 MB | 22 | 0 | 11 | 11 | `[mov,mp4,…] stream 1, offset 0xf430b: partial file` |
| 完整 5709 末尾 64 字节翻转 | 33 | 25 | 8 | 0 | — |
| 完整 5709 moov 16 字节翻转 | 1 | 0 | 0 | 1 | `Too many packets buffered for output stream 0:1.` |
| 完整 5709 视频载荷翻转（off 9000，1B） | 26 | 25 | 0 | 1 | `[hevc @ …] The cu_qp_delta -47 is outside the valid range [-26, 25].` |

- 正常完整件只输出 0 行或仅已知时间戳告警，不触发未识别行 → 严格规则不误杀。
- 旧 4831 与 `test-insert-raw` 的未识别行都是 ffmpeg error 级别、且语义上确实是解码/码流问题（HEVC QP 越界、Opus 帧解码失败），属于旧关键词表的漏判，不是正常件被误杀。
- 实测范围内未发现旧 ffmpeg 在 `-v error` 下输出“无关键词但非错误”的行。`-v error` 以下级别（warning/info）的文本本工具收不到，见 §7。

## 7. 自动化测试统计

最终全量运行（`go test -count=1 -json -timeout 20m ./...`，日志在 `%TEMP%\cv_strict_qa\full-test-2.jsonl`）：

- **exit 0**；包 `clipvalidate` elapsed **175.18 s**。
- 顶层测试 **25 pass / 0 fail / 0 skip**；子测试 **147 pass / 0 fail / 0 skip**；合计 **172 pass**。
- 前一轮全量运行曾出现 1 个测试辅助函数失败：`lastTopLevelBox` 对“恰好结束于 EOF”的完整件返回空类型（旧实现只处理越界末尾）。修正该测试辅助函数后重跑，上述最终全量为全绿。该失败属测试代码问题，不影响已构建二进制。
- `go test -count=1 -short ./...`：exit 0，0.650 s（仅纯单元/假 runner；真实二进制测试按设计 skip）。

| 测试（子测试数） | 验证内容 |
|---|---|
| `TestParseTopLevelBoxes`（25） | 32/64-bit/`size==0`、空 free、缺 ftyp/moov/moof-or-mdat、截断头、非法 size、越界、翻转 size/类型/载荷字节、moov 头截断、空文件 |
| `TestParseTopLevelBoxesFromFile` / `…DoesNotOverrun` | os.File 路径；超大 size 立即停止且只报 1 条越界 |
| `TestParseTopLevelBoxesMdatTailSlack`（10） | 显式 slack 0 拒绝 4 字节短缺；slack 4 接受 1/4 字节、拒绝 5 字节与 slack 3；末 box 非 mdat（moov/free）不适用；64-bit mdat 同样适用；容忍后仍检查必需 box |
| `TestParseFFProbeRealShape` / `…FlexibleValues`（14） | 真实 ffprobe 形状；N/A/缺省/空/null/数值/负帧数/空 streams/仅第一流；空输出/垃圾/非数值/错误类型报错 |
| `TestClassifyFFmpegStderr`（23） | 7 个已知解码关键词逐一命中；已知时间戳告警只计 dts（含仅短语、大小写、同行含解码关键词仍只计 dts）；`Non-monotonous` 连字符写法现计未识别错误；Opus / cu_qp_delta / partial-file 未识别行计错；单行多关键词只计一次；CRLF；混合真实 stderr |
| `TestFileSHA256`（3） | 空/"abc"/多字节、字节数、小写 64 hex |
| `TestRunValidExactJSON` | stdout 逐字符等于期望 JSON（字段/顺序/数值/`reasons":[]`）、stderr 空、exit 0、25 条 dts 不计错 |
| `TestRunUsageErrors`（15） | 无参、空/缺值、未知参数、位置参数、`-min-duration` 负/NaN/Inf/非数值、`-mdat-tail-slack` 负/非整数、`-h`/`-help`：exit 1、stdout 空、不调用工具 |
| `TestDefaultMdatTailSlackIsStrict` | 回归守卫：默认值常量必须为 0 |
| `TestHelpDocumentsStrictRules` | help 写明 `default 0 = strict ISO BMFF`、正式证据流程不得传 slack、分类规则与未识别行处理；不调用外部工具 |
| `TestRunVerdicts`（18） | baseline valid；dts 仅警告；已知解码错误；未识别 stderr 行（2 行 Opus → decode=2、两条 reason）；已知+未知混合（decode=2、unknown=1）；含解码关键词的已知时间戳告警仍 valid；duration/min-duration 边界；duration N/A/0；ffprobe 非 0/非法 JSON/无视频流；ffmpeg 非 0（无/有 stderr） |
| `TestRunBoxProblemsInvalidate`（5） | 尾随垃圾、截断 mdat、翻转 size、moov 改名、无 moof/mdat：box_ok=false → invalid，但仍运行工具并报告统计 |
| `TestRunFileProblems`（3） / `TestRunInternalErrors`（2） | 缺文件、目录、空文件：exit 2、精确 sha/size/reasons、不调用工具；ffprobe/ffmpeg 无法启动：exit 1、JSON 含 internal error、stderr 诊断、保留已得统计 |
| `TestRunToolArguments` | ffprobe/ffmpeg 可执行名与参数逐项等于规定命令；不含 `-fps_mode`/`-vsync` |
| `TestDefaultToolPathResolution` / `TestRunDefaultTools` | 从 `probe/clipvalidate` 向上解析到 `.tools`；不传工具参数时真实调用失败为结构化 invalid 而非 internal error |
| `TestRunMdatTailSlack`（6） | 完整件默认接受；默认严格拒绝 4 字节截断件；显式 slack 4 放行；slack 3/0 拒绝；末 box 为 moov 时 slack 4 不适用 |
| `TestBinaryLegacyClipsRejectedByDefaultStrict`（6） | 构建产物 + 真实工具 + 旧 6 段：exit 2、stderr 空、单行 JSON、sha/size/duration/frames/video/dts/decode 与 §4.1 一致、reasons 逐条精确（4831 含 3 条） |
| `TestBinaryLegacyClipsExplicitSlackExemption`（2） | 旧 3200/5709 + `-mdat-tail-slack 4`：exit 0、valid、box_ok、decode_errors=0、reasons=[]（书面豁免可用） |
| `TestBinaryCompleteClipsStrictAccepted`（4） | 完整 3200/5709 × {默认, 显式 0}：exit 0、stderr 空、单行 JSON、键集合精确、sha/size/duration/frames/video/dts/valid/box_ok/decode_errors 与 §4.2 一致、`"reasons":[]` |
| `TestBinaryDefaultToolsOutsideRepo` | 以临时目录为 cwd、仅传 `-file` 校验完整 5709：仍 exit 0、valid、decode 0、dts 25（exe 位置解析工具） |
| `TestBinaryBadFiles`（11） | 真实 `test-insert-raw.mp4`（exit 2、136=111+25、83 帧、6 s、sha 精确、3 条 reasons）；空文件；截断（22=11+11）；翻转末 mdat size；追加 5 字节；翻转末尾 64 字节（8 errors）；翻转 moov 16 字节（ffmpeg exit 1 + 1 未识别）；`-min-duration 100`；缺文件；用法错误；帮助文本 |

## 8. 复现命令

```powershell
# 构建（产物已落盘 probe\bin\clip-validate.exe）
.\.tools\go\bin\go.exe -C probe\clipvalidate build -trimpath -o ..\bin\clip-validate.exe .
# 静态检查与全量测试
.\.tools\go\bin\gofmt.exe -l probe\clipvalidate
.\.tools\go\bin\go.exe -C probe\clipvalidate vet ./...
.\.tools\go\bin\go.exe -C probe\clipvalidate test -count=1 -timeout 20m ./...
.\.tools\go\bin\go.exe -C probe\clipvalidate test -count=1 -short ./...

# 旧 6 段默认严格（应 exit 2）
.\probe\bin\clip-validate.exe -file .\probe\cs2\clips\clip_1798425709_ch0.mp4
.\probe\bin\clip-validate.exe -file .\probe\cs2\clips\clip_1798424831_ch0.mp4
# 修复后完整件（应 exit 0）
.\probe\bin\clip-validate.exe -file .\probe\cs2\repair-run\final-verify\clip_1798423200_ch0.mp4
.\probe\bin\clip-validate.exe -file .\probe\cs2\repair-run\accept-B1\clip_1798425709_ch0.mp4
# 显式书面豁免（仅旧件取证复核；正式流程不传）
.\probe\bin\clip-validate.exe -file .\probe\cs2\clips\clip_1798425709_ch0.mp4 -mdat-tail-slack 4
# 已知坏件
.\probe\bin\clip-validate.exe -file .\probe\cs2\test-insert-raw.mp4
```

## 9. 限制与未验证项（必须随结果一并阅读）

1. **不保证发现载荷翻转，校验器不能证明内容未被篡改**：完整 5709 的 `free`、`uuid`、`ftyp` 载荷各翻转 1 字节仍 `valid=true`、exit 0、`decode_errors=0`（§4.5）。完整性必须由调用方保存并比对 `sha256`（与 `manifest.json`/入库基线）；本工具不做期望哈希比对。
2. **其余 4 段完整件未验证**：当前工作区只有 3200（final-verify/accept-A*）与 5709（accept-B*）的修复后完整件。3383/4831/5013/5466 的完整件待正式 evidence-run 重抓后用**默认严格 0** 复验。特别是旧 4831 的 `cu_qp_delta -80` 越界行（error 级别）若在完整件中仍出现，严格分类会判 `decode_errors=1` → invalid；本工具没有 stderr 豁免开关，需由 lead/sdprobe 决定是修源/重抓、书面裁定还是调整分类白名单，不应静默放过。
3. **ffmpeg 分类只覆盖 `-v error` 级别**：已知关键词 + 任何未识别非空行从严计错；ffmpeg 吞掉或降级到 warning 的损坏不会出现在 stderr，无法计入；ffmpeg 非 0 退出仍判 invalid。任何新的/环境相关的 error 级输出都会被从严计为 `decode_errors`（这是有意的保守策略）。
4. **只容忍两条时间戳告警短语**（`non monotonically increasing dts`、`Application provided invalid`）；`Non-monotonous DTS ...` 连字符写法现按未识别错误计错。dts 告警按设计不影响 valid。
5. **无超时、无文件锁**：每段约 60 s 的 3K HEVC 实测约 8–23 s（ffprobe `-count_frames` + ffmpeg 全解码），长片段线性增长；校验期间文件被并发改写时哈希/box/解码可能对应不同版本，调用方应先写临时文件再原子改名。
6. `frames` 仅作信息字段，不在 `valid` 公式中；ffprobe 报 0 帧但 duration>0 时仍可能 valid。ffprobe 的 stderr 未做逐行分类（仅非 0 退出/JSON 解析/无视频流判 invalid）。
7. 只在 Windows + 本仓库工具链（ffmpeg 2018、ffprobe 2023）上验证；默认工具路径为 Windows `win32-x64` 布局，其他平台需显式传 `-ffmpeg`/`-ffprobe`；未做跨平台、多机型固件、浸泡或并发验证。未访问摄像头，未做证据业务归属（事件/索引匹配）判断。
8. 旧 6 段是已知截断件，原样保留未删；正式 evidence-run 重抓件将取代它们。不要把旧件的“invalid”误读为相机原片损坏——根因在旧 sdprobe 的截断写出，已修复。
