# 交付状态与版本管理

仓库开发约定统一维护在 [AGENTS.md](../AGENTS.md)；本页记录交付流程与验收范围。[Agent 接口文档](AGENT.md) 单独描述软件的机器协议。

## 2.0.0 原生发行准备

`cmd/domino/main.go` 中的稳定版本与 `pyproject.toml` 必须一致。历史 `src/domino_cli.py` 是 1.x 的代码，不用于构建 2.x 命令。原生制品使用 `scripts/native_release.py` 从指定源码生成，含四个平台的 CLI 和校验清单，不含 Mihomo 内核、订阅或私有配置。发布仍需审核合入 main，固定对应标签，运行完整候选构建，并通过基础设施审核、预演和维护者终端确认。开发机上的打包验证不代表公开发布。

## 1.3.3 发布准备 — 2026-12-08

本轮调整终端首页和交互工作台的艺术字与窄屏布局，并补充本机发布完成后的 GitHub Deployment 状态回写，源码版本及包版本同步为 1.3.3，构建通道为 release。尚未公开发布；先合入 main 并固定新标签，再通过完整稳定候选 CI、本机封存审核和演练，最后由维护者输入确认短语发布。1.3.2 已完成四渠道发布，既有标签和原始产物不改动。

## 1.3.2 开发修复 — 2026-12-07

### 正式发布准备

维护者已授权启动 1.3.2 发布及对应标签创建。当前源码标记为 `BUILD_CHANNEL=release`，不代表公开发布完成。待稳定标记合入 main 后，将 `v1.3.2` 固定于该提交，运行完整稳定候选 CI，再经 infra 候选审核、演练和本机人工确认分发；不复用先前 development 包作为稳定产物。下文开发快照与真机验收保留各自的源码及平台边界。

### macOS 真机补充验收

本轮在 macOS 26.6.2、Apple Silicon 真机使用 1.3.2 候选源码完成 TUN 开启、真实流量、停止、启动、重启与关闭恢复。执行环境的 Python 3.10.7 与本机构建的原生启动器为 x86_64（Rosetta），Mihomo 为 arm64；不据此宣称 Intel 真机或纯 arm64 启动器矩阵通过。本机原安装命令仍为 1.3.1，验收显式使用仓库候选命令，未升级包管理器安装的 CLI。

发现关闭 TUN 后由 root 切回普通用户时，原 TCP 连接残留会导致原端口暂时不能由普通用户重新绑定。增加双端口实际绑定检查，最多等待 90 秒后失败回滚；不改端口或系统 TCP 参数。此前关闭失败及一次恢复不完整的报告、配置备份保留在本机；恢复到一致的 TUN 开启状态后重新执行完整生命周期，18 项断言通过。最终 TUN 关闭、专属特权服务及文件已移除，用户服务已恢复，节点、规则、模式、系统 DNS 与系统代理核对通过。

关闭显式代理的 Cloudflare/Google HTTPS 请求及证书校验通过，控制接口记录到真实 `Tun` 入站连接；关闭后另验证普通用户服务代理 HTTPS 为 204、证书校验通过。系统 DNS 未修改；运行配置内部 DNS 按现有独立解析策略重建。相关 122 项检查、卸载 19 项及稳定服务状态下 Agent 33 项复测通过。修复测试隔离中的 macOS Python 缓存与宿主特权路径引用问题。

真机报告和失败诊断保存在本机 `dist/macos-tun-acceptance-20261207/`，包含私有配置，不提交或上传。修复后的 wheel/runtime 位于全新 `dist/1.3.2-macos-handoff-20261207/`，摘要、METADATA、源码清单、临时 HOME/源码目录外冒烟与 Twine 校验通过。此记录不代表公开发布或 macOS 重启自启、IPv6、公司现场内网验收；本机配置未开启 IPv6。维护者确认 Ubuntu CI 已通过，Ubuntu 真机验收仍独立保留。

### 此前开发快照记录

最新 TUN 开发快照同时实现 macOS/Linux 的 `tun on/off/status`、UI、SSH、Agent `tun.*`。Linux 用 systemd 网络能力，macOS 用受管理的 root 原生服务；规则、节点选择与代理偏好独立保留。真实 Mihomo v1.19.34 在独立 user/network namespace 中完成 IPv4/IPv6 HTTP 流量、规则分流、停服后网卡/双栈路由/策略规则恢复检查；用禁止真实 D-Bus 的环境及 resolvectl 哨兵确认 `dns-mode=disabled` 不调用系统 DNS 修改。另验证 macOS 独立工作目录通过 SAFE_PATHS 读取用户私有 provider 文件的配置解析；macOS 特权服务、权限和回滚使用模拟执行器，未做 macOS 真机 TUN 验收。

完整回归 881 项、0 失败/错误、6 项跳过；报告在本机 `dist/verification.json`，日志 `dist/tun-full-regression-final.log`。随后对 TUN 就绪时的状态提示与 IPv6 DNS 作用域进行局部修订，105 项聚焦检查通过。仓库检查与 Python 3.9 语法检查通过，未宣称实际 Python 3.9 或 Ubuntu/GNOME 公司现场安装验收。最新产物使用全新的 `dist/1.3.2-tun-20261207/`；旧开发产物保留，不覆盖已发布包。真实安装、订阅、系统 DNS 与宿主机 TUN 均未切换，未发布。

源码版本为 1.3.2，`BUILD_CHANNEL=development`。修复已接入终端在 `stop` 后继续使用停止的代理端口：本地监听端口不可用时恢复仍由 Domino 管理的原变量，端口恢复后按原策略重新接入；不改写终端策略或手动变量。

同版本终端 logo 改为厚重块状笔画和细线描边，保留青绿色；首页与 UI 根据窗口宽高显示并排、上下或紧凑布局。`tests.test_overview_banner`、`tests.test_tui`、`tests.test_output_layout` 共 72 项通过；另检查 100/80 列渲染预览、5 种 UI 宽高下的页眉高度与行宽，以及 README 原像素字形读取。文档动图未重生成。

软件更新功能加入首页正式版本检查、下载提示和 `upgrade check` / `upgrade` / `upgrade auto on/off/status`；默认仅检查，不影响 `update NAME`。升级通过原包管理器执行，读取当前命令版本防止降级，完成后重新读回；自动 APT 升级不询问密码。运行升级、首页、语言、补全、输出布局、捕获、Linux 代理、CLI 同步与构建相关检查共 130 项，通过、0 跳过；安装命令使用模拟执行器，未真实升级 APT/Homebrew/pip。合成网络响应验证每次首页启动均检查；本机官方 API 实测 TLS 连接超时，未据此宣称公共源连通。开发 wheel/runtime 使用新的 `dist/1.3.2-upgrade-20261207/`，校验与冒烟结果记录在本机产物报告。

此前在临时 HOME、独立回环监听端口和合成 CLI 下运行 `tests.test_shell`、`tests.test_i18n`、`tests.test_output_layout`、`tests.test_readiness`，55 项通过、0 跳过；包含本机真实 Bash/Zsh 的停止/恢复、原值及 export 属性、手动覆盖、嵌套终端和 curl 停服后直连本地 HTTP 服务。仓库检查与 `git diff --check` 通过。未运行全量回归，未进行 macOS 服务验收；未同步真实安装、未修改真实服务或订阅，未对外发布。

## 1.3.0 当前里程碑（已发布）

用户要求本轮功能与修复累计在 1.3.0。2026-11-24 发布源码已切换 `BUILD_CHANNEL=release` 并随 PR #19 合入 main，`v1.3.0` 标签固定于 `c3963b8`。现已由维护者在本机确认固定候选并完成正式发布；各渠道及下载中心摘要校验通过，后续版本仍需独立授权和确认。

已完成安装结果统一、状态语义、macOS/Linux 只读 doctor 与 TUI 入口、套餐新鲜度/到期、构建身份和恢复范围提示。CLI 首页推荐下一步，查询不自动初始化服务或修改启动文件。详细变化见变更记录。

前一轮开发快照的本地验证：Mac 全量 788 项，0 失败、2 项环境跳过；修订后的系统 hosts 出站回归另行通过。隔离 Debian ARM64 全量 786 项，0 失败、33 项平台/可选 shell 等跳过，使用普通用户、Bash 和独立 Mihomo；包括独立 dconf/DBus 的代理应用与恢复。Linux 环境未安装 Zsh。wheel/runtime 和隔离 pip 安装、从 1.2.3 升级及卸载均已验证。测试环境使用 Debian 自带 Python；这是 Linux 补充检查，不作为 Ubuntu 真机安装验收。

2026-11-22 公司现场技术验收：已安装的 1.3.0 开发构建 `4354eab5fa6b` 在正式 Mac 应用中完成两目标 DIRECT、证书校验及服务重启复测；独立真实 LAN 回归另行 1 项通过。内核、配置、手动节点和系统代理设置保持不变，用户已确认重启后 GitLab 和 data-eval 的浏览器页面均正常，Mac 公司现场验收完成。此次是现场专项验收，没有重新运行上述全量回归，详见 [macOS DIRECT 诊断记录](MACOS_DIRECT_DEBUG.md)。

仍待完成：最新源码在 Ubuntu 真机上的 systemd、桌面代理、重启自启和 Bash 接入。公司外 OpenVPN + 既有系统 hosts 的浏览器访问已由用户确认，但不替代公司现场浏览器验收。Ubuntu 真机继续按用户要求留待之后。

本轮详细报告保存在本机 `dist/v1.3.0-usability/`；这些报告不自动随源码分发，也不将模拟或跳过项目记为通过。公共软件版本现为 1.3.0，发行包保持原始字节；APT 签名身份更换和发布凭据存储调整另见[分发维护记录](DISTRIBUTION.md#分发维护记录)。

## 默认输出精简的产品决策

本轮输出精简使用 `prioritize-features` 与 `strategy-red-team` 复审，以“能否看懂本次结果、是否知道需要处理什么”为目标，未虚构用户调研或节省时间数据。优先处理 Shell、状态、配置列表/写操作、来源扫描，以及 CLI/TUI 的详细模式一致性。默认保留连接 ID（关闭操作需要）、策略与父 Shell 实际状态差异、过期/缓存/刷新失败、部分失败与恢复位置；现有 JSON v1 不删除字段。验收覆盖真实 Bash/Zsh 的同步与临时语言覆盖、简洁/详细输出和 JSON 一致性、代理协议差异及套餐异常，Ubuntu 真机验收仍单独保留。

## 版本规则

- 用户已指定 `1.0.0` 为正式发布版本，采用三段版本号 `X.Y.Z`；兼容修复递增补丁号，兼容功能递增次版本号，破坏性变更递增主版本号。保留末尾 `.0`，历史 `0.x.y` 版本不改写。
- 当前 1.3.0 里程碑按用户要求累计开发变更，保持 `src/domino_cli.py` / `pyproject.toml` 版本一致，记录实际代码变更；不同开发快照使用全新 `--output` 目录构建，不覆盖旧产物。正式发布后，后续交付按上述语义版本规则编号；纯说明性文档修改不升版本、不重建软件包。
- 历史 `0.13.0` 曾归档未逐次编号的功能与修复；旧 `0.12.0` 产物保留，不编造中间发布记录。本轮遵循上述 1.3.0 累计开发规则。软件版本不等于 Mihomo 内核版本。
- 源码、构建、安装版同步、服务重启和公共发布是独立动作；构建不会修改用户安装。真实安装同步仍需明确授权。

## 工程交付范围

以下为已有能力与验收边界，不表示所有平台或分发渠道均已验证：

| 顺序 | 工程交付 | 验证与剩余工作 |
| --- | --- | --- |
| 1 结果和展示分离 | 共享结果/类型化错误；状态、节点、规则、连接、provider、流量等数据接口不打印终端内容 | 保留原人类输出、旧 JSON 和 UI |
| 2 只读 Agent 协议 | 版本 1 JSON、非交互、能力/参数/结果发现 | 无 TTY、参数失败、未安装和健康失败有独立语义 |
| 3 结构化写操作 | 订阅、规则、节点、模式、系统代理、服务、provider、私有安装包、导出、上传与恢复；预检、修订校验、去重、操作记录与逐项批量结果 | 有界日志读取已开放；持续事件流仍待扩展，见 Agent 文档 |
| 4 本机/SSH 一致性 | 同版应用服务随 SSH 调用传输；结果分帧排除登录横幅 | 临时真实 OpenSSH 验证写入、去重、私有包上传与目标预检；不是指定 Linux 目标的完整服务安装实测 |
| 5 兼容配置导入 | 只读发现、扫描和导入 Clash/Mihomo 配置；支持 Verge 常见有效配置和只读 Unix socket 来源 | 管理操作仅针对 Domino 自有运行时；来源兼容性仍需验证 |
| 6 冷启动分发 | wheel、`domino-install`、带 UI/YAML 依赖的运行包、Homebrew 模板、可配置 HTTPS 内核/Geo 源和摘要校验 | PyPI、公开 runtime、Homebrew tap 与签名 APT 源已提供 1.3.0，当前入口和维护状态见 [分发指南](DISTRIBUTION.md)；项目许可证为 GPL-3.0-only |
| 7 可靠性交付 | 安装/规则/模式失败恢复、独立操作记录、真实内核相邻复制回归、跨平台 CI 工作流 | 已验证 macOS ARM64；Linux ARM64/x86_64、macOS Intel 的真实安装与恢复矩阵尚未跑完 |

所有测试在临时目录/进程中运行，不替换测试机正在使用的订阅、节点或系统代理。相邻复制回归在删除源配置和停止上一实例后验证下一实例仍能通过本地代理请求；不代表已完成真实机场的跨设备网络验收。

## 构建本地发布产物

```bash
# 频繁开发的小功能只运行改动相关测试，例如：
.venv/bin/python -m unittest discover -s tests -p test_delay_configs.py
# 较大重构、正式发布前或明确要求时，才运行完整回归：
# .venv/bin/python scripts/verify.py
# 当前未发布的 1.3.0 开发快照使用全新输出目录，保留旧构建：
.venv/bin/python scripts/build_release.py --output dist/本次开发快照
# 正式交付目录沿用默认布局；构建本身不代表发布授权：
.venv/bin/python scripts/build_release.py
# 可选：SSH 载荷相关改动再运行受控 SSH 验证
# .venv/bin/python scripts/verify_ssh.py
```

沿用既有存放规则，不把默认目录改成 `dist/release/<版本>/`：

```text
dist/
  domino_proxy-0.17.0-py3-none-any.whl      # 各版本 wheel，旧包保留
  verification.json                  # 最近一次源码回归，不是安装同步证明
  installed-verification.json        # 实际安装验证记录，不因构建而改写
  ssh-verification.json              # SSH 验证记录，未重跑不能冒充当前通过
  release/
    domino_proxy-0.17.0-py3-none-any.whl
    domino-runtime-0.17.0.tar.gz
    domino.rb.in                     # 有 --base-url 时为 domino.rb
    release.json                     # 当前发行清单，published: false
    SHA256SUMS                       # 当前发行产物及清单的摘要
    history/0.12.0/                  # 更新固定名称文件前原样归档的旧发行
    history/0.13/                    # 更正版本名称前的构建，保留原始名称
```

`dist/release/` 中历史版本的 wheel/runtime 原地保留；当前清单只列本次产物，不将旧包混进新清单。已有旧发行须先通过原清单/摘要校验，再将其产物、Formula、清单与 SHA256SUMS 原样归档，随后更新当前固定名称文件；失败尝试恢复旧元数据并移除本次新包。旧版本归档已存在、旧清单损坏、输出为符号链接或同版本包已存在时拒绝构建。默认构建锁用于防止脚本并行交付；进程被强制终止时需人工检查锁、清单和历史归档，不宣称断电原子性。

runtime 含纯 Python UI/YAML 依赖及其许可证，不包含 Mihomo 内核或用户配置。当前未发布的 1.3.0 开发快照及同源码特殊复建可用 `--output` 指定全新目录，此时只生成该目录的独立产物，不更新默认 `dist/` 和 `dist/release/`；指定目录已存在（包括空目录或符号链接）则拒绝。新目录不代表正式版本，源码快照由产物清单标识；已发布版本的后续代码变更必须使用新版本号。

如已有公共地址，应在首次构建时指定 `--base-url https://你的发布域名/releases/0.17.0`，而不是向同一目录连续构建两次。也可为另一种分发形式显式选择新目录。模板地址必须替换为真实地址；生成带地址 Formula 也不会上传或发布。

构建暂存显式源码列表，wheel/runtime 使用同一份项目模块快照。`release.json` 记录 UTC 时间、Python 版本、逐文件源码摘要、构建脚本摘要、产物大小和 SHA-256；SHA256SUMS 同时覆盖产物和清单。构建中源码变化会失败；暂存完成后交付，版本化包使用排他创建，固定名称元数据最后更新，release.json 最后落地。只有当前 release.json 与 SHA256SUMS 及所有列出的产物相符才视为完成。源码摘要不是 Git commit，也不意味着构建字节级可复现。

交付前逐项校验 SHA256SUMS、wheel METADATA Version、模块与源码摘要，在临时 HOME、源码目录外实际运行打包 CLI 的 `--version`、`shell status`、`configs list`，区分源码回归与产物冒烟。可变的 `dist/verification.json` 不自动作为某个包的验证证书；只有本轮真实执行的测试才能报告为通过。构建需要当前环境已安装项目依赖和 setuptools；wheel 构建不从网络解析依赖，也不自动安装依赖。

pip、Homebrew 与 apt 包只安装 CLI，不执行服务初始化钩子。完整本机安装由普通用户显式执行 `domino-install`；发布脚本、签名 apt 源与渠道验收见 [分发指南](DISTRIBUTION.md)。

## 直连资源布局

配置 `DOMINO_RESOURCE_BASE=https://你的域名/domino/`，或：

```json
{"resource_base":"https://你的域名/domino/"}
```

保存至 `~/.config/domino/downloads.json`。支持以下布局：

```text
mihomo/latest.json
mihomo/v1.19.33.json
mihomo/v1.19.33/mihomo-darwin-arm64-v1.19.33.gz
mihomo/v1.19.33/mihomo-darwin-amd64-v1-v1.19.33.gz
mihomo/v1.19.33/mihomo-linux-arm64-v1.19.33.gz
mihomo/v1.19.33/mihomo-linux-amd64-v1-v1.19.33.gz
geo/index.json
geo/Country.mmdb
geo/geoip.dat
geo/geosite.dat
geo/ASN.mmdb
```

内核 JSON 与官方 release 的相关字段兼容：`tag_name`、`prerelease: false`、`assets[]` 中的 `name`、`digest: sha256:...`、当前资源目录下的 `browser_download_url`。Geo 索引为 `{"schema_version":1,"files":{"Country.mmdb":{"sha256":"64位摘要"}}}`，按配置中的规则需要选择下载。Geo 地址字段沿用 [Mihomo 官方配置](https://wiki.metacubex.one/config/general/)。

发布端先取得可信官方 release 元数据、匹配内核归档及 Geo 文件，再离线生成资源目录：

```bash
python3 scripts/build_resources.py --base-url https://你的域名/domino/ \
  --release-json release.json --archive mihomo-darwin-arm64-v1.19.33.gz \
  --archive mihomo-linux-arm64-v1.19.33.gz --geo-dir /path/to/geo
```

该工具核对内核归档与官方摘要，仅复制显式输入的公共文件，不读取用户订阅或节点。资源缺失/摘要错误会明确失败；用户订阅及其私有 provider URL 不在公共分发目录内。离线包依然需要在生成阶段完整取得订阅资源。

## 平台验证

`scripts/verify.py` 输出 `dist/verification.json`，记录系统、架构、Python、测试数和跳过项。`DOMINO_TEST_CORE` 可指定临时校验内核。GitHub Actions 的 `Verify` 保留 macOS / Ubuntu × Python 版本矩阵，仅通过 `workflow_dispatch` 手动运行或作为复用测试 workflow 调用；日常 push、PR 和标签推送不自动触发完整测试。真实执行结果以 CI 为准，未运行的矩阵不能记为通过。

三渠道统一发布在本机运行 `.venv/bin/python scripts/release_channels.py publish --version X.Y.Z --channels all`；先用 `--dry-run` 演练，或用 `--channels` 补发单个渠道。Twine、Homebrew 推送、APT 签名与上传均在本机完成，不要求 Actions 额度，也不把私钥放到 GitHub。已发布版本复用原始产物，不因发布工具改动重建软件或升版本。详情见 [分发说明](DISTRIBUTION.md#一个本机流程发布三个渠道)。`release.yml`、`Verify` / `Distribution smoke tests` 只提供可选测试入口；真实安装通过须有运行记录。

`scripts/verify_ssh.py` 仅监听回环地址，临时生成测试密钥并启动用户级 sshd，使用临时 HOME 执行写操作，结束后停止进程和清理目录；某些系统不允许普通用户启动 sshd 时返回未验证状态，不修改系统 Remote Login。


## GitHub 发布准备

1. 在干净检出中安装 `.[dev]`，运行 `scripts/check_repository.py`，确认公开文件、文档链接、最低 Python 语法和凭据模式检查通过。
2. 按 [平台支持](PLATFORMS.md) 运行完整 CI；本地完整回归显式设置临时 `DOMINO_TEST_CORE`，使用 `scripts/verify.py --require-core`。
3. 同步版本、更新变更记录，运行 `scripts/build_release.py` 和 `scripts/verify_artifacts.py`；再用 `python -m twine check dist/release/*.whl` 检查包元数据。
4. `scripts/release_channels.py publish` 是唯一本机发布入口，固定软件标签和产物后分发 GitHub Release、PyPI、Homebrew 与签名 APT 源，私钥留本机。`release.yml` / `Verify` / `Distribution smoke tests` 仅手动测试，不发布。
5. 人工确认许可证、第三方声明和本轮平台结果，再创建与版本一致的 Git tag / GitHub Release，仅上传公共 CLI 产物。不要上传 `domino export` 生成的私有部署包、用户配置或本机报告目录。

公共 runtime 和 wheel 都包含 README、文档、动图及第三方声明。仓库源码以 `MANIFEST.in` 限定源码分发内容；不包含缓存、虚拟环境、内核或私有配置。Actions 固定提交 SHA，并使用只读仓库权限；依赖更新通过 Dependabot 提议。
