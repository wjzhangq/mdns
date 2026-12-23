# mdns

纯 Go 实现的局域网 mDNS 主机名注册与节点发现工具，**不依赖 CGO**（`CGO_ENABLED=0` 即可交叉编译）。

- **服务节点**：`mdnsd serve` 把主机名发布到 mDNS，并在独立的组播通道上同步注册表；端口可标注服务类型（如 `openai-compatible`、`video`），供服务发现。
- **节点互相同步**：各节点同步注册表，一次查询即可枚举全网已注册主机、原始主机名、别名、端口、服务类型和 TCP 端口状态。
- **消费节点**：`mdnsd consume` 只在本机内存中缓存注册表，不对外发布、不响应查询。
- **客户端**：`mdns-cli` 提供 `list` / `query` / `monitor` / `doctor`，是一次性无状态的前台客户端（不常驻、不依赖本机 daemon，也不会安装成系统服务）；`list` 直接列出域名、端口、服务类型与端口是否打开，`monitor` 持续监控注册表/DNS 记录变化。

完整设计见 [plan.md](plan.md)，协议与跨平台代码布局见 [docs/design.md](docs/design.md)。

## 支持平台

| 平台 | 构建目标 | 系统服务托管 |
|---|---|---|
| Windows x64 | `windows/amd64` | 计划任务（SYSTEM 登录时启动） |
| Linux x64 | `linux/amd64` | systemd |
| Linux ARM64 | `linux/arm64` | systemd |
| macOS ARM64 | `darwin/arm64` | launchd（LaunchAgent） |

`.local` 解析依赖系统内置 mDNS：macOS Bonjour 开箱即用；Windows 10 1803+ 需网络为「专用网络」；Linux 需 `systemd-resolved`（`MulticastDNS=yes`）或 `nss-mdns`。`mdns-cli doctor` 会打印对应提示。

## 使用

### 服务节点

```bash
# 主机名缺省取本机 hostname（规整为合法 DNS label），自动选网卡
mdnsd serve --service 8080:openai-compatible

# 指定物理网卡与网卡地址，缩小发布/访问范围
mdnsd serve --iface en0 --ip 192.168.1.20 \
  --service 8080:openai-compatible --service 5173:video

# 显式指定主机名、域名；同一端口可标注多个服务类型
mdnsd serve --host dev-01 --domain dev-01.corp --name "构建机01" \
  --service 22:ssh --service 8080:http,openai-compatible
```

### 消费节点

```bash
mdnsd consume                 # 自动选网卡，仅在内存缓存注册表
mdnsd consume --iface en0     # 指定网卡
```

### 安装为系统服务

```bash
# Linux 需 sudo；Windows 需管理员；macOS 为用户级 LaunchAgent
mdnsd service install -- serve --iface en0 --ip 192.168.1.20 \
  --service 8080:openai-compatible --service 5173:video
mdnsd service uninstall
```

### 客户端与简单服务发现

```bash
mdns-cli list                        # 域名、端口、服务类型、端口是否打开
mdns-cli list --type video --open    # 只看开放的视频服务
mdns-cli list --domain dev-01.corp   # 按域名筛选
mdns-cli list --json                 # 结构化输出
mdns-cli query dev-01                # 也支持 dev-01.corp / 显示名称 / 原始主机名
mdns-cli query dev-01 --verify-ports # 从本机实际拨号复核
mdns-cli query dev-01 --no-refresh   # 跳过标准 mDNS 刷新，仅查询
mdns-cli monitor                     # 持续监控变化，表格随变更刷新
mdns-cli doctor
```

`mdns-cli query` 在输出前会通过标准 mDNS（默认 5353，组播应答）刷新匹配主机的记录，并触发一次系统解析，让本机系统 mDNS 缓存尽快跟上；这只是 best-effort 刷新，不修改 hosts、不刷全局系统 DNS 缓存、不伪造记录，也不影响 `mdns-cli` 的无状态特性。`--no-refresh` 可跳过该步骤用于对比。

`mdns-cli monitor` 是前台只读监控：启动时拉一次快照，之后监听同步通道的 `announce` / `bye` 实时捕获新增、IP/服务/端口状态变化和移除，并默认每 30s 重新对账一次防止丢包漏变更；表格带 `UPDATED` 列（条目的更新时间），仅在有内容变化时重绘（`--interval` 可调对账周期，默认监控全部节点，也支持 `--type` / `--open` / `--domain` 过滤）。不做 JSON 流输出。

`mdns-cli list` / `monitor` 每个「主机 × 服务类型」占一行（`monitor` 额外带 `UPDATED` 列）：

| 列 | 说明 |
|---|---|
| `HOSTNAME(.local)` | mDNS 域名。主机名冲突时自动追加 `-2`、`-3` 后缀 |
| `DOMAIN` | `--domain` 设置的域名，未设置为 `-` |
| `PORT` | 服务 TCP 端口 |
| `SERVICE` | 服务类型，未标注为 `-` |
| `STATE` | `open` / `closed`（端口是否打开） |
| `IP` | 对外发布的地址 |

筛选参数 `--type`（可重复或用逗号分隔多个类型）、`--open`、`--domain` 可与 `--json` 组合使用。

## mdnsd serve 参数

| 参数 | 说明 |
|---|---|
| `--host <label>` | 主机名标签，可选；缺省取 `os.Hostname()`，转小写、非法字符替换为 `-`、去掉首尾 `-`、截断到 63 字符。规整后为空时报错，需显式指定 |
| `--iface <name>` | 物理网卡，可重复或逗号分隔；缺省自动筛选承载默认路由的网卡并排除 docker、veth、bridge、utun、tailscale 等虚拟网卡。显式指定时允许非白名单接口，但仍须 up 且有可用地址 |
| `--ip <addr>` | 只发布这些网卡地址，可重复；必须属于所选网卡（只给 `--ip` 时自动选择拥有该地址的网卡）。缺省发布所选网卡全部可用地址 |
| `--service <spec>` | 可重复：`<port>[:<type>[,<type>...]]`，例如 `8080:openai-compatible`、`8080:http,openai-compatible`、`22`（无类型） |
| `--name` | 显示名称 |
| `--domain` | 域名 |
| `--sync-interval` | 同步周期，默认 30s |
| `--port-check` | 端口探测周期，默认 15s |
| `--group` / `--mdns-port` / `--sync-port` | 组播组与端口，一般无需修改 |
| `--state-dir` | 状态目录（节点 origin 持久化） |

服务类型约定：

- 小写字母、数字开头，可含 `.` `_` `-`，最长 32 字符；不设封闭枚举。
- 推荐值：`http`、`https`、`ssh`、`openai-compatible`、`video`、`rtsp` 等。
- 同一端口可挂多个类型，共用一个端口开关状态。

说明：

- 只支持 TCP 端口；探测范围为实际发布的 IP（`--ip` 收窄后只拨这些地址）。
- 仅监听 `127.0.0.1` 的端口记为 `closed`，必须能从对外 IP 连上才算 `open`。
- 无配置文件，全部通过命令行传入。

## 从旧语法迁移

旧的位置参数语法已移除，改为显式子命令：

| 旧写法 | 新写法 |
|---|---|
| `mdnsd dev-01 8080,3000 --name "构建机01"` | `mdnsd serve --host dev-01 --service 8080 --service 3000 --name "构建机01"` |
| `mdnsd dev-01 8080 --domain dev-01.corp` | `mdnsd serve --host dev-01 --service 8080 --domain dev-01.corp` |
| `mdnsd`（消费模式） | `mdnsd consume` |
| `mdnsd service install -- dev-01 8080` | `mdnsd service install -- serve --host dev-01 --service 8080` |

不指定 `--host` 时主机名取本机 hostname。

## 构建

依赖：Go 1.24+。全程纯 Go，设置 `CGO_ENABLED=0`：

```bash
make build          # 当前平台 -> bin/<os>-<arch>/
make build-all      # darwin(arm64/amd64)、linux(amd64/arm64)、windows(amd64)
make cross-check    # 三平台编译检查
make test           # 单元与集成测试
```

或直接：

```bash
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o mdnsd.exe ./cmd/mdnsd
```

## 发布

推送 `v*` 标签触发 GitHub Actions（`.github/workflows/release.yml`）：

```bash
git tag v1.0.0
git push origin v1.0.0
```

工作流会以 `CGO_ENABLED=0` 编译 Windows x64、Linux x64、Linux ARM64、macOS ARM64 四个版本，每个版本将 `mdnsd`、`mdns-cli`、`README.md` 打成一个 zip 及对应 `.sha256`，并发布到该标签的 GitHub Release。`workflow_dispatch` 可手动触发构建（仅产出 artifacts，不发布 Release）。

## 目录结构

```
cmd/mdnsd/       守护进程：serve / consume / 服务安装
cmd/mdns-cli/    客户端：list / query / doctor
internal/config/ 命令行参数解析、主机名规整、服务类型校验
internal/registry/ 注册表数据模型与合并、过期
internal/mdns/   纯 Go mDNS 报文、responder、querier
internal/sync/   节点同步通道（Announce / Snapshot / Bye）
internal/ports/  TCP 端口探测
internal/client/ 客户端查询逻辑、服务类型筛选
internal/platform/ 网卡筛选、默认路由、按地址选网卡、解析提示（按 OS 分文件）
internal/netutil/  socket 复用与组播出口（按 OS 分文件）
internal/service/  系统服务安装（按 OS 分文件）
docs/design.md   协议与记录格式
```

## 平台特定代码

不同操作系统的差异代码通过 build tag 分文件编写、按目标平台分别编译：

| 关注点 | Linux | macOS | Windows |
|---|---|---|---|
| 网卡筛选 / 默认路由 / 解析提示 | `internal/platform/iface_linux.go` | `iface_darwin.go` | `iface_windows.go` |
| Socket 复用 / 组播出口 | `internal/netutil/net_unix.go` + `reuse_linux.go` | `net_unix.go` + `reuse_darwin.go` | `internal/netutil/net_windows.go` |
| 服务托管 | `internal/service/service_linux.go` | `service_darwin.go` | `service_windows.go` |

## 注意

- mDNS 与同步协议默认信任局域网，同网段可伪造记录；v1 不做认证。
- 公网/防火墙后无法从本机验证真实可达性：`open` 表示本机发布地址上可连，真实外部可达性请用 `mdns-cli query --verify-ports` 从其他节点复核。
- 混跑旧版本节点时，旧节点转发快照可能丢弃服务类型字段，建议全网使用同一版本。
- 公用网络下的 Windows 可能禁用 mDNS 解析：切换为专用网络，或设置注册表 `HKLM\SYSTEM\CurrentControlSet\Services\Dnscache\Parameters\EnableMulticast=1`。
- 组播需二层可达；Wi-Fi 客户端隔离或交换机 IGMP snooping 会阻断发现，可用 `mdns-cli doctor` 排查。
