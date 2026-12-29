<div align="center">
  <img src="./player_launcher/wpf/Assets/90US-launcher.svg" alt="90 US 标志" width="108">
  <h2>一套可自建的 90 版本游戏服务</h2>
  <p>频道与副本、玩家登录与更新、GM 管理与组队中继</p>
  <p><code>Windows</code> · <code>Python 3.12.10</code> · <code>Go 1.26</code> · <code>WPF / .NET 6</code></p>
  <p><a href="#项目一览">项目一览</a> · <a href="#服务架构">服务架构</a> · <a href="#快速开始">快速开始</a></p>
</div>

---

## 项目一览

90USDFO 将游戏服务端、玩家登录器和 GM 后台的明文源码放在同一仓库。搭建者可为自己的实例配置服务器地址、HTTPS 证书和管理权限。

2026 年 12 月 29 日同步 12 月 28 日 r5 游戏服务端及普通队伍、攻坚小队修复。Windows 自建包默认使用独立 MySQL 空库，内置 Python、GM 工具和公开的启动资源。下载安装、外网配置和备份见 [Windows 自建教程](selfhost/README.md)。

2026 年 12 月 22 日同步现役 1.5.40 RC9 源码，包含六频道配套、换线确认热修、称号宝珠和兽人英雄礼盒服务端修复，以及 RC9 的组队协调端和登录器更新事务。游戏运行资源和签名构建输入由部署实例提供。

2026 年 12 月 2 日同步游戏服务端和 GM 后台源码，包含探险记与签到、团本与 BUFF 修复，以及副本记录和玩家举报管理。

`hotfix.2` 修复自建服的 PVF 缓存启动问题，补齐旧入口建库和「本月道具」资源，并同步游戏辅助、冒险团原生扩展和登录器桥接源码。

2026 年 11 月 26 日源码快照包含中文创角、更名与邮件检查、卢克塔罗牌、冒险团及周周惊喜对接，以及组队和团本回城修复。

| 组件 | 功能 | 源码 |
| :--- | :--- | :--- |
| **游戏服务端** | 账号会话、频道与角色、城镇和副本、PVF 资源加载与游戏数据存储 | [Python 服务](server_proto) · [Windows 辅助模块](server-pack-win10) |
| **玩家登录器** | 注册与登录、公告、CDK 兑换、补丁更新及游戏启动 | [WPF 界面](player_launcher/wpf) · [Go 启动程序](player_launcher/bootstrap) · [桥接模块](player_launcher/bridge) |
| **GM 后台** | 账号与角色管理、邮件与奖励发放、CDK、公告及操作审计 | [管理服务与桌面端](gm_manager) |
| **组队服务** | 负责组队信令、授权和路径验证，支持玩家之间的 UDP 和 WSS 直连 | [协调端](party_relay) · [客户端通信程序](player_launcher/party_edge) |

## 服务架构

```mermaid
flowchart LR
    Launcher["玩家登录器"] -->|HTTPS 登录与更新| Manager["Go GM 后台"]
    GM["GM 桌面端"] -->|管理 API| Manager
    Manager -->|内部控制接口| Server["Python 游戏服务端"]
    Client["游戏客户端"] -->|频道与游戏连接| Server
    Client -.->|组队连接| Relay["Go 组队中继"]
    Server --> DB[("MySQL 游戏库")]
    Server --> PVF["配套 Script.pvf"]
```

玩家登录接口和 GM 管理接口可分别监听。玩家通过登录器建立会话，再由游戏客户端连接频道和游戏服务。

## 快速开始

Windows MySQL 自建包包含服务端、MySQL 和 GM 工具，首次启动会创建独立的空 MySQL 游戏库。同一发布页提供配套 `Script.pvf` 和 `DFO.exe`。进游戏需要完整的匹配客户端资源和玩家登录器。启动命令、对外配置和登录器要求见[自建指南](selfhost/README.md)。

### 1. 准备运行环境

- **服务端**需要 Windows x64、CPython **3.12.10**，以及同版本的客户端、`Script.pvf`、运行资源、原生模块和已初始化的 SQLite 游戏库。
- **GM 和组队中继**使用 Go **1.26**。**WPF 登录器**使用 .NET **8 SDK** 构建，运行目标为 .NET **6 Windows x86**，原生辅助模块使用 x86 MSVC 编译。

### 2. 构建并启动

在仓库根目录打开 PowerShell。先查看服务端启动参数，按实例路径准备运行资源，并通过 `USDOF_PVF_PATH` 指定配套 PVF。使用以下命令在本机启动服务端：

```powershell
python -m pip install -r .\selfhost\requirements.txt
python .\server_proto\start.py --help
python .\server_proto\start.py --host 127.0.0.1 --control-host 127.0.0.1 --login-host 127.0.0.1
```

如需从源码编译服务端原生模块，构建脚本分别位于 [核心模块](server_proto/native_core)、[PVF 解析](server_proto/pvf/native)和[会话启动模块](server_proto/start/native_launcher)。从源码手动启动时，需要准备运行资源和已初始化的游戏库。MySQL 使用 `--mysql-config` 指定本实例的连接配置，Windows 自建 ZIP 首次启动时会生成该配置。

另开一个 PowerShell 窗口构建 GM，并在首次启动前生成本机配置。初始化会创建独立的管理令牌，默认监听 `127.0.0.1:17890`。

```powershell
.\gm_manager\构建GM.ps1
$gm = ".\gm_manager\构建输出"
& "$gm\gmserver.exe" -init -config "$gm\go-manager.json"
& "$gm\gmserver.exe" -config "$gm\go-manager.json"
```

<details>
<summary><strong>构建玩家登录器</strong></summary>

在 x86 MSVC 开发环境中编译 [Helper 内的原生辅助模块](player_launcher/wpf/Helper)，再构建 [GameAssistBridge.csproj](player_launcher/bridge/GameAssistBridge.csproj) 和 [DNFLogin.csproj](player_launcher/wpf/DNFLogin.csproj)。设置 `GameAssistBridgeOutput` 指向桥接输出目录，设置 `ClientProtectionSecretsSource` 指向实例自己的保护构建输入。

要将游戏辅助模块嵌入登录器，在 x86 MSVC 开发环境中以 C++17 编译 [game_assist.cpp](player_launcher/native_assist/game_assist.cpp) 为 DLL，并将 `GameAssistNativeModule` 指向生成的文件。使用 Go 1.26.10 在 `player_launcher/party_edge` 将 `GOARCH` 设为 `386`，执行 `go build -tags=directlooppilot` 构建通信程序，并通过 `PartyRelayExecutable` 将该程序嵌入 WPF 登录器。

冒险团扩展由 [client_statistics.cpp](player_launcher/adventure_statistics/client_statistics.cpp) 和同目录的 `.inc` 文件构建，输出 `cn2018_adventure_statistics.dll`。发布时，从所用客户端的构建目录取配套界面资源对象，将游戏辅助的 `game_assist.res` 和冒险团的 `adventure_layouts.res` 分别与对应目标链接。

</details>

### 3. 配置连接

- **玩家**使用实例的 HTTPS 登录地址和配套证书。启用玩家入口时，在 GM 配置中填写 `launcher_listen`、`launcher_public_host`、`launcher_certificate`、`launcher_key`，并确保玩家可到达频道及游戏端口。
- **管理员**在 GM 桌面端填写实例的管理地址和管理令牌。启用 WinRM 运维时，通过 `USDOF_GM_WINRM_CREDENTIALS`、`USDOF_GM_WINRM_COMPUTER_NAME` 和 `USDOF_GM_DEPLOY_ROOT` 指定本地配置。
- **组队协调端**可在 [party_relay](party_relay) 目录使用 Go 1.26.10 执行 `go build -ldflags="-X main.verifiedPeerRelease=peer-only-v1" .`，构建与 RC9 配套的仅玩家直连版。按实例配置监听与公开端点。

> 仓库提供源码及构建入口。自建版 Release 附件对应各自的版本。搭建者需另备匹配的客户端、PVF、运行资源、数据库、证书私钥和管理令牌。登录器保护、原生辅助和验签清单使用实例自己的构建材料。

