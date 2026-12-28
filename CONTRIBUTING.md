# 参与 Domino 2.0 开发

使用 Go 1.19 或更高版本和 Make。CLI、终端界面、SSH 和 Agent 共享 `cmd/domino` 中的实现。帮助与协议在 `cmd/domino/assets`，应用图标由 `src/domino_assets` 嵌入。1.x 实现可在 Git 标签 `v1.3.5` 查阅。

macOS 的独立 Go 启动器位于 `cmd/domino-launcher`。`make build` 和 `make cross` 会先生成两种架构的启动器，禁用仓库版本戳，随后将压缩文件嵌入 CLI。安装时只取本机架构，对应用生成 UUID、签名并校验。构建过程使用 `gzip`，运行时无需编译工具。

## 本地验证

```sh
make build
./build/domino --help
make test
DOMINO_TEST_CORE="$PWD/build/test-mihomo" make verify
make package
(cd build/packages && shasum -a 256 -c SHA256SUMS)
```

`make package` 会解包验证四个平台的 CLI、架构和 SHA-256 清单，测试跨平台导出和损坏文件拒绝逻辑。包内清单用于发现文件损坏和混用。分发时仍需从可信渠道核对整个压缩包的校验和。

集成测试使用显式提供的、经过校验的 Mihomo 可执行文件。准备方法见 [CI](.github/workflows/verify.yml)。完整终端测试需要 Bash 和 Zsh，竞态检测需要平台编译工具。未设置内核路径时会跳过相关用例。

macOS 可用 `DOMINO_TEST_LAUNCHD=1` 启用临时 LaunchAgent 测试。默认用回环地址验证转发。需要本机私网 DIRECT 对照时，传入 `DOMINO_TEST_LAN_IP="$(ipconfig getifaddr en0)"`。测试会为 Domino LAN Test 注册独立临时应用，启动系统 nc 监听该地址的随机端口，比较直连、独立内核和两次启动结果，退出时注销并清理。首次访问可能触发网络授权。不要同时设置 `DOMINO_TEST_LAN_URL`。如需自行提供受控 HTTP 服务，可在独立终端运行 `go run cmd/domino/testdata/lan.go "$(ipconfig getifaddr en0)"`，将打印的地址作为 `DOMINO_TEST_LAN_URL` 传给验证进程。仅在 en0 为本机私网接口时使用该示例。服务仅对本机的随机路径返回 204，15 分钟后退出。

完整回归包含 Go 竞态检测、跨平台包检查和发布工具测试。Python 只用于维护和打包。

```sh
python3 -m venv .venv
.venv/bin/python -m pip install 'build>=1' 'twine>=5' 'packaging>=23'
.venv/bin/python scripts/fetch_test_core.py --output build/test-mihomo
DOMINO_TEST_CORE="$PWD/build/test-mihomo" .venv/bin/python scripts/verify.py --require-core
```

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
