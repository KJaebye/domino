# 参与 Domino 2.0 开发

使用 Go 1.19 或更高版本和 Make。CLI、终端界面、SSH 和 Agent 共享 `cmd/domino` 中的实现。帮助与协议在 `cmd/domino/assets`，应用图标由 `src/domino_assets` 嵌入。旧版代码只用于兼容性对照和 1.x 维护。

## 本地验证

```sh
make build
./build/domino --help
make test
DOMINO_TEST_CORE="$PWD/build/test-mihomo" make verify
make package
(cd build/packages && shasum -a 256 -c SHA256SUMS)
```

集成测试使用显式提供的、经过校验的 Mihomo 可执行文件。准备方法见 [CI](.github/workflows/verify.yml)。完整终端测试需要 Bash 和 Zsh，竞态检测需要平台编译工具。未设置内核路径时会跳过相关用例。

macOS 可用 `DOMINO_TEST_LAUNCHD=1` 启用临时 LaunchAgent 测试。测试局域网 DIRECT 时，在独立终端运行 `go run cmd/domino/testdata/lan.go "$(ipconfig getifaddr en0)"`，将打印的地址作为 `DOMINO_TEST_LAN_URL` 传给验证进程。仅在 en0 为本机私网接口时使用该示例。服务仅对本机的随机路径返回 204，15 分钟后退出。

## 提交与发布

- 使用 `domino [USER@IP] COMMAND` 语法，配置管理使用顶层命令。
- 保留普通 JSON 和 Agent 协议的兼容性；人类可读输出不要进入机器结果。
- 新增依赖需说明用途，并同步维护第三方许可文件。
- 功能与修复记录到 `CHANGELOG.md`，CLI 与包版本保持一致，使用三段 `X.Y.Z`。
- 不提交用户配置、订阅链接、密钥、私有导出包、内核二进制或本机验证报告。
- PR 说明实际变化、验证结果和未验证的平台。构建不会自动安装或发布。

完整流程见 [开发与交付](docs/DELIVERY.md)，平台差异见 [平台支持](docs/PLATFORMS.md)。

## 许可证与贡献

项目采用 GNU GPLv3（仅第 3 版，`GPL-3.0-only`），完整条款见 [LICENSE](LICENSE)。提交用于本项目的贡献应可按该许可证分发；引入第三方代码或资源时保留原声明，并说明来源与许可证。
