# 第三方组件与许可说明

本仓库根目录的 `LICENSE`（MIT）覆盖本项目作者原创的部分：`docs/`、`probe/clipvalidate`、`probe/authdebug`、`probe/g1` 与 `probe/cs2` 下的自研脚本/记录，以及 `probe/go2rtc-cs2` 中本项目新增或修改的代码。下列第三方目录保留其各自的许可证与版权声明，其修改与再分发同样受相应上游许可证约束。

| 仓库内路径 | 上游项目 | 许可证 | 说明 |
|---|---|---|---|
| `probe/camwatch-main` | [mbv/camwatch](https://github.com/mbv/camwatch) | MIT（Copyright (c) 2026 Konstantin Terekhov） | 本地快照加上本项目改动（`cmd/events-export`、`cmd/listdevices`、`cmd/vendorinfo`、认证/配置调整等）。上游于 2026-12-29 添加 MIT LICENSE；快照当时未包含，现已补齐为 `probe/camwatch-main/LICENSE`。 |
| `probe/go2rtc-cs2` | [AlexxIT/go2rtc](https://github.com/AlexxIT/go2rtc)（MIT，Copyright (c) 2022 Alexey Khit）的 [teadi0220 fork](https://github.com/teadi0220/go2rtc) 方向 | MIT | 本项目新增 `cmd/sdprobe`、`cmd/evidence-agent`、`pkg/xiaomi/sd`、`pkg/xiaomi/recordings`，并修改 `pkg/xiaomi/miss` 客户端以支持 CS2 SD 回放/RDT。原 MIT 许可证见 `probe/go2rtc-cs2/LICENSE`，fork 说明见其 `XIAOMI_CS2_RELAY.md`。 |
| `probe/homebridge-xiaomi-camera-main` | [mirkokg/homebridge-xiaomi-camera](https://github.com/mirkokg/homebridge-xiaomi-camera) | MIT | 未修改的登录依赖参考副本（`probe/g1/*.mjs` 引用其 `xiaomi-client-api`）；保留其 `LICENSE` 与 `THIRD_PARTY_NOTICES.md`。 |
| `probe/xiaomi-camera-viewer-main` | [lubos-hnanicek/xiaomi-camera-viewer](https://github.com/lubos-hnanicek/xiaomi-camera-viewer) | MIT（另附 LGPL-2.1、ProggyVector 等第三方声明） | 未修改的 CS2 回放/RDT 参考实现副本；保留其全部 `LICENSE*` 与 `THIRD-PARTY-NOTICES.md`。 |

本项目未包含 Go 工具链、ffmpeg/ffprobe、编译产物（`probe/bin`）或任何真实录像/凭据。
