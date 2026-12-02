# 90UD Windows 自建指南

## 下载和准备

下载 `90UD-Windows-x64-20261202.zip`，解压到有写入权限的目录。ZIP 里有 Windows x64 服务端、Python 运行时、GM 后台和桌面端、组队中继，以及空库初始化脚本。[下载自建 ZIP](https://github.com/jzy76471795-eng/90UD/releases/download/v2026.12.02/90UD-Windows-x64-20261202.zip)

**`Script.pvf` 和 `DFO.exe` 由搭建者自备。**

- **启动服务**需要 Windows x64 电脑或云服务器，以及兼容本版本的 `Script.pvf`。
- **实际进游戏**还需要完整的配套客户端，包含 `DFO.exe` 和客户端资源，以及兼容的玩家登录器。用包内的客户端会话启动组件时，把客户端按原目录结构放入解压目录的 `USDOF` 子目录。
- **让其他机器的玩家连接**还需要玩家能到达的 IPv4 地址、与 HTTPS 登录地址匹配的证书，以及对应的 RSA 私钥。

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

## 已验证的项目

本版已验证从空库启动、频道和游戏服务监听、GM 管理接口认证，以及玩家 HTTPS 注册和登录会话。选角和进图仍需使用搭建者的配套客户端实测。
