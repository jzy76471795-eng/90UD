# 90UD Windows 自建教程

## 下载与首次启动

1. 准备 Windows x64 和一个可写的目录，例如 `D:\90UD`。如果系统提示缺少 `VCRUNTIME` 或 `MSVCP`，先安装 [Microsoft Visual C++ x64 运行库](https://learn.microsoft.com/cpp/windows/latest-supported-vc-redist)。[MySQL Windows 系统要求](https://dev.mysql.com/doc/refman/8.4/en/windows-installation.html)
2. 下载 `90UD-Windows-x64-20261229-MySQL.zip`，把整个压缩包解压。压缩包已包括 MySQL 8.4、Python、游戏服务端、GM 工具、组队协调端和公开的 `Script.pvf`。可先用 `Get-FileHash .\90UD-Windows-x64-20261229-MySQL.zip -Algorithm SHA256` 对比同一发布页的 `.sha256` 文件。[GitHub Releases](https://github.com/jzy76471795-eng/90UD/releases/latest)
3. 双击 `Start-90UD.cmd`。第一次会初始化空 MySQL 库、生成本实例的数据库密码、GM 令牌和本机证书，并加载游戏资源。保持启动窗口打开，等待出现 `Management service is starting`。以后从同一目录运行同一个脚本即可。
4. 打开 `gm_manager\gm-desktop.exe`，管理地址填 `https://127.0.0.1:17890`，令牌取自 `instance\go-manager.json` 中的 `token`。桌面端的信任证书填写 `instance\tls\loopback-cert.pem`。也可以先在 PowerShell 检查后台：`curl.exe --cacert instance/tls/loopback-cert.pem https://127.0.0.1:17890/health`。

| 用途 | 默认端点或文件 |
| --- | --- |
| MySQL | `127.0.0.1:13306`，库名 `90ud` |
| GM 后台 | `https://127.0.0.1:17890` |
| 玩家 HTTPS 登录入口 | `https://127.0.0.1:18443` |
| 频道和游戏 | `127.0.0.1:7001`，游戏主端口 `10052`，其余端口见启动日志 |
| 游戏内部控制和登录 | `127.0.0.1:17600` 和 `127.0.0.1:17602` |
| 实例数据和配置 | `instance\mysql\data`、`instance\go-manager.json`、`instance\tls` |
| 日志 | `instance\mysql\mysql.log`、`instance\game\log`、`instance\gm\logs\manager.log` 和启动窗口 |

## 允许外网玩家连接

1. 停止自建服务，保留 `instance`。编辑 `instance\go-manager.json`，把以下字段换成自己的值。`203.0.113.10` 是示例 IPv4。`launcher_listen` 填服务器网卡上的明确 IPv4 和端口。如果服务器在 NAT 后面，它可以与玩家使用的 `launcher_public_host` 不同。

   ```json
   {
     "launcher_listen": "203.0.113.10:18443",
     "launcher_public_host": "203.0.113.10",
     "launcher_certificate": "D:/90UD/instance/tls/player-cert.pem",
     "launcher_key": "D:/90UD/instance/tls/player-key.pem"
   }
   ```

   给玩家登录入口使用覆盖实际 IPv4 或域名的 HTTPS 证书和配对的私钥。`tls_certificate`、`tls_key` 是 GM 管理入口的配置，保持管理和数据库端口仅本机访问。
2. 在解压目录用 PowerShell 执行以下命令，把示例地址换成自己的公网 IPv4。开放 Windows 防火墙和云安全组里的玩家 HTTPS、频道和游戏端口，游戏实际使用的其他端口以启动日志为准。

   ```powershell
   .\Start-90UD.cmd --host 0.0.0.0 --advertise-host 203.0.113.10
   ```

3. 在 GM 后台设置注册策略。给玩家准备完整的兼容客户端和指向本实例 HTTPS 入口的登录器。保留客户端原有资源目录。包内 `Script.pvf` 来自 [12 月 2 日公开资源](https://github.com/jzy76471795-eng/90UD/releases/tag/v2026.12.02)，仅随新版客户端或新版 PVF 交付的内容要配套。另有兼容 PVF 时用 `--pvf "D:\90UD\Script.pvf"` 指定。
4. 需要登录器下载或加载 PVF 时，在 GM 的 PVF 管理中登记本实例资源的版本、文件 SHA-256、下载地址及配套密钥。跨网络组队须按 [协调端配置字段](../party_relay/main.go) 为 `party_relay\party-relay.exe` 配置本实例的证书与控制密钥。

## 停止、升级和备份

- 日常停止用启动窗口的 Ctrl+C。服务退出后再备份整个 `instance` 目录。备份里有库、私钥和凭据，只保存在自己控制的目录。
- 更新现有 MySQL 自建实例时，先停服并备份，再覆盖解压到原目录。保留 `instance`。迁移安装位置后，核对 `go-manager.json` 中的绝对证书路径。
- 旧 `v2026.12.29` 的自建 ZIP 默认使用 SQLite。已有存档可在旧目录继续运行原来的 `Start-90UD.cmd`。如果已经覆盖了新包，则用 `Start-90UD.cmd --sqlite` 继续跑原库。搭建全新 MySQL 服请另建目录，脚本不会自动迁移旧 SQLite 存档。
- `--init-only` 只初始化实例。`--mysql-port` 可给独立实例指定本机数据库端口。`--manager-port` 和 `--launcher-port` 只设置首次生成配置时的默认端口，已有实例改 `go-manager.json`。启动时也可用 `--channel-port`、`--game-port` 和 `--control-port` 指定其他端口。

## 常见故障

| 现象 | 检查 |
| --- | --- |
| 提示端口被占用 | 检查上述端口和启动日志。为另一套实例选不同的本机端口，并确认两个实例用各自的目录。 |
| MySQL 初始化失败 | 看 `instance\mysql\mysql-initialize.log` 和 `mysql.log`，核对运行库、目录权限和磁盘空间。已有数据库不要用空目录覆盖。 |
| GM 后台无法连接 | 核对地址使用 `https`，令牌来自当前实例，并信任该实例的 `loopback-cert.pem`。先用上面的 `/health` 命令确认后台在运行。 |
| 本机能开、玩家进不来 | 核对 `--advertise-host`、`launcher_public_host`、防火墙、云安全组、登录器的 HTTPS 地址及客户端/PVF 配对。 |

## 运行时来源

包里保留 MySQL Community Server 的许可证和第三方声明。MySQL 对应源码和官方 Windows 二进制可从 Oracle 下载。[MySQL 8.4.13 源码](https://cdn.mysql.com/Downloads/MySQL-8.4/mysql-8.4.13.tar.gz) · [MySQL 8.4.13 Windows ZIP](https://cdn.mysql.com/Downloads/MySQL-8.4/mysql-8.4.13-winx64.zip)
