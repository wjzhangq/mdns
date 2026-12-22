# mdns

纯 Go 实现的局域网 mDNS 主机名注册与节点发现工具，**不依赖 CGO**（`CGO_ENABLED=0` 即可交叉编译）。

- **服务节点**：每台提供服务的机器运行 `mdnsd <主机名> [端口...]`，把 `<主机名>.local` 发布到 mDNS，系统自带解析器可直接解析（无需改 hosts、无需本地 DNS 代理）。
- **节点互相同步**：各节点在独立的组播通道上同步注册表，新设备一次请求即可枚举全网已注册主机、原始主机名、别名和 TCP 端口状态。
- **消费节点**：不带主机名的 `mdnsd` 只在本机内存中缓存注册表，不对外发布、不响应查询。
- **客户端**：`mdns-cli` 提供 `list` / `query` / `doctor`，可查看主机、IP、端口状态，并对比系统解析与客户端解析结果。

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

```bash
# 服务节点：发布 dev-01.local，对外 TCP 端口 8080、3000
mdnsd dev-01 8080,3000 --name "构建机01" --domain dev-01.corp

# 消费节点：仅在内存缓存注册表，不被发现
mdnsd

# 安装为系统服务（Linux 需 sudo；Windows 需管理员；macOS 为用户级 LaunchAgent）
mdnsd service install -- dev-01 8080,3000 --name "构建机01" --domain dev-01.corp
mdnsd service uninstall

# 客户端
mdns-cli list
mdns-cli query dev-01              # 也支持 dev-01.corp / 显示名称 / 原始主机名
mdns-cli query dev-01 --verify-ports
mdns-cli doctor
mdns-cli list --json
```

常用参数：`--name`、`--domain`、`--ip`、`--iface`、`--sync-interval`（默认 30s）、`--port-check`（默认 15s）、`--group`、`--state-dir`。无配置文件，全部通过命令行传入。

说明：

- 只支持 TCP 端口探测；仅监听 `127.0.0.1` 的端口记为 `closed`，必须能从对外 IP 连上才算 `open`。
- 自动筛选承载默认路由的物理/无线网卡，屏蔽 docker、veth、bridge、utun、tailscale 等虚拟网卡；可用 `--iface` 显式指定。
- 主机名冲突时自动追加 `-2`、`-3` 后缀。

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
cmd/mdnsd/       守护进程：服务模式 / 消费模式 / 服务安装
cmd/mdns-cli/    客户端：list / query / doctor
internal/config/ 命令行参数解析
internal/registry/ 注册表数据模型与合并、过期
internal/mdns/   纯 Go mDNS 报文、responder、querier
internal/sync/   节点同步通道（Announce / Snapshot / Bye）
internal/ports/  TCP 端口探测
internal/client/ 客户端查询逻辑
internal/platform/ 网卡筛选、默认路由、解析提示（按 OS 分文件）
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
- 公用网络下的 Windows 可能禁用 mDNS 解析：切换为专用网络，或设置注册表 `HKLM\SYSTEM\CurrentControlSet\Services\Dnscache\Parameters\EnableMulticast=1`。
- 组播需二层可达；Wi-Fi 客户端隔离或交换机 IGMP snooping 会阻断发现，可用 `mdns-cli doctor` 排查。
