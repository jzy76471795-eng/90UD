# 90UD Windows 自建版

从 [GitHub Releases](https://github.com/jzy76471795-eng/90UD/releases) 下载 Windows x64 ZIP，解压到有写入权限的文件夹。ZIP 包含 CPython 3.12.10 x64、游戏服务端、GM 后台与桌面端、组队中继，以及初始化空 SQLite 库所需的结构和游戏资源表。

## 首次启动

1. 准备同一版本且可配对使用的游戏客户端和 `Script.pvf`。把 PVF 放到解压根目录，或在启动时指定路径。使用包内的客户端会话启动组件时，按客户端布局将游戏文件放在 `USDOF` 子目录。
2. 在解压根目录运行以下命令。服务端会建立独立的 SQLite 游戏库并生成 GM 管理配置。
3. 打开 `gm_manager\gm-desktop.exe`，填入本机管理地址 `http://127.0.0.1:17890`，并使用 `instance\go-manager.json` 的 `token`。在启动窗口按 Ctrl+C 可结束游戏服务和 GM 后台。

```powershell
.\Start-90UD.cmd --pvf "D:\Game\Script.pvf"
```

也可以先运行 `.\Start-90UD.cmd --init-only`，再编辑 GM 配置。数据库和配置都保存在 `instance` 目录。移动解压目录后，更新 GM 配置中指向该目录的绝对路径。

## 让玩家连接

- 使用配套的玩家登录器。构建入口和桥接模块说明见[仓库 README](../README.md)。为实例设置自己的登录地址、证书和构建参数。
- 在 GM 配置中填写 `launcher_listen`、`launcher_public_host`、`launcher_certificate` 和 `launcher_key`。使用有效的 HTTPS 证书及至少 2048 位的 RSA 私钥。`launcher_public_host` 填写供玩家连接的 IPv4 地址。启动脚本默认在本机提供游戏和管理服务。GM 后台通过回环地址将登录请求交给游戏进程。
- 首次开放玩家登录时，在 GM 后台设置注册策略。需要向玩家提供配套 PVF 下载或加载密钥时，在 GM 的 PVF 管理中登记自己的版本、文件 SHA-256、资源地址和密钥。
- 跨机器连接时，启动脚本的 `--host` 指定频道和游戏的绑定 IPv4 地址，`--advertise-host` 指定玩家可到达的 IPv4 地址。频道和游戏主端口可通过 `--channel-port`、`--game-port` 指定。请按网络环境配置访问规则。GM 管理地址与内部接口可继续使用回环地址。
- 跨网络组队可以配置并运行 `party_relay\party-relay.exe -config 路径`。参考[中继源码](../party_relay)中的配置字段，使用实例自己的证书和控制密钥。

源码提供对应的构建入口。源码 ZIP 适合二次开发，Windows 自建 ZIP 已包含启动所需的构建产物。客户端、`Script.pvf` 和对外服务使用的 TLS 证书由搭建者准备。
