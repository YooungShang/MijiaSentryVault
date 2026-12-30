# G2/G3 实测记录：CS2 云端中继拉取 6 段历史 SD 片段（成功）

> **公开整理说明（2026-12-30）**：本文中的设备标识、事件/片段 ID 与精确时间已替换为合成或脱敏值；SHA-256、大小、时长等不可逆技术元数据保留。真实录像、日志与运行产物不在公开仓库内。

> **2026-12-29 晚勘误**：本文记录的 `probe/cs2/clips/` 6 段是旧 `sdprobe` 丢掉末尾 4 字节的**截断历史件**（例如 5,176,507 对完整件 5,176,511）；在严格校验器默认 `-mdat-tail-slack 0` 下现判 **invalid**（`box_ok=false`，末 `mdat` 声明长度超出文件末尾 4 字节），已被 `probe/cs2/evidence-run/` 的 7 段完整重抓件取代。**正式证据以 [evidence-run/README.md](./evidence-run/README.md) 为准**。旧 6 段与 `clips/manifest.json` 均保留原位未删，其字节数/SHA-256 是截断件的记录；根因与修复见 [repair-notes.md](./repair-notes.md)。以下正文保留原样，作为当时的实测记录。

日期：2026-12-29（Asia/Shanghai）
设备：xiaomi.camera.093ac1，DID 1000000001，region cn，vendor 4（CS2），p2p_id XMCN-000000-XXXXX
结论：**通过（探针级）**。6 条人工布置的事件均成功从摄像头 SD 卡经 CS2 云端中继下载为原始 MP4，并完成 ffprobe 时长/帧数检查与 ffmpeg 全解码（0 个解码错误）。

## 路径与改动

1. 参考 `xiaomi-camera-viewer`（MIT）的 `recordings`（目录/文件请求格式）、`rdt`（RDT 通道 1 流重组）与 `stream` 的抓取回退逻辑。
2. 在 `teadi0220/go2rtc` fork（`probe/go2rtc-cs2`）上：
   - `pkg/xiaomi/miss/cs2/conn.go`：移植 viewer 的 channel-1 raw tap + ACK（不消费的通道），新增 `WriteChannel`/`marshalData`；
   - `pkg/xiaomi/miss/client.go`：新增 `SendRaw`、`SendRDT`、`DecodeRDT`、`Tap/TapLost/TapSeen`；
   - 新增 `pkg/xiaomi/recordings`（viewer 的请求/解析代码）与 `pkg/xiaomi/sd`（RDT 重组 + 最小抓取会话）；
   - 新增 `cmd/sdprobe`：从 `probe/g1/data/session.json` 读取 userId/passToken（不打印），经 `miss_get_vendor` 取得 vendor 4/p2p_id，直连 CN relay（`42.157.163.87,110.43.39.78,110.43.68.124`），然后读 SD 目录或抓取 MP4。
3. 针对本机发现并修复的两个问题：
   - **CN relay**：fork 默认 `47.236.156.107` 是国内不可用的国际池（握手 `timeout waiting for 0x40 NAT-punch info`）；用 `init_string` 解码得到 `42.157.163.87,110.43.39.78,110.43.68.124`，并设置 `relay` URL 参数；
   - **RDT 重复帧**：文件传输中段会在 seq 120 与 121 之间插入两个重复的 `seq=0` channel-1 块（各 1024 字节），按原始顺序推入会破坏 RDT 分帧；`sd/rdt.go` 丢弃首个之后的 `seq=0` 块（并保留坏长度时的重同步兜底）。修复后一次抓取约 11–21 秒（偶发 65 秒，需重试）。
4. 工作区里没有生产级代码质量承诺：这些是探针/研究代码，尚未做稳定性、并发、错误恢复和多机型抽象；`sdprobe` 的 `-relay` 默认值仅对当前 CN relay 池有效。

## 6 段结果

事件时间 = 米家云 eventlist 返回的 `peopleMotion` 时间（+08:00）；clip start = SD 目录里的真实片起始秒（索引见 `sd-index-ch0.json`）；文件位于 `probe/cs2/clips/`，清单见 `clips/manifest.json`。

| 事件时间 (+08) | 事件 Unix | 命中片段起始 (+08) | 片段起始 Unix | 文件 | 大小 (bytes) | 时长 (s) | 视频 | 解码帧 | 解码错误 | DTS 警告 | SHA-256 |
|---|---:|---|---:|---|---:|---:|---|---:|---:|---:|---|
| 10:00:14 | 1798423214 | 10:00:00 | 1798423200 | clip_1798423200_ch0.mp4 | 5,176,507 | 60.93 | HEVC 2880×1620 | 881 | 0 | 0 | `699724385b0bf1fcb3ffc68e10702d14508fe7399d51e895a1b11e4f6fbf4284` |
| 10:03:42 | 1798423422 | 10:03:03 | 1798423383 | clip_1798423383_ch0.mp4 | 5,316,174 | 59.53 | HEVC 2880×1620 | 756 | 0 | 0 | `eeddf56c672d3195da4631641a2941097a26d0b9cb9d962797ddd8d58009efdb` |
| 10:27:25 | 1798424845 | 10:27:11 | 1798424831 | clip_1798424831_ch0.mp4 | 6,895,042 | 61.72 | HEVC 2880×1620 | 799 | 0 | 0 | `32d1d8256cc1aa75aacbd739b8d98dce303bf2e2d976974cbf8c1731edc669d9` |
| 10:30:42 | 1798425042 | 10:30:13 | 1798425013 | clip_1798425013_ch0.mp4 | 9,357,040 | 60.93 | HEVC 2880×1620 | 1184 | 0 | 0 | `57fdb42c4c54a6fb27c5c7d9168151595c1cd1a8f41f0dbf0f65609dd44718b8` |
| 10:38:41 | 1798425521 | 10:37:46 | 1798425466 | clip_1798425466_ch0.mp4 | 8,082,043 | 59.75 | HEVC 2880×1620 | 983 | 0 | 136 | `d48f9990be3e3aa29cdbfdcb106d284a5e0a97f9df6266d996e59feaa9dcb3b1` |
| 10:42:21 | 1798425741 | 10:41:49 | 1798425709 | clip_1798425709_ch0.mp4 | 3,747,021 | 62.88 | HEVC 2880×1620 | 959 | 0 | 25 | `d2e3086edd76d8fceb950f546668bb031304d8d3ca36891541bc1d50caf019d3` |

验证方式：
- `ffprobe -count_frames` 输出时长、帧数、编码、分辨率；
- `ffmpeg -hide_banner -v error -i <file> -f null -` 全解码；统计 `Invalid NAL/Error splitting/Could not find ref/Error parsing` 为 0；
- `Get-FileHash -Algorithm SHA256`；
- DTS 警告来自 ffmpeg 的 `non monotonically increasing dts`（fMP4 分片时间戳），不影响解码；6 段中 2 段有该警告，保留原件并记录；后续可 remux/重写时间戳生成派生件，不覆盖原件。

## 质量说明 / 注意点

- 首次抓取中：
  - `1798423383` 第一次只有 5,284,070 bytes 且 moov 后盒结构损坏，重抓后 5,316,174 bytes 正常；
  - `1798424831` 第一次 6,895,042 bytes 有 4 处解码错误，重抓后大小相同但哈希不同、0 解码错误；
  - 说明云端中继 UDP 偶发丢包/重复会导致不完整或损坏，**生产必须每次抓取后校验并自动重试/重抓**（与方案里的“下载后校验、PARTIAL/重试”一致）。
- 首次成功抓取约 12–20 秒/段；一次 65 秒（等待 60s 后回退）后重抓成功。
- 单 P2P 会话：本过程只运行一个 sdprobe；没有与米家 App 直播并发测试（应保持串行）。
- 这不是“自动化事件触发”：sdprobe 目前是手动指定 clip start 的探针；事件→目录匹配→抓取→校验的调度尚未产品化。
- 仍属逆向/非官方链路，随时可能因固件/云端变更失效；未验证长时间稳定性、多段并发、重试上限、不同固件/机型。
- 流量：每段 3.7–9.4 MB（3K HEVC，约 60s），A 路线的单事件成本可接受（本场景 6 段合计约 38.6 MB）。B 的持续直播流量问题不变。

## 结论

- **G2/G3（历史 SD 片段经 CS2 云端中继下载）：通过（探针级）**。
- **A 路线技术可行性由“黄/待验证”上调为“已打通单次链路”**；仍不是生产就绪。
- **B 路线**也已有远程直播（640×360@15fps）验证；但经济性/条款/稳定性约束不变。
- 下一步：把 sdprobe 的目录→事件匹配→抓取→校验→重试→manifest 做成适配器服务的最小闭环（含自动重试与失败隔离），再进行多事件/浸泡测试；同时评估是否需要与现有后端（认证/队列/存储/告警）集成。
