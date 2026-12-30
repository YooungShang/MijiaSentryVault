# G1 验证记录（进行中）

> **公开整理说明（2026-12-30）**：本文中的设备标识、事件/片段 ID 与精确时间已替换为合成或脱敏值；SHA-256、大小、时长等不可逆技术元数据保留。真实录像、日志与运行产物不在公开仓库内。

- 日期：2026-12-28（Asia/Shanghai）
- 设备：`xiaomi.camera.093ac1`（MJSXJ38CM），DID `1000000001`，名称“小米智能4G摄像机 3”，region `cn`，online=true
- 账号：专用小号（经二维码登录确认；不记录凭据）
- 会话：`probe/g1/data/session.json`（QR 登录后由 homebridge-xiaomi-camera 客户端导出为 camwatch 兼容格式；cUserId/serviceToken/ssecurity 均非空；不记录值）
- 登录路径结论：
  - camwatch Go 密码登录（手机号/小米 ID）→ `70016`（未到短信验证）
  - 浏览器 `userId + passToken + deviceId` → `serviceLink` 仍 `70016`/API `401`，放弃
  - homebridge-xiaomi-camera Node 密码登录 → `70016`
  - **扫码登录（homebridge `startQrLogin`）→ 成功**；`listdevices` 用该会话成功列出设备
- G1 启动时间：2026-12-28 22:22:40 +08:00
- 配置：`log_only: true`、`poll_interval: 45s`、`telegram.bot_enabled: false`
- 启动后首轮 `eventlist` 返回（均为 2026-12-28 晚间，来源可能为此前布置/真实事件，待确认）：
  - 6 条 `PeopleMotion` 事件，`fileId` 分别为 `600000000000000006`、`600000000000000005`、`600000000000000004`、`600000000000000003`、`600000000000000002`、`600000000000000001`
  - 事件时间约 10:00:14–10:42:21（+08:00）；日志字段：`type`、`fileId`、`time`
- 待完成：现场布置 2–3 次异动（间隔 >2 分钟），确认 90 s 内置 defer 后出现新的 `new event` 日志；记录时延/限流/错误。
- 备注：camwatch 对新事件 age<90s 有内置 defer，日志出现时间不能当作真实云端检出时延。若启动即见 6 条 PeopleMotion 并非自己布置，则需重估事件频率假设（1–2 个月一次）。

## G1 判定：通过（2026-12-28）

- 用户确认上述 6 条 `PeopleMotion` 均为自己布置的异动；`eventlist` 对 093ac1 返回了 6 条事件，字段 `type`、`fileId`、`time` 齐全。
- 结论：**程序化事件列表可行**（G1 通过）。真实云端检出时延未测（首次轮询拿到的是数小时前历史事件；camwatch 有 90s defer）；登录用 QR 会话，稳定；后续需要另测 10s 轮询的限流与实际时延。

## G2 首次尝试：camwatch 自动下载失败（vendor 4 / CS2）

- 尝试时间：2026-12-28 22:30:58 +08:00
- 配置：`camwatch-fetch.yaml`（log_only=false，本地通知 `CAMWATCH_LOCAL_NOTIFY=1`，keep_clips=true，10s 轮询，新 DB `fetch.db`，ffmpeg 指到 `.tools/ffbin/.../ffmpeg.exe`）。
- 过程：首轮识别 6 条事件，立刻对最新事件 `fileId=600000000000000006` 发起 `RequestClip`。
- 结果：约 5–6 秒后报错：
  ```
  capture err="p2p open: miss: expected MTP vendor 6, got 4"
  ```
  之后每 10s 重试同一事件，均同一错误；已 Ctrl+C 停止。
- 判定：**camwatch 探针无法下载本机 SD 片段**，因为 camwatch 只实现 MISS vendor 6（MTP），而本机 `miss_get_vendor` 返回 **vendor 4（CS2）**。
- 未产生任何片段（out_dir 为空）；未写入正式证据。
- 这不等同于“A 绝对不可行”，但说明：
  - 按当前 5–7 人日的 camwatch 探针路线，G2/G3 未通过；
  - A 若要继续，需另做 **CS2 云端信令 + P2P + SD 回放/RDT 文件下载** 的自研适配（或找到支持该机型的现成工具），工作量和不确定性显著上升，超出原 Phase 0 范围。
  - B（直播预缓存）另有线索：`teadi0220/go2rtc` fork 与 MiBeeNvr 声称支持 Xiaomi CS2 云端中继远程直播（非局域网），但是否支持 093ac1、是否支持 SD 回放尚未验证；它们不直接解决“拉这几个历史片段”。

## 下一步选项

1. 停下并换机：选带 RTSP/ONVIF 的摄像头 + 标准 NVR/云备；或接受只用米家 App 人工导出。
2. 另立 CS2 适配器课题：先验证 `teadi0220/go2rtc` fork 能否远程拉到本机直播（验证 CS2 云端可达），再评估把 SD 回放命令接入的工作量；不确定性高，需重新估算。
3. 手动兜底：在米家 App 里手动导出这 6 段，作为内容核对/人工保全，不算后端自动下载通过。

**场景选择：选 2（另立 CS2 适配器课题）。**

## CS2 适配器课题 — 远程直播已打通（2026-12-28 22:45–22:47）

- 构建 `teadi0220/go2rtc` fork（`probe/go2rtc-cs2`，产物 `probe/bin/go2rtc-cs2.exe`，go1.26.12，CGO off）。
- 用 QR 登录会话中的 `userId + passToken` 配置 `probe/cs2/go2rtc.yaml`（不回显 token）。
- 初测：fork 默认使用国际 relay `47.236.156.107`，CS2 云端握手在 “timeout waiting for 0x40 NAT-punch info” 失败（约 11 s）。原因：本机 `p2p_id` 为 `XMCN-000000-XXXXX`，属中国区，默认 relay 池是国际的。
- 从 `miss_get_vendor` 返回的 `vendor_params.init_string` 用 PR #2631 的 `DecodeInitString` 算法解出 CN relay 池：`42.157.163.87,110.43.39.78,110.43.68.124`。
- 将 stream URL 加上 `relay=42.157.163.87,110.43.39.78,110.43.68.124` 后重启；用 ffmpeg 从 `rtsp://127.0.0.1:8554/cam_live_sd` 拉 8 秒：
  - **成功**，`ffmpeg exit=0`，输出 `probe/cs2/live-test.ts` 约 50 KB；
  - 视频 HEVC Main 640×360 @15 fps，音频 Opus 48 kHz stereo（SD 子码流）。
- 结论：**该机型的 CS2 云端中继远程直播在 PC 本地环境可达**；B 路线的“远程取流”技术前提已初步成立。但：
  - 仍不是“下载历史 SD 片段”：fork 的 miss client 只有直播实现，`0x10D/0x10E` 仅定义常量，无回放/ RDT 实现；
  - `teadi0220/go2rtc` fork 是个人项目（文档自述 i2 区域 WIP），093ac1 属未验证机型；需要继续评估稳定性/长连/App 抢占；
  - 4G 持续流成本问题不变（B 仅警戒窗口/预算内可行）。
- 下一步：研究并尝试在 CS2 连接上实现 SD 回放请求（0x10D）与 SD 索引/RDT 文件拉取；参考 `xiaomi-camera-viewer` 的 CS2 回放/RDT 代码与 issue #6 的方言差异；若无法在合理时间内拿到这 6 段，回到换机/人工导出。
