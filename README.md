# MijiaSentryVault

小米摄像头 3（4G 版，`xiaomi.camera.093ac1`，MISS vendor 4 / CS2）事件触发取证下载后端的调研、探针工具与实测记录。

> **重要声明**：本项目是非官方、非生产、非取证级的研究项目，使用社区逆向的私有协议与云端接口，可能因固件升级或云端接口调整而失效，并涉及服务条款、账号与隐私合规风险。请先阅读 [docs/风险告知.txt](docs/风险告知.txt)。仅用于你自己的设备与合法、获授权的场景。

## 当前状态（探针阶段）

- **G1 通过**：扫码登录后可程序化获取云端事件列表（`eventlist`）。
- **G2/G3 探针级通过**：经 CS2 云端中继、P2P 与 RDT 从摄像头 SD 卡下载历史片段并完成校验。
- **最小闭环已在本机真机跑通**：`events-export → evidence-agent → sdprobe → clip-validate`（7 个事件 7/7 成功，重跑 7/7 复验通过）。详见脱敏后的实测记录。
- 尚未生产化：稳定性、并发、多机型、Linux 构建与长期运行验证等见各记录中的「未验证项」。**不要把它当作可交付的取证系统使用。**

## 仓库结构

| 路径 | 内容 |
|---|---|
| `docs/` | 方案、可行性风险报告、Phase 0 验证手册、风险告知 |
| `probe/clipvalidate/` | 严格 BMFF box 边界 + ffprobe/ffmpeg 解码校验器（Go） |
| `probe/camwatch-main/` | 基于 [mbv/camwatch](https://github.com/mbv/camwatch)（MIT）的事件轮询与导出工具；含本项目新增的 `cmd/events-export`、`cmd/listdevices`、`cmd/vendorinfo` 与认证/配置调整 |
| `probe/go2rtc-cs2/` | go2rtc（MIT）的 CS2 适配分支：`cmd/sdprobe`、`cmd/evidence-agent`、`pkg/xiaomi/sd`、`pkg/xiaomi/recordings` 及 `pkg/xiaomi/miss` 改动 |
| `probe/homebridge-xiaomi-camera-main/` | QR 登录脚本依赖的上游客户端副本（MIT，未修改） |
| `probe/xiaomi-camera-viewer-main/` | CS2 回放 / RDT 参考实现副本（MIT，未修改） |
| `probe/g1/` | G1 登录/探针脚本、配置示例与验证记录 |
| `probe/cs2/` | G2/G3 记录、重试/修复笔记、校验报告、`evidence-run`/`incidents` 的脱敏报告、`deploy/` 运维手册与脚本 |

实测记录：`probe/g1/g1-record.md`、`probe/cs2/g2g3-record.md`、`probe/cs2/repair-notes.md`、`probe/cs2/retry-notes.md`、`probe/cs2/validation-test-report.md`、`probe/cs2/evidence-run/README.md`、`probe/cs2/incidents/20261229-selftest-accidental-run/INCIDENT.md`、`probe/clipvalidate/README.md`。

## 构建与测试

依赖：Go 1.26+；校验器需要 `ffmpeg`/`ffprobe`（仓库不包含二进制；本机曾放在 `.tools/`，该目录被忽略）。Windows PowerShell 脚本按 5.1 兼容编写。

每个子模块分别构建（以下为 Windows 示例，非 Windows 去掉 `.exe`）：

```powershell
New-Item -ItemType Directory -Force probe/bin | Out-Null

Push-Location probe/camwatch-main
go build -o ../bin/events-export.exe ./cmd/events-export
go build -o ../bin/listdevices.exe ./cmd/listdevices
go build -o ../bin/vendorinfo.exe ./cmd/vendorinfo
Pop-Location

Push-Location probe/go2rtc-cs2
go build -o ../bin/sdprobe.exe ./cmd/sdprobe
go build -o ../bin/evidence-agent.exe ./cmd/evidence-agent
Pop-Location

Push-Location probe/clipvalidate
go build -o ../bin/clip-validate.exe .
Pop-Location
```

测试：

```powershell
Push-Location probe/camwatch-main; go test ./cmd/events-export; Pop-Location
Push-Location probe/go2rtc-cs2; go test ./cmd/evidence-agent ./cmd/sdprobe ./pkg/xiaomi/sd; Pop-Location
Push-Location probe/clipvalidate; go test ./...; Pop-Location
```

依赖真实片段文件的校验器测试在文件不存在时会自动 skip——真实录像不在仓库里，这是预期行为。

## 配置与凭据（只在本地保存）

仓库只提供占位模板。复制为被 `.gitignore` 忽略的本地文件后再填写：

```powershell
Copy-Item probe/g1/camwatch-g1.example.yaml   probe/g1/camwatch-g1.yaml
Copy-Item probe/g1/camwatch-fetch.example.yaml probe/g1/camwatch-fetch.yaml
Copy-Item probe/cs2/go2rtc.example.yaml       probe/cs2/go2rtc.yaml
```

- 设备 DID：示例中用 `YOUR_DEVICE_DID`，替换为你自己的设备。
- 登录会话 `probe/g1/data/session.json`：经二维码登录流程生成（见 `probe/g1/qr-login.mjs`、`probe/g1/homebridge-login.mjs` 与 G1 记录）；`probe/g1/token.env`、`session.json`、`go2rtc.yaml`、`camwatch-g1.yaml`、`camwatch-fetch.yaml` 均已被忽略，**不要提交或分享**。
- `sdprobe` 的 `-did` 现在是**必填参数**（不再内置任何设备 DID）。`evidence-agent` 会从 `events.json` 的 `device.did` 读取并传给 `sdprobe`；`device.did` 为空时 agent 在拨号前以退出码 2 终止。
- 手工运行 `sdprobe` 时请显式传入 `-did <DEVICE_DID>` 与 `-session`（默认 `probe/g1/data/session.json`）。

运行/部署流程见 [probe/cs2/deploy/README.md](probe/cs2/deploy/README.md)。

## 隐私、脱敏与仓库不包含的内容

本仓库为公开仓库，已做如下处理：

- **直接标识**：真实设备 DID、小米账号 userId、p2p_id、真实事件 fileId、令牌、登录会话、二维码、数据库与日志全部排除或替换为合成值（DID → `1000000001`；事件 ID → `600000000000000001`…`007`；p2p_id → `XMCN-000000-XXXXX`）。
- **真实片段元数据**：事件/片段的 Unix 时间与 `+08`/UTC 时间统一平移 **-33,018 秒**（日期不变），片段文件名同步改为合成时间戳与合成事件 ID；不可逆的 SHA-256、大小、时长、帧数等校验统计作为技术记录保留。
- **未提交的内容**：`probe/bin/`、`.tools/`、`probe/*.zip`、真实录像与原始流（`probe/cs2/clips/`、`*.mp4`、`*.bin`、`live-test.ts`）、`probe/cs2/repair-run/`、`probe/cs2/evidence-run/` 下除 README 外的全部运行产物、`probe/cs2/evidence-agent-selftest/`、`probe/cs2/incidents/` 的归档子目录、`probe/cs2/deploy/{logs,state,evidence-run}/`、本地配置与会话（`go2rtc.yaml`、`camwatch-g1.yaml`、`camwatch-fetch.yaml`、`token.env`、`session.json`）以及 `events*.json`、`sd-index*.json` 等运行数据。完整规则见 [.gitignore](.gitignore)。
- 因此，记录中提到的 `probe/bin/*.exe`、`probe/cs2/repair-run/...`、真实 `evidence-run/clips/...` 等路径在公开仓库中**不存在**，属于预期的本地运行产物。

## 许可

- 本项目原创部分采用 MIT 许可，见 [LICENSE](LICENSE)。
- 第三方目录保留各自许可证：`probe/camwatch-main`（MIT，上游作者 Konstantin Terekhov）、`probe/go2rtc-cs2`（MIT）、`probe/homebridge-xiaomi-camera-main`（MIT）、`probe/xiaomi-camera-viewer-main`（MIT 及随附的 LGPL 等声明）。详见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。

## 免责声明

本项目按「现状」提供，不附带任何明示或默示担保；不对协议可用性、费用、法律责任、证据效力或任何特定用途作出保证。使用前请自行完成法律/合规评估并遵守小米/米家的用户协议与当地法律。
