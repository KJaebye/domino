# macOS 与 Ubuntu

[返回首页](../README.md) · [使用指南](USAGE.md) · [开发与交付](DELIVERY.md)

## 支持边界

| 能力 | macOS | Ubuntu Desktop / GNOME | Ubuntu Server |
| --- | --- | --- | --- |
| 本机安装、CLI、UI、配置库 | 支持 | 支持 | 支持 |
| 后台服务 | 当前用户 LaunchAgent | systemd | systemd |
| start / stop 系统代理联动 | 当前网络服务 | 当前用户 GNOME 会话 | 明确显示无桌面系统代理 |
| shell on / off / status | Bash / Zsh | Bash / Zsh | Bash / Zsh |
| 可选 TUN | root 原生 LaunchDaemon；真机待验收 | 用户服务 + 网络能力；已做隔离内核验证 | 同 Desktop，无需 GNOME |
| SSH 远程管理已有 Domino | 支持 | 支持 | 支持 |
| 作为一键 SSH 部署目标 | 尚未开放 | 支持 | 支持 |
| 从当前电脑部署下一台 Linux | 支持 | 支持 | 支持 |

内核支持 ARM64 和 x86_64。默认代理端口 `17897`、控制端口 `19091`；均监听回环地址。macOS 服务随用户登录启动，退出登录后停止；Ubuntu 的 systemd 服务随系统启动。

## 安装依赖

### Clash Verge 配置发现

`domino scan` 扫描当前用户，`domino USER@IP scan` 扫描远端登录用户；不会将发起端的配置算入目标机。外部配置捕获或添加到 Domino 后，才计入「Domino 管理」。不要使用 `sudo domino scan` 扫描普通用户的配置。

扫描和捕获支持以下标准目录中的 `clash-verge.yaml` 与 `profiles.yaml` 索引关联的保存配置：

- Clash Verge Rev：macOS 的 `~/Library/Application Support/io.github.clash-verge-rev.clash-verge-rev`；Ubuntu 的 `${XDG_DATA_HOME:-~/.local/share}/io.github.clash-verge-rev.clash-verge-rev`。
- 旧版 Clash Verge：`~/.config/clash-verge`，可通过绝对路径的 `XDG_CONFIG_HOME` 指定配置根目录。
- Clash / Mihomo：`~/.config/clash/config.yaml`、`~/.config/mihomo/config.yaml`，也支持 `.yml` 后缀和 `XDG_CONFIG_HOME`。

目录约定参考客户端源码：[Clash Verge Rev](https://github.com/clash-verge-rev/clash-verge-rev/blob/v2.4.4/src-tauri/src/utils/dirs.rs)、[旧版 Clash Verge](https://github.com/zzzgydi/clash-verge/blob/main/src-tauri/src/utils/dirs.rs)。自定义或便携目录可使用 `domino [USER@IP] scan --source '配置文件路径'` 显式检查。

### ClashX 与 v2rayN

ClashX 扫描 `~/.config/clash/` 下的多份 `.yaml` / `.yml` 配置，也覆盖 `XDG_CONFIG_HOME` 的 Clash 目录。该目录也被其他 Clash 客户端使用，因此来源标为「ClashX / Clash」。除默认 `config.yaml` / `config.yml` 外，保存项不假定为当前加载配置，也不检查保存端口。参见 [ClashX 目录实现](https://github.com/MetaCubeX/ClashX.Meta/blob/master/ClashX/Macro/Paths.swift)。

v2rayN 扫描常见数据目录下的 `guiConfigs/guiNDB.db`：macOS 的 `~/Library/Application Support/v2rayN`、Ubuntu 的 `~/.local/share/v2rayN`，以及 `~/.config/v2rayN`、`~/v2rayN`、常见 app 与 `/opt/v2rayN` 安装目录；支持相应 XDG 根目录。旧版只有 `guiNConfig.json` 时读取其中的节点列表，新版设置文件不重复计数。便携或自定义目录可显式指定：

```bash
domino scan --source '/path/to/v2rayN/guiConfigs/guiNDB.db'
domino catch --source '/path/to/v2rayN/guiConfigs/guiNDB.db'
```

整份节点库导入为**一个节点快照配置**，优先排列可识别的当前节点。支持常见 VMess、VLESS / Reality、Shadowsocks、SOCKS、HTTP、Trojan、Hysteria2、TUIC、AnyTLS 节点，以及 TCP、WebSocket、gRPC。**不迁移 v2rayN 分流、DNS、订阅更新或客户端设置**。含自定义配置、链式代理、XHTTP / KCP 等不支持项目时，扫描显示原因，整份来源不导入，不静默丢弃节点。数据库和 WAL 先复制到私有临时目录再读取，不改动原文件或检查保存端口。再次 `catch` 可获取本地节点变化；在线更新仍需兼容的完整 Clash/Mihomo 订阅地址。

格式依据：[v2rayN 路径实现](https://github.com/2dust/v2rayN/blob/master/v2rayN/ServiceLib/Common/Utils.cs)、[数据库实现](https://github.com/2dust/v2rayN/blob/master/v2rayN/ServiceLib/Helper/SqliteHelper.cs)、[节点字段](https://github.com/2dust/v2rayN/blob/master/v2rayN/ServiceLib/Models/Entities/ProfileItem.cs)。CLI、本机 / SSH 和 UI 使用同一适配器。

### 系统依赖

已构建的 CLI 无需 Python 或 Go 工具链。macOS 使用普通登录用户运行安装脚本，默认 LaunchAgent 无需 sudo。开启 TUN 时需要管理员权限。跨设备部署需要 OpenSSH 客户端。

Ubuntu 需要 systemd 和 sudo。GNOME 桌面代理使用 GSettings 和当前用户的 D-Bus 会话。没有桌面会话时，终端应用仍可使用 `domino shell on`。TUN 需要 iproute2 和可用的 `/dev/net/tun`。

在源码目录运行 `make build` 需要 Go 1.19 或更高版本和 Make。运行 `make cross` 可构建全部目标平台的 CLI。

## 持续验证

[Go 验证工作流](../.github/workflows/verify.yml) 配置了 Ubuntu 24.04 与 macOS 15 的 ARM64 和 x86_64 任务。每个任务校验测试内核，执行静态检查、竞态检测和独立 CLI 测试，构建原生压缩包并验证校验和。实际通过范围以当次运行结果为准。

本机测试方法见[贡献指南](../CONTRIBUTING.md)。隔离环境测试不能替代真实桌面、局域网权限和登录自启验收。
