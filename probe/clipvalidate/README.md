# clip-validate

> **公开整理说明（2026-12-30）**：本文中的真实片段文件名/标识与时间已替换为合成值；SHA-256、大小、时长等不可逆技术元数据保留。真实录像不在公开仓库内。

独立片段校验 CLI（Go，仅标准库，`CGO_ENABLED=0`），供 evidence-agent 在落盘/入库前校验单个 MP4 片段。
模块自包含：不依赖仓库其他源码，只调用随仓库工具链提供的 ffmpeg / ffprobe。

## 构建

在仓库根目录（`D:\AiProject\MijiaSentryVault`）：

```powershell
.\.tools\go\bin\go.exe -C probe\clipvalidate build -trimpath -o ..\bin\clip-validate.exe .
```

等价写法（先进入 `probe\clipvalidate`；注意此时到仓库根是 `..\..`）：

```powershell
cd probe\clipvalidate
..\..\.tools\go\bin\go.exe build -trimpath -o ..\bin\clip-validate.exe .
```

- 工具链：`go1.26.12 windows/amd64`，`CGO_ENABLED=0`，`GOTOOLCHAIN=local`。
- 产物：`probe\bin\clip-validate.exe`。
- 默认 ffmpeg（2018 构建，`N-92722-gf22fcd4483`）与 ffprobe（2023-02-13）：
  - `.tools\ffbin\node_modules\@ffmpeg-installer\win32-x64\ffmpeg.exe`
  - `.tools\ffbin\node_modules\@ffprobe-installer\win32-x64\ffprobe.exe`

## 用法

```
clip-validate -file <mp4> [-ffmpeg <path>] [-ffprobe <path>] [-min-duration <sec>] [-mdat-tail-slack <bytes>]
```

| 参数 | 默认 | 说明 |
|---|---|---|
| `-file` | （必填） | 待校验 MP4 路径 |
| `-ffmpeg` | 见上 | 显式路径按当前工作目录解析；缺省时自动定位 |
| `-ffprobe` | 见上 | 同上 |
| `-min-duration` | `1` | 最短可接受时长（秒；有限数且 ≥ 0） |
| `-mdat-tail-slack` | `0` | 严格 ISO BMFF 边界。仅允许**最后一个顶层 mdat** 的声明长度比文件多出的最大字节数；非 0 只用于显式书面豁免（旧件取证复核），**正式证据流程不传**（见下） |

默认工具路径解析顺序：当前目录 → 当前目录的祖先（≤8 层）→ 可执行文件所在目录的祖先（≤3 层，足以让 `probe\bin\clip-validate.exe` 找到仓库根的 `.tools`）。因此从仓库任意子目录或仓库外目录调用都能工作。

### 退出码与输出通道

| 退出码 | 含义 | stdout |
|---|---|---|
| 0 | `valid=true` | 单个 JSON 对象（一行） |
| 2 | `valid=false`（片段/文件问题） | 单个 JSON 对象（一行） |
| 1 | 用法错误（缺 `-file`、未知参数、非法值、`-h`） | 空 |
| 1 | 内部/环境错误（工具无法启动、哈希读取失败等） | 单个 JSON（`valid=false`，`reasons` 含 `internal error: ...`） |

- stdout 永远只有结果 JSON（或用法错误时为空），ffmpeg/ffprobe 的 stdout/stderr 都被捕获，不会泄漏到本工具 stdout。
- 日志/诊断只写 stderr；正常校验（valid 或 invalid）不写 stderr。
- `-h`/`-help` 打印用法到 stderr 并以 1 退出（0 仅表示 valid）。

### 输出 JSON（字段名与顺序固定）

```json
{"valid":true,"sha256":"<64位小写hex>","size":3747021,"duration_sec":62.88,"frames":959,"video":{"codec":"hevc","width":2880,"height":1620},"decode_errors":0,"dts_warnings":25,"box_ok":true,"reasons":[]}
```

- `video` 恒为对象；无视频流时为 `{"codec":"","width":0,"height":0}`。
- `reasons` 恒为数组；valid 时为 `[]`，invalid 时逐条说明原因（`file ...` / `box: ...` / `ffprobe ...` / `ffmpeg ...` / `duration ...`）。
- `duration_sec` 取 ffprobe `format.duration` 原值（JSON 数字）；`frames` 取第一条视频流 `nb_read_frames`（`-count_frames` 实际解码帧数；`N/A`/缺省/空为 0）。
- `sha256` 为全文件 SHA-256 小写 hex；文件不存在时为 `""`。

## 校验规则

1. **文件**：必须存在且为普通文件、非空；否则 invalid（`file not found` / `not a regular file` / `file is empty`），不再调用外部工具。
2. **全文件 SHA-256 与 size**：流式计算；`size` 为实际哈希读取的字节数。
3. **顶层 box**：从偏移 0 按大端 size 逐个解析（ISO/IEC 14496-12）：
   - `size32 ≥ 8`：按 size32 前进；
   - `size32 == 1`：读取 64-bit largesize（须 ≥ 16）；
   - `size32 == 0`：该 box 延伸到文件末尾并结束解析；
   - `size32 ∈ {2..7}`、size 超出文件、64-bit largesize 非法、末尾不足 8 字节（或 size==1 不足 16 字节）→ 记 `box: ...` 问题，`box_ok=false`；
   - 要求出现过 `ftyp`、`moov`，且至少一个 `moof` 或 `mdat`（读取到 box 头即算"出现"）；缺失 → `box_ok=false`。
4. **ffprobe**（参数固定，兼容旧/新构建，不使用 `-fps_mode` 等新参数）：
   ```
   -v error -count_frames -select_streams v:0
   -show_entries stream=codec_name,width,height,avg_frame_rate,nb_read_frames
   -show_entries format=duration,size -of json <file>
   ```
   退出非 0、输出非法 JSON、或 `streams` 为空/缺省 → 无视频流或 `probeOK=false`，记 reason。
5. **ffmpeg 全解码**：`-hide_banner -v error -i <file> -f null -`，捕获 stderr 后**逐行分类**（忽略大小写与首尾空白；空行不计；每行只归入一类，按以下顺序判定）：
   - **已知时间戳告警**：行内含 `non monotonically increasing dts` 或 `Application provided invalid` → 只计入 `dts_warnings`，不计入 `decode_errors`，不影响 `valid`（即使同一行还出现解码关键词）；
   - **已知解码/NAL/容器错误**：行内含以下任一子串 → 计入 `decode_errors`：`Invalid NAL`、`Error splitting`、`Could not find ref`、`Error parsing`、`Invalid data found`、`corrupt`、`Header missing`；
   - **其他未被识别的非空 stderr 行**：按从严原则计入 `decode_errors`，并在 `reasons` 追加 `ffmpeg reported N unrecognised stderr line(s) treated as decode errors`。
   - 实测依据（2026-12-29）：修复后的 sdprobe 完整件（`repair-run/final-verify/3200`、`repair-run/accept-B1/5709`）的 `-v error` 输出分别为 0 行与 25 行已知时间戳告警，无未知行，严格规则不误杀。旧件 `clip_1798424831` 的 1 行 `The cu_qp_delta -80 is outside the valid range [-26, 25].`、截断件的 11 行 `... partial file`、`test-insert-raw.mp4` 的 25 行 `[opus ...] Error decoding a SILK/Opus frame.` 都不在原 7 个关键词内，现按从严计入 `decode_errors`。
6. **判定**：
   ```
   valid = box_ok && ffprobeOK && hasVideo && ffmpegOK && duration_sec > 0
           && duration_sec >= min_duration && decode_errors == 0
   ```
   其中 `ffmpegOK` 表示 ffmpeg 进程退出码为 0；`decode_errors` 包含已知关键词行与未识别的非空 stderr 行（从严）。ffmpeg 非 0 退出即便 stderr 为空也判 invalid。

### `-mdat-tail-slack`（默认 0，严格口径）

- **默认 `0`：严格 ISO BMFF 边界**。最后一个顶层 mdat 声明长度超出文件即 `box_ok=false` → `valid=false`、退出码 2。
- 背景（已定位并修复）：`probe/cs2/clips/` 保留的旧 6 段均由旧 sdprobe 产出，末尾 mdat 声明长度比文件实际多恰好 4 字节（旧代码按 want 截断丢了 4 字节，是**截断件**，不是相机封装约定）。sdprobe 修复后新抓完整件（如 `repair-run/final-verify/clip_1798423200_ch0.mp4` 5,176,511 字节、`repair-run/accept-B1/clip_1798425709_ch0.mp4` 3,747,025 字节）在默认严格 0 下 `valid=true`、`box_ok=true`、`decode_errors=0`。
- 旧 6 段原样保留（不删不改），默认严格模式全部拒收（exit 2）；正式 evidence-run 会重抓并替代。
- `-mdat-tail-slack <n>`（n>0）仅保留给**显式书面豁免**场景（例如对保留旧件做取证复核）：仅当越界的是文件中最后一个顶层 box、类型为 `mdat`、越界量在 1..n 字节内时接受该边界。**正式证据流程不得传该参数**。旧件 `clip_1798424831` 另有 1 行未识别的 ffmpeg 错误行（cu_qp_delta 越界），即使传 `4` 放行 box，仍会因 `decode_errors=1` 判 invalid。

完整测试证据与抽检矩阵见 `probe/cs2/validation-test-report.md`。

## 测试

```powershell
.\.tools\go\bin\go.exe -C probe\clipvalidate vet ./...
.\.tools\go\bin\go.exe -C probe\clipvalidate test -count=1 ./...   # 含真实片段/修复后完整件，约 5 分钟
.\.tools\go\bin\go.exe -C probe\clipvalidate test -short ./...     # 仅纯单元/假 runner，<1s
```

| 文件 | 覆盖 |
|---|---|
| `box_test.go` | 顶层 box 解析：32/64-bit/到末尾 size、截断头、越界、非法 size、缺 ftyp/moov/moof-or-mdat、翻转 size 字节/类型字节/载荷字节、显式 slack 容忍边界与拒绝条件 |
| `validate_test.go` | ffprobe JSON 解析（真实输出形状、N/A/缺省/数值/空流/非法 JSON）、ffmpeg stderr 逐行分类（已知时间戳告警只计 dts、已知错误关键词、Opus/cu_qp_delta/partial-file 等未识别行从严计错、单行只计一次、CRLF、真实混合样例）、SHA-256 |
| `main_test.go` | `run()`：精确 JSON 输出与键集合、退出码 0/2/1、用法错误、帮助文本写明默认严格 0 与分类规则、全部判定分支（box/ffprobe/无视频流/duration/min-duration/已知解码错误/未识别 stderr 行/dts 容忍/ffmpeg 非 0）、文件问题、内部错误、工具参数逐项断言、默认工具解析、默认拒绝 4 字节截断件与显式 slack 4 豁免 |
| `binary_test.go` | 构建产物 `probe\bin\clip-validate.exe` + 真实 ffmpeg/ffprobe：旧 6 段默认严格模式全部 invalid/exit 2（reasons 精确到 4 字节越界；4831 另含 1 行未识别解码错误）；显式 `-mdat-tail-slack 4` 豁免（3200/5709）；修复后完整件 3200/5709 默认与显式 0 均 valid/exit 0/box_ok/decode_errors=0；仓库外 cwd；坏件（`test-insert-raw.mp4` decode_errors=136 含 25 行 Opus 未识别、空文件、截断 22 含 11 行 partial-file、翻转 mdat size、追加 5 字节、翻转末尾 64 字节、翻转 moov 16 字节、min-duration、缺文件、用法错误、帮助文本） |

真实二进制测试在 `-short`、或二进制/工具/片段缺失时自动 skip；对 `probe/cs2/clips` 只读，所有破坏性样本都在系统临时目录生成。

## 已知限制

- **载荷翻转不保证被发现**：校验只基于 box 边界 + ffprobe 退出/字段 + ffmpeg stderr 分类。此前对 `clip_1798425709` 副本做偏移 8000 起 4096 字节、偏移 9000 起 1 字节、偏移 1500000 起 64 字节的取反，`decode_errors` 仍为 0、结果 `valid=true`（仅 `sha256` 改变）；只有翻转末尾 64 字节（decode_errors=8）、翻转 moov 内 16 字节（ffmpeg exit 1 + 1 行未识别错误）或翻转末 mdat size 字段（box_ok=false）才被判 invalid。**完整性依赖调用方把 `sha256` 与外部基线（`manifest.json`/入库记录）比对**；本工具不做期望哈希比对。校验器**不能证明内容未被篡改**。
- 解码错误来自 ffmpeg `-v error` 级别的 stderr 逐行分类：已知关键词 + 任何未识别的非空行（从严）。ffmpeg 吞掉/降级到 warning 的损坏仍不会出现在 stderr 中；ffmpeg 非 0 退出仍会判 invalid。
- 只容忍两条已知时间戳告警短语：`non monotonically increasing dts`、`Application provided invalid`；`Non-monotonous DTS ...`（连字符写法）不再被当作 dts 警告，而是按未识别行计入 `decode_errors`（从严）。
- `frames` 仅作信息字段，不在 `valid` 公式中；ffprobe 报 0 帧但 duration>0 时仍可能 valid。
- 未设超时；一段约 60 秒的 3K HEVC 片段实测约 8–13 秒（ffprobe `-count_frames` + ffmpeg 全解码），长片段线性增长。
- 校验期间文件若被并发修改，哈希/box/解码可能对应不同版本；工具不做文件锁。外部并发写入时应先写临时文件再原子改名。
- 修复后完整件目前只实测了 3200（`repair-run/final-verify`）与 5709（`repair-run/accept-B1`）；其余 4 条（3383/4831/5013/5466）的完整件尚待正式 evidence-run 重抓后复验。旧件 4831 出现 1 行 `cu_qp_delta` 越界错误，重抓的完整件是否仍输出该行需在正式复验时确认。
- 默认工具路径为 Windows 布局（`win32-x64`）；其他平台需显式传 `-ffmpeg`/`-ffprobe`。
- 仅在 Windows + 本仓库工具链上验证；未做跨平台/多机型固件验证。
