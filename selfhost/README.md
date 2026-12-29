# 90UD Windows 自建指南

## 下载和准备

从 GitHub 下载 `90UD-Windows-x64-20261229.zip` 并解压到有写入权限的目录。运行 `Start-90UD.cmd` 即可在 Windows x64 启动独立实例。[最新发布](https://github.com/jzy76471795-eng/90UD/releases/latest)

| 文件 | 放在哪里或怎么用 |
| --- | --- |
| [Windows x64 自建包](https://github.com/jzy76471795-eng/90UD/releases/latest) | 解压后的文件夹是服务端根目录，内含 Python、游戏服务端、GM 工具、组队中继、空库初始化脚本和公开的 `Script.pvf`。 |
| [Script.pvf](https://github.com/jzy76471795-eng/90UD/releases/download/v2026.12.02/Script.pvf) | 本包内置 12 月 2 日已公开的启动资源，同目录无需重复下载。可用 `--pvf` 指定本实例的兼容资源。仅随正式服客户端或新版 PVF 交付的玩法变更，需要另行配套。 |
| [DFO.exe](https://github.com/jzy76471795-eng/90UD/releases/download/v2026.12.02/DFO.exe) | 配套的游戏客户端主程序。放到完整客户端的根目录。要使用包内的客户端会话启动组件，把整个客户端按原目录结构放进自建目录下的 `USDOF` 文件夹。 |

服务端需要 Windows x64。组装客户端时，从完整的基准客户端复制一份，按发布顺序叠加对应更新包中的客户端资源，最后放入上表的配套 `DFO.exe`，并使用指向自建实例的玩家登录器。保留 `ImagePacks2` 等资源目录和客户端根目录的 `7z.exe`。配套 PVF 的客户端版本由实例自行登记，客户端与服务端的 PVF 文件可能有不同的校验值。其他机器的玩家还需要能够访问该实例的 IPv4 地址和 HTTPS 登录入口。

## 本机启动

1. 在解压目录双击 `Start-90UD.cmd`，或在 PowerShell 运行 `.\Start-90UD.cmd`。首次启动需要加载资源索引。使用本实例的其他 PVF 时，通过 `--pvf` 指定路径。

   ```powershell
   .\Start-90UD.cmd --pvf "D:\Game\Script.pvf"
   ```

2. 首次启动会在 `instance` 目录生成空游戏库 `game.sqlite3` 和 GM 配置 `go-manager.json`。启动窗口保持打开。
3. 打开 `gm_manager\gm-desktop.exe`，填写管理地址 `http://127.0.0.1:17890` 和 `instance\go-manager.json` 里的 `token`。也可以在另一个 PowerShell 窗口检查 GM 是否已响应。

   ```powershell
   Invoke-RestMethod "http://127.0.0.1:17890/health"
   ```

在启动窗口按 Ctrl+C 停止游戏服务和 GM 后台。迁移安装目录后，在 GM 配置中更新指向原目录的绝对路径。

更新已有实例时，先停止实例并备份 `instance`，再将新版本自建包覆盖解压到原安装目录。这样可以沿用原安装路径中的实例库和配置。PVF 缓存写入 `instance/pvf`，缓存目录不可写时可直接读取 PVF。需要另起一套隔离实例时，可通过 `--channel-port`、`--game-port` 和 `--control-port` 使用独立端口，GM 和 HTTPS 端口在各实例的 `go-manager.json` 中设置。

### 探险记赛季

开服者可指定赛季的开始时间。时间须包含时区，并对应北京时间 06:00。把下面的示例日期换成自己实例的开赛日，每次启动可继续沿用同一个日期。

```powershell
.\Start-90UD.cmd --adventure-season-start "2030-01-01T06:00:00+08:00"
```

也可在自己的启动脚本中为 `USDOF_GAME_ADVENTURE_CN_START` 设置同一个时间。离开赛季窗口后，活动会按原有逻辑结束。

## 开放给其他玩家

1. 运行 `.\Start-90UD.cmd --init-only` 生成实例文件。在 `instance\go-manager.json` 现有配置中加入以下四项，保留自动生成的管理地址、令牌和数据库路径。把示例 IPv4、端口和文件路径换成自己实例的值。

   ```json
   {
     "launcher_listen": "0.0.0.0:8443",
     "launcher_public_host": "203.0.113.10",
     "launcher_certificate": "D:/90UD/instance/tls/server-cert.pem",
     "launcher_key": "D:/90UD/instance/tls/server-key.pem"
   }
   ```

   `launcher_public_host` 填写玩家能连接的 IPv4 地址。HTTPS 登录地址可使用域名，证书要覆盖登录地址使用的域名或 IP。服务器使用至少 2048 位的 RSA 私钥，玩家端使用公开证书。

2. 如果服务已在本机运行，先在启动窗口按 Ctrl+C。指定游戏的绑定地址和对外通告地址后启动。以下命令仍使用示例 IPv4。

   ```powershell
   .\Start-90UD.cmd --pvf "D:\Game\Script.pvf" --host 0.0.0.0 --advertise-host 203.0.113.10
   ```

3. 让 Windows 防火墙和云安全组放行玩家的 HTTPS 登录端口，以及启动日志中列出的频道和游戏端口。频道默认 TCP 7001，游戏主端口默认 TCP 10052。GM 管理接口 `17890` 和游戏内部控制接口通过本机回环地址访问。
4. 在 GM 后台设置注册策略。全新实例默认关闭注册，开放前按需要启用注册或配置注册码。
5. 给玩家提供完整的配套客户端和玩家登录器。登录器使用本实例的 HTTPS 登录地址和配套公开证书。需要从仓库构建 WPF 登录器时，准备 .NET 8 SDK 和 x86 MSVC，按仓库说明构建辅助模块、桥接组件和主程序。[登录器构建说明](../README.md#2-构建并启动)

自建包附带同一公开系列的组队协调端，支持现有公开客户端。要求新版组队探测协议的客户端和协调端需要配套部署。

需要提供 PVF 下载或加载密钥时，在 GM 的 PVF 管理中登记自己资源的版本、文件 SHA-256、HTTPS 下载地址和配套密钥。需要跨网络组队时，另行配置 `party_relay\party-relay.exe`，使用实例自己的中继证书和控制密钥。[中继配置字段](../party_relay/main.go)

## 文件夹用途

| 目录 | 用途 |
| --- | --- |
| `server_proto/` | 游戏服务端。`channel/` 管频道，`game/` 管角色、副本和玩法，`opcodes/` 处理客户端消息，`login/` 和 `control/` 提供内部会话和控制接口。`pvf/` 读取资源，`data/resources/` 存放资源表，`start/` 存放会话启动组件。 |
| `server-pack-win10/` | Windows 辅助模块。`launcher/` 负责运行路径和数据库结构同步，`resources/` 提供空游戏库的 SQL 表结构。 |
| `gm_manager/` | GM 工具。自建 ZIP 中的 `gmserver.exe` 提供后台服务，`gm-desktop.exe` 用于查询和管理。GitHub 仓库内是对应的 Go 源码和构建入口。 |
| `party_relay/` | 组队中继。自建 ZIP 中的 `party-relay.exe` 可为跨网络组队提供连接中继。仓库内是对应的 Go 源码。 |
| `selfhost/` | 自建说明和启动脚本。根目录的 `Start-90UD.cmd` 会调用这里的 `start.py`。 |
| `runtime/python/` | 自建 ZIP 内置的 Python 和运行依赖。 |
| `third-party/` | 自建 ZIP 内第三方组件的许可和声明。 |
| `player_launcher/` | GitHub 仓库中的玩家登录器源码。`wpf/` 是界面，`bridge/` 是桥接组件，`bootstrap/` 是启动程序，`native_assist/` 是游戏辅助模块。 |
| `instance/` | 首次启动时创建，保存各自的 SQLite 游戏库、GM 配置和实例日志。 |
| `USDOF/` | 使用包内客户端会话启动组件时，由搭建者放入完整客户端。下载的 `DFO.exe` 放在客户端根目录，并保留客户端原有的资源目录结构。 |

根目录的 `Start-90UD.cmd` 用于启动自建服务。`SHA256SUMS.txt` 列出自建 ZIP 内文件的校验值。

## 已验证的项目

原版已验证空库启动、GM 管理认证和 HTTPS 注册登录。修正版使用与自建客户端匹配的进服设置，等本地库就绪后再启动 GM 和 HTTPS，并为支持该资源的客户端提供冒险团扩展商店数据。公开版的客户端界面仍需与所用登录器和客户端资源一起验证。
