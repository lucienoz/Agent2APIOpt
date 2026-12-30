# Agent2APIOpt（fnOS 薄外壳版）

`Agent2APIOpt` 是 [aimod-cc/Agent2API](https://github.com/aimod-cc/Agent2API) 的 fnOS 应用外壳（FPK）。
FPK 只打包一个纯 Go 编写的管理器（`agent2api-manager`），不内置上游内核；上游发布新版本后，
管理页会提示更新，**只有用户点击“立即更新”才会下载并切换内核**。

## 特性

- **飞牛桌面应用内页面（统一网关）**
  - 桌面入口「Agent2APIOpt」：通过 `/app/agent2apiopt` 在飞牛桌面内直接打开 Agent2API 面板（`allUsers`）。
  - 桌面入口「Agent2APIOpt 管理」：通过 `/app/agent2apiopt/manager` 打开管理器页面，仅管理员可见。
  - 管理器进程监听 `${TRIM_APPDEST}/agent2api.sock` 与 `${TRIM_APPDEST}/manager.sock`，
    按 fnOS 统一网关注入的 `X-Trim-Userid` / `X-Trim-Isadmin` 做身份校验。
- **两个端口（3065 对外直连，3066 仅本机）**
  - `3065`：Agent2API 本体（`agent2api-server` + 上游面板），由管理器守护启动，保留对外直连。
  - `127.0.0.1:3066`：Agent2APIOpt 管理页（状态、检查更新、手动更新、通道/代理配置、日志），仅监听本机回环地址，不对外网卡开放；请通过飞牛桌面「Agent2APIOpt 管理」入口访问。
- **不修改上游更新提示**：更新提示只出现在管理页，不向上游页面注入更新提示；
  统一网关只为上游面板做子路径/重定向/Cookie/前端请求路径适配。
- **不执行上游 `install.sh`**：只从上游发布包中提取 `agent2api-server` 和 `ui/**`，
  不会安装 `/opt/agent2api` 或 systemd 服务；所有文件都位于本应用自己的数据目录。
- **全新独立数据目录**：`/vol2/@appdata/agent2apiopt`（内部 appname 为小写 `agent2apiopt`，
  由 fnOS 通过 `TRIM_PKGVAR` 提供；应用中心显示名仍为 `Agent2APIOpt`）。
  不迁移、不读取、不修改旧 `Agent2API` 的数据目录；如需旧配置请自行核对后手动导入。
- **双通道**：稳定版 / Beta（含预发布版本），按完整 SemVer 比较；从 Beta 切回稳定版不会自动降级。
- **自动检查、手动更新**：按配置间隔检查更新源，只记录“有可用更新”并在管理页提示；更新动作必须由用户点击触发。
- **首次启动自动安装内核**：尚无内核时（`auto_install_on_empty=true`）自动下载当前通道最新版；
  若 `3065` 被旧 Agent2API 占用，会给出明确错误提示，不会强行终止其它进程。
- **下载校验**：强制 HTTPS 且限制下载域名；要求发布资产自带 `digest`（SHA-256）或同名 `.sha256` 资产，
  同时校验文件大小；任一校验失败即拒绝安装。
- **安全解压**：白名单方式解压（拒绝绝对路径、`..`、符号链接/硬链接、设备文件等），
  并跳过上游包内的 `install.sh`、systemd 单元等文件。
- **数据库备份与自动回滚**：切换前备份顶层 SQLite 文件到 `launcher/backups/<时间>-<旧版本>-to-<新版本>/`
  （`*.db`、`*.db-wal`、`*.db-shm`、`*.db-journal`、`*.sqlite*`）；
  新内核启动或 `/health` 健康检查失败时自动回滚到旧内核（**不回滚数据库**，避免丢失新版本写入的数据）。

## 更新日志

### v1.0.1

- 更新应用图标（霓虹双箭头，透明背景）
- 管理页 `3066` 端口改为仅监听 `127.0.0.1`，不再暴露到所有网卡
- 管理页通过飞牛桌面「Agent2APIOpt 管理」入口访问；`3065` Agent2API 后端仍保留对外监听
- 同步更新 README、管理页说明与 manifest 描述

### v1.0.0

- 首个版本：薄外壳随上游 Release 更新内核，`3065` 为 Agent2API 本体，`3066` 为管理页
- 支持稳定版 / Beta 通道、自动检查提示、手动点击更新、SHA-256 校验
- 更新前备份 SQLite 数据库，新内核启动失败自动回滚旧内核（不回滚数据库）

发布包与历史版本见 <https://github.com/lucienoz/Agent2APIOpt/releases>。

## 架构

```
fnOS  /  cmd/main  ──管理单个 PID──▶  agent2api-manager  (127.0.0.1:3066)
                                         ├─ 管理页 / API / 定时检查更新
                                         ├─ 统一网关 Socket → 反向代理 Agent2API 面板与管理页
                                         ├─ 守护 agent2api-server (:3065, 独立进程组)
                                         └─ 下载 → 校验 → 解压 → 备份 DB → 切换 → 健康检查 → 回滚
```

- `cmd/main start|stop|restart|status` 管理 `agent2api-manager` 的 PID 文件。
  `status` 返回 0 表示运行中、3 表示未运行（符合 fnOS 约定）。
- 管理器通过 `AGENT2API_PROXY_HOME=<TRIM_PKGVAR>` 让上游内核使用独立数据目录，
  通过 `AGENT2API_UI_DIR=<版本目录>/ui` 指向对应版本的面板文件；
  同时设置 `AGENT2API_SELF_UPDATE=0`、`AGENT2API_SYSTEMD_UPDATE=0`、`AGENT2API_WINDOWS_UPDATE=0`，
  禁止上游自行更新或安装服务。
- 管理器启动后端前会检查 `3065` 是否可用。若被占用（例如旧 Agent2API 仍在运行），
  管理页和后端错误信息会提示先停止占用 `3065` 的服务。
- 后端使用独立进程组；停止时先 SIGTERM，等待 65 秒后再 SIGKILL。
  健康检查为轮询 `http://127.0.0.1:3065/health`，HTTP 200 即就绪（上游返回 `degraded` 也视为已启动）。
- 守护线程在健康检查失败后按指数退避自动重启后端；更新期间暂停守护，避免拉到半更新的版本。

## 目录结构

仓库：

```
manager/                Go 管理器源码（仅标准库）及内嵌中文管理页 manager/web/
packaging/fnos/         FPK 模板：manifest、cmd/*、config/*、wizard/uninstall、ui/*、图标、License
scripts/build_fpk.py    构建脚本（交叉编译 + 打包 + 回读校验）
VERSION                 外壳版本号
dist/                   构建产物（不提交）
```

运行时数据目录（`TRIM_PKGVAR`，通常为 `/vol2/@appdata/agent2apiopt`）：

```
manager.pid / manager.log           cmd/main 管理的进程与标准输出日志
launcher/config.json                通道、检查间隔、代理、保留版本数等设置
launcher/state.json                 最近一次检查/更新状态
launcher/updater.log                更新与守护日志（管理页可查看）
launcher/backend.pid / backend.log  当前后端进程与上游日志
launcher/runtime/versions/<版本>/    解压后的内核（agent2api-server + ui/）
launcher/runtime/current -> versions/<版本>
launcher/staging/                   下载与临时解压目录
launcher/backups/<时间>-<旧>-to-<新>/  更新前的 SQLite 备份
```

`TRIM_PKGVAR` 下同时是上游内核的数据目录（`agent2api.db`、`ads.db` 等）。

## 生命周期管理

所有持久化数据（管理页配置 `launcher/config.json`、已下载内核、SQLite 数据库、日志与备份）
都位于 `TRIM_PKGVAR`（`/vol*/@appdata/agent2apiopt`），不写入 `target` / `etc` / `home`，
因此安装、升级、卸载与重装流程遵循以下约定：

- **安装 / 重装（`install_init` → `install_callback`）**
  - 脚本幂等，可重复执行；仅确保 `${TRIM_PKGVAR}/launcher` 存在。
  - 若检测到已有 `launcher/config.json` 或 `launcher/runtime/versions`，视为重装并提示，
    **保留**现有配置、内核版本、数据库和备份；已有内核不会重复下载。
  - 若为空数据目录，则按首次安装处理，首次启动自动下载当前通道最新版内核。
- **外壳升级（`upgrade_init` → `upgrade_callback`）**
  - 升级前提示 `TRIM_OLD_APPVER -> TRIM_APPVER`，升级只替换 `app.tgz` 中的管理器与 UI。
  - `TRIM_PKGVAR` 中的配置、内核版本、数据库与备份原样保留，不重新下载内核。
- **卸载（`uninstall_init` → `uninstall_callback`）**
  - 提供 `wizard/uninstall` 选项，默认 **保留配置与数据**；此时 fnOS 保留 `var` 目录，
    重新安装后自动恢复原有配置与内核。
  - 用户也可在卸载向导中显式选择 **删除全部配置与数据**，此时仅清理本应用
    `TRIM_PKGVAR` 目录内的内容（带路径安全校验，不影响旧 `Agent2API` 数据目录）。
  - 卸载始终由 fnOS 先停止应用，再执行脚本；不强制终止其它进程。
- **配置更新（`config_init` → `config_callback`）**
  - 本应用不使用 fnOS 应用设置向导，配置统一在管理页修改并写入 `launcher/config.json`，
    因此这两个脚本保持空操作（幂等）。
- **运行控制（`cmd/main`）**
  - 支持 `start|stop|restart|status`；`status` 返回 `0` 运行中、`3` 未运行。
  - `stop` 先向管理器发送 SIGTERM 并等待内核优雅退出（最多 95 秒），超时后 SIGKILL，
    并兜底清理本应用版本目录下残留的内核进程。

## 更新源与安全策略

更新源按顺序回退：

1. `https://cdn.agent2api.dev/agent2api/feeds/updates/releases.json`
2. `https://agent2api.dev/api/updates/releases.json`
3. `https://api.github.com/repos/aimod-cc/Agent2API/releases`
4. `https://api.github.com/repos/Agent2Builder/agent2api-releases/releases`

下载域名白名单：`cdn.agent2api.dev`、`agent2api.dev`、`github.com`、`api.github.com`、
`objects.githubusercontent.com`、`release-assets.githubusercontent.com`、`*.githubusercontent.com`；
仅允许 HTTPS（重定向目标同样校验，避免绕过白名单）。代理支持 `http`/`https`/`socks5`/`socks5h`。

## 构建

要求 Go（模块声明 `go 1.23`）与 Python 3（仅用标准库）。

```bash
# 运行测试并构建 amd64（fnOS platform=x86）
python3 scripts/build_fpk.py

# 同时构建 arm64（platform=arm）
python3 scripts/build_fpk.py --arch amd64 --arch arm64

# 跳过测试
python3 scripts/build_fpk.py --skip-tests
```

产物位于 `dist/Agent2APIOpt-<VERSION>-<arch>.fpk`。构建脚本会：

- 以 `CGO_ENABLED=0 GOOS=linux` 交叉编译 `agent2api-manager` 并注入 `main.managerVersion`；
- 生成 `app.tgz`（`bin/agent2api-manager`、`config/*`、`ui/config`、`ui/images/icon-64.png`、`ui/images/icon-256.png`）；
- 按架构改写 `manifest` 的 `version`/`platform` 并写入 `checksum = app.tgz 的 MD5`；
- 生成外层 FPK（`cmd/*` 为 0755），保存后重新解包校验结构、权限、ELF 架构、图标尺寸和校验和。

测试：

```bash
cd manager
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
```

可选的测试环境变量：`REAL_A2A_ARCHIVE=/path/to/agent2api-server-linux-amd64.tar.gz`
用于让解压测试跑真实上游发布包。

## 安装与升级注意

- 本包为**独立应用** `Agent2APIOpt`，不会自动卸载或迁移旧 `Agent2API`。
- 旧 `Agent2API` 默认也使用 `3065`，安装/启动前请先在 fnOS 应用中心停止旧 Agent2API，
  否则管理器会报告端口被占用。确认不需要后再自行卸载旧应用。
- 首次启动时若数据目录内没有内核，会自动从当前通道（默认稳定版）下载最新版；
  需要代理可在 `3066` 管理页配置保存后重新检查/更新。
- 飞牛桌面入口使用统一网关；仍然可以直接访问 `http://<飞牛IP>:3065/`（Agent2API）。
  管理页 `3066` 仅监听 `127.0.0.1`，请通过飞牛桌面「Agent2APIOpt 管理」入口访问，
  或在飞牛本机通过 `http://127.0.0.1:3066/` 访问。页面桥接会把 `Authorization` 鉴权头转为
  `x-api-key`，以适配飞牛网关与 Agent2API 的鉴权方式。
- 外壳（FPK）升级只替换 `app.tgz` 内容，`TRIM_PKGVAR` 中的内核版本、配置、数据库和备份都会保留。
- 卸载应用默认保留 `TRIM_PKGVAR` 中的配置、内核版本与数据库，重新安装后自动恢复；
  卸载向导中也可选择删除全部配置与数据（仅清理本应用数据目录）。
- `LICENSE.upstream` 为上游 AGPL-3.0 许可证全文；本包不放置 `LICENSE` 文件，
  避免 fnOS 安装时弹出额外的隐私协议确认页。上游内核对应的完整源码见
  <https://github.com/aimod-cc/Agent2API>。
