# 90UD Windows 自建指南

## 下载和准备

在同一发布页下载以下三个文件。解压自建 ZIP 到有写入权限的目录。[GitHub 发布页](https://github.com/jzy76471795-eng/90UD/releases/tag/v2026.12.02)

| 文件 | 放在哪里或怎么用 |
| --- | --- |
| [90UD-Windows-x64-20261202.zip](https://github.com/jzy76471795-eng/90UD/releases/download/v2026.12.02/90UD-Windows-x64-20261202.zip) | 解压后的文件夹是服务端根目录，内含 Python、游戏服务端、GM 工具、组队中继和空库初始化脚本。 |
| [Script.pvf](https://github.com/jzy76471795-eng/90UD/releases/download/v2026.12.02/Script.pvf) | 本版的服务端游戏资源。放到解压目录的 `Start-90UD.cmd` 旁边，或启动时用 `--pvf` 指定路径。 |
| [DFO.exe](https://github.com/jzy76471795-eng/90UD/releases/download/v2026.12.02/DFO.exe) | 配套的游戏客户端主程序。放到完整客户端的根目录。要使用包内的客户端会话启动组件，把整个客户端按原目录结构放进自建目录下的 `USDOF` 文件夹。 |

服务端需要 Windows x64。实际进游戏还需要同版本的完整客户端资源（如 `ImagePacks2`）和配套的玩家登录器。其他机器的玩家还需要能够访问搭建者配置的 IPv4 地址和 HTTPS 登录入口。

## 本机启动

1. 把 `Script.pvf` 放在 `Start-90UD.cmd` 旁边。在解压目录打开 PowerShell，运行 `.\Start-90UD.cmd`。PVF 放在其他位置时，使用 `--pvf` 指定路径。

   ```powershell
   .\Start-90UD.cmd --pvf "D:\Game\Script.pvf"
   ```

2. 首次启动会在 `instance` 目录生成空游戏库 `game.sqlite3` 和 GM 配置 `go-manager.json`。启动窗口保持打开。
3. 打开 `gm_manager\gm-desktop.exe`，填写管理地址 `http://127.0.0.1:17890` 和 `instance\go-manager.json` 里的 `token`。也可以在另一个 PowerShell 窗口检查 GM 是否已响应。

   ```powershell
   Invoke-RestMethod "http://127.0.0.1:17890/health"
   ```

在启动窗口按 Ctrl+C 停止游戏服务和 GM 后台。迁移安装目录后，在 GM 配置中更新指向原目录的绝对路径。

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

本版已验证从空库启动、频道和游戏服务监听、GM 管理接口认证，以及玩家 HTTPS 注册和登录会话。选角和进图仍需使用搭建者的配套客户端实测。
