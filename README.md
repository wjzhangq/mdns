# mdns

纯 Go 实现的局域网 mDNS 主机名注册与节点发现工具，**不依赖 CGO**（`CGO_ENABLED=0` 即可交叉编译）。

- **服务节点**：`mdnsd serve` 把主机名发布到 mDNS，并在独立的组播通道上同步注册表；端口可标注服务类型（如 `openai-compatible`、`video`），供服务发现。
- **节点互相同步**：各节点同步注册表，一次查询即可枚举全网已注册主机、原始主机名、别名、端口、服务类型和 TCP 端口状态。
- **消费节点**：`mdnsd consume` 只在本机内存中缓存注册表，不对外发布、不响应查询；同时持续刷新本机系统 mDNS 缓存，让本机程序（浏览器、ssh、curl）直接用 `<host>.local` 访问注册表里的主机。
- **客户端**：`mdns-cli` 提供 `list` / `query` / `monitor` / `doctor`，是一次性无状态的前台客户端（不常驻、不依赖本机 daemon，也不会安装成系统服务）；`list` 直接列出域名、端口、服务类型与端口是否打开，`monitor` 持续监控注册表/DNS 记录变化。

完整设计见 [plan.md](plan.md)，协议与跨平台代码布局见 [docs/design.md](docs/design.md)。

## 支持平台

| 平台 | 构建目标 | 系统服务托管 |
|---|---|---|
| Windows x64 | `windows/amd64` | 计划任务（SYSTEM，开机启动，进程退出后 1 分钟内重新拉起） |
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

消费节点的意义是让**本机**直接使用 `.local` 域名：

- 注册表里出现新主机或 IP 变化时，立即用标准 mDNS（源端口 5353，组播应答）批量发出 A 查询（只查 IPv4），系统 responder（Bonjour / systemd-resolved / Windows DNS Client）随之缓存应答；再触发一次系统解析（只保留 IPv4）。
- 之后每 60s 对全部主机续期一次（每秒最多 32 个主机），避免系统缓存过期。
- 只在新增或变化时写日志，例如 `refresh: dev-01.local -> [192.168.1.20]`。
- 本机 `127.0.0.1:<sync-port>`（TCP）提供只读状态，`mdns-cli doctor` 用它显示 “Local daemon”。

### 安装为系统服务

```bash
# Linux 需 sudo；Windows 需管理员；macOS 为用户级 LaunchAgent
mdnsd service install -- serve --iface en0 --ip 192.168.1.20 \
  --service 8080:openai-compatible --service 5173:video
mdnsd service install -- consume     # 消费节点也可装成服务
mdnsd service status                 # 托管状态 + 本机 daemon 状态（模式、PID、运行时长、主机数、冲突）
mdnsd service restart
mdnsd service logs -n 100 -f         # 查看/跟随日志
mdnsd service uninstall
```

| 平台 | `status` / `restart` | 日志 |
|---|---|---|
| Linux（以 `DynamicUser` 非 root 用户运行，带 `--log-file` / `--state-dir` 时以 root 运行） | `systemctl status` / `systemctl restart` | journald（`journalctl -u mdnsd.service`） |
| macOS | `launchctl print` / `launchctl kickstart -k` | `~/Library/Logs/mdnsd.log`（旧版 `/tmp/mdnsd.*.log` 兜底） |
| Windows | `schtasks /Query` / `/End` + `/Run` | `%ProgramData%\mdnsd\mdnsd.log`（安装时自动加 `--log-file`） |

重复执行 `service install` 会用新参数重启服务。

Linux 上的非 root 服务用户与安装者无关，只按“其他用户”的权限访问二进制：二进制本身和它所在的每一级目录都要有 o+x。不满足时（例如 `go install` 装到 0750 的 home 下的 `~/go/bin/mdnsd`，或 `/root` 下），`service install` 会报错并指出是哪个路径，请先把二进制移到 `/usr/local/bin` 等位置。

`--log-file <path>` 让日志同时写入文件（超过 10MB 轮转为 `.1`）。

### 客户端与简单服务发现

```bash
mdns-cli list                        # 域名、端口、服务类型、端口是否打开
mdns-cli list --type video --open    # 只看开放的视频服务
mdns-cli list --domain dev-01.corp   # 按域名筛选
mdns-cli list --json                 # 结构化输出
mdns-cli list --no-verify            # 跳过本机可达性检查
mdns-cli list --peer 10.8.0.5        # 额外向其他网段的服务节点要快照
mdns-cli query dev-01                # 也支持 dev-01.corp / 显示名称 / 原始主机名
mdns-cli query dev-01 --verify-ports # 从本机实际拨号复核
mdns-cli query dev-01 --no-refresh   # 跳过标准 mDNS 刷新，仅查询
mdns-cli monitor                     # 持续监控变化，表格随变更刷新
mdns-cli doctor                        # --iface 可指定检查的网卡
```

`mdns-cli query` 在输出前会通过标准 mDNS（默认 5353，组播应答）刷新匹配主机的 A 记录（IPv4），并触发一次系统解析，让本机系统 mDNS 缓存尽快跟上；这只是 best-effort 刷新，不修改 hosts、不刷全局系统 DNS 缓存、不伪造记录，也不影响 `mdns-cli` 的无状态特性。`--no-refresh` 可跳过该步骤用于对比。

`mdns-cli monitor` 是前台只读监控：启动时拉一次快照，之后监听同步通道的 `announce` / `bye` 实时捕获新增、IP/服务/端口状态变化和移除，并默认每 30s 重新对账一次防止丢包漏变更；表格带 `UPDATED` 列（条目的更新时间），仅在有内容变化时重绘（`--interval` 可调对账周期，默认监控全部节点，也支持 `--type` / `--open` / `--domain` 过滤）。不做 JSON 流输出。

`mdns-cli list` / `monitor` 每个「主机 × 服务类型」占一行（`monitor` 额外带 `UPDATED` 列）：

| 列 | 说明 |
|---|---|
| `HOSTNAME(.local)` | mDNS 域名。主机名冲突时自动追加 `-2`、`-3` 后缀 |
| `DOMAIN` | `--domain` 设置的域名，未设置为 `-` |
| `PORT` | 服务 TCP 端口（端口只用于确认服务存在） |
| `SERVICE` | 服务类型，未标注为 `-` |
| `STATE` | `open` / `closed`（端口是否打开）；主机名有冲突时追加 `CONFLICT` |
| `IP` | 对外发布的 IPv4 地址，按本机可达性排序并标记 |
| `UPTIME` | 该节点 `mdnsd` 已运行时长 |

**多 IP 可达性**：一台主机可能发布多个地址（有线 + Wi-Fi、多网卡），`list` 默认从本机对每个 IP 拨该主机最多 2 个 `open` 端口（单次 300ms，总预算 2s，并发 32），可达的 IP 排在前面：

- `*`：本机可连通；
- `?`：未验证（该主机没有 `open` 端口可拨，或 2s 预算内没拨完）；
- 无标记：拨号失败，本机走不通这个地址。

`--open` 同时排除所有 IP 都拨号失败的主机（未验证的保留）；`--no-verify` 跳过检查，按发布顺序显示。`--json` 中每个条目带 `reachable_ips` 与 `reachability`（`reachable` / `unreachable` / `same-subnet` / `unverified`）。

**主机名冲突只做标记**：两个节点（不同 origin）在 TTL 内声明同一主机名，或同一 origin 的 `seq` 突增超过 1000 时，条目被标记 `duplicate-hostname` / `seq-jump`。合并规则不变（仍是高 `seq` 胜出），`mdns-cli query` 列出每个声明者的 origin、IP、seq，`doctor` 汇总冲突，`mdnsd` 日志记录一次（本节点自己的声明标注 `(self)`）。

**生命周期**：条目带 `started_at`（daemon 启动时间，`UPTIME` 由此计算）；每个服务带 `changed_at`（端口状态最近一次变化）。`query` 显示 `checked X, open since Y`；节点重启后（`started_at` 更新）即使 `seq` 从头开始也会被接受，`monitor` 显示 `restarted`、`ips a->b`、`8080 closed->open` 等变化说明。

筛选参数 `--type`（可重复或用逗号分隔多个类型）、`--open`、`--domain` 可与 `--json` 组合使用。

## 跨网段（VLAN / VPN）

组播不跨路由，默认只发现本网段。按需求分三层：

1. **同网段**：无需配置。
2. **只需要发现（list / query）**：给节点加 `--peer <host>[:port]`（可重复或逗号分隔，缺省端口为 `--sync-port`）。
   - `mdnsd serve --peer 10.8.0.5`：周期向对端拉取聚合快照，并把自己的 announce / bye 单播推给对端；两个网段的注册表因此互通，本网段的 `mdns-cli list` 无需任何参数就能看到对端网段的主机。
   - `mdnsd consume --peer 10.8.0.5`：只拉取，不推送。
   - `mdns-cli list --peer 10.8.0.5`：临时向对端要一次快照，不依赖本网段有 daemon。
   - 对端必须是 `serve` 节点（消费节点不应答快照），UDP 同步端口可达，且中间无 NAT（应答地址须与请求源 IP 一致）。
3. **还要本机系统解析 `<host>.local`**：在本网段跑一个 `mdnsd consume --peer <对端> --proxy-publish`。它把**从 peer 学到、且所有地址都不在本机任何子网内**的主机，以 mDNS 记录发布到本网段（TXT 带 `via=<代理 origin>`），本网段所有主机都能解析；对端主机消失时发送 goodbye 撤回。最多代理 64 个主机；只代理同步通道学到的条目，从不转发 mDNS 记录，因此两端都开代理也不会成环。解析到的仍是对端真实 IP，需要路由可达。

本网段查询和 daemon 启动时，优先由 3 个服务节点返回完整快照，其他服务节点返回注册表摘要。若收到尚未覆盖的摘要，再向持有不同版本的节点请求快照；若不足 3 个节点交付完整快照，则向所有节点重试。摘要对账依赖参与节点支持新协议且报文能及时送达，不能保证丢包时单次查询一定完整。

转发的条目带 `age_ms`（距 origin 上次被直接听到的时间），接收方据此计算过期，节点下线后不会被互相转发“续命”。

`mdns-cli doctor` 在本机组播自检正常、却没有任何节点应答时，提示常见原因：AP/客户端隔离、IGMP snooping 缺少 querier、节点在其他网段（改用 `--peer`）。

## 共享 DNS 代理（`--system-dns`，Linux 实验功能）

`mdnsd consume --system-dns` 或 `mdnsd serve --system-dns` 启动 UDP/TCP 53 监听。原 `--docker` 参数已移除，已有服务需更新启动参数。

不需要以 root 运行，只需要绑定 53 端口的 `CAP_NET_BIND_SERVICE` 能力。两种启动方式：

1. **推荐：`sudo mdnsd service install -- serve --system-dns`**（或 `consume`）。安装本身要 sudo（写入 `/etc/systemd/system`），但生成的 systemd 单元以 `DynamicUser=yes` 的临时非 root 用户运行，只保留 `CAP_NET_BIND_SERVICE`，并设置 `NoNewPrivileges=yes`（不带 `--system-dns` 的服务不授予任何能力）。节点 ID 仍保存在 `StateDirectory`（systemd 自动迁到 `/var/lib/private/mdnsd` 并修正属主）。日志进 journald。该沙箱下除状态目录外文件系统只读，因此带 `--log-file` 或 `--state-dir` 安装时单元仍以 root 运行（与旧版相同）；二进制也不能放在 `/tmp`、`/var/tmp`（服务有私有 `/tmp`），或其他用户无法执行的路径下（见上文），安装时会报错。
2. **前台运行**：先执行一次 `sudo setcap cap_net_bind_service=+ep "$(command -v mdnsd)"`，之后普通用户直接运行 `mdnsd serve --system-dns`。替换或升级二进制后 setcap 会失效，需要重新执行。未授权时不会退出：日志和 `mdnsd service status` 会给出 `permission denied binding port 53; grant once: sudo setcap ...` 提示，并每 2 秒重试。
   **风险**：能力加在文件上，本机任何能执行这个二进制的用户都能用它绑定 1024 以下的任意端口，包括在服务启动前抢先占用 :53，替宿主机和容器应答 `.local` 或转发查询。多用户主机请改用上面的 `service install`；确需 setcap 时，至少限制可执行的用户组，例如 `sudo chown root:mdnsd mdnsd && sudo chmod 750 mdnsd`（这样收紧后的二进制不能再用于 `service install`）。

容器使用 `--dns` 指向 docker0 的 IPv4 地址：

```bash
docker run --rm --dns 172.17.0.1 alpine nslookup dev-01.local
```

这个地址取自 docker0 接口：默认是 `172.17.0.1`，随 `/etc/docker/daemon.json` 的 `bip` 变化。mdnsd 每 2 秒检查一次，地址变化时重新监听，并在启动和每次变化时打印要用的值，以日志为准：

```
system dns (bridge): listening on 172.17.0.1:53; containers: docker run --dns 172.17.0.1
```

默认 bridge 和自定义 bridge 网络上的容器都能访问该地址；自定义网络中 Docker 内置 DNS（127.0.0.11）会把 `--dns` 作为上游转发过去。

**本阶段只启动代理，不替换系统 DNS**，包括通过 `service install` 启动时。不会修改 Docker、系统解析配置或防火墙。宿主机可用 `dig @127.0.0.1 dev-01.local` 和 `dig @127.0.0.1 example.org` 显式验证。`mdnsd service status` 显示监听情况。

- 回环监听独立于 `docker0`。网桥存在时也监听其 IPv4 地址，允许容器网桥子网来源；容器内的 `127.0.0.1` 不是宿主机。默认 bridge 和 Compose 自动继承均未验证，不保证容器自动生效。
- 仅按注册主机名解析 `<host>.local`，A 记录 TTL 10 秒；已知主机的 AAAA 返回空成功，未知 `.local` 返回 NXDOMAIN，不转发。普通域名使用启动时读取的 `/etc/resolv.conf` 上游，不跟随 VPN 或网络切换。
- 请勿将系统唯一 DNS 指向此实验服务：尚无持久上游备份和崩溃恢复，重启后可能失去普通域名解析。Windows、Docker Desktop 暂不支持。

## mdnsd serve 参数

| 参数 | 说明 |
|---|---|
| `--host <label>` | 主机名标签，最多 60 个 ASCII 字符，为冲突后缀预留 3 字节；缺省取 `os.Hostname()`，转小写、非法字符替换为 `-`、去掉首尾 `-`、截断到 60 字符。规整后为空时报错，需显式指定 |
| `--iface <name>` | 物理网卡，可重复或逗号分隔；缺省自动筛选承载默认路由的网卡并排除 docker、veth、bridge、utun、tailscale 等虚拟网卡。显式指定时允许非白名单接口，但仍须 up 且有可用地址。启动时没有可用网卡会写日志并每 5 秒重试，运行中每 30 秒检查一次网卡和地址变化 |
| `--ip <addr>` | 只发布这些 IPv4 地址，可重复；IPv6 会报错（`only IPv4 is supported`）。必须属于所选网卡（只给 `--ip` 时自动选择拥有该地址的网卡）。缺省发布所选网卡全部可用 IPv4 地址 |
| `--service <spec>` | 可重复：`<port>[:<type>[,<type>...]]`，例如 `8080:openai-compatible`、`8080:http,openai-compatible`、`22`（无类型） |
| `--name` | 显示名称，最多 250 字节 |
| `--domain` | 域名，最多 248 字节 |
| `--sync-interval` | 同步周期，默认 30s。各节点可以不同：公告里带有自己的有效期（3 个周期），接收方按它判断过期 |
| `--port-check` | 端口探测周期，默认 15s |
| `--group` / `--mdns-port` / `--sync-port` | 组播组与端口，一般无需修改 |
| `--state-dir` | 状态目录（节点 origin 持久化）。缺省依次使用 systemd 提供的 `$STATE_DIRECTORY`（`/var/lib/mdnsd`）、用户配置目录下的 `mdnsd`；无法写入时日志会告警，此时每次启动都会被当作新节点 |
| `--peer <host[:port]>` | 其他网段的服务节点，可重复或逗号分隔；`serve` / `consume` 均可用，见「跨网段」 |
| `--log-file <path>` | 日志同时写入文件（10MB 轮转）；`serve` / `consume` 均可用 |
| `--system-dns` | 为宿主机与容器提供 DNS 监听，默认关闭，仅 Linux；`serve` / `consume` 均可用，见「共享 DNS 代理」 |

`mdnsd consume` 接受 `--iface`、`--group` / `--mdns-port` / `--sync-port`、`--sync-interval`、`--state-dir`、`--peer`、`--log-file`、`--system-dns`，以及仅消费模式可用的 `--proxy-publish`（需配合 `--peer`）。

**配置长度限制**：每个 TXT 字符串（含 `key=`）最多 255 个 UTF-8 字节。重复的 `--service` 合并后，`ports=` 和 `svc=` 两个完整列表分别计算，包含端口、类型、状态和分隔符。超限在启动或安装服务前报错，不截断或自动拆分。升级前请检查已有配置。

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
make build-all      # darwin(arm64)、linux(amd64/arm64)、windows(amd64)
make cross-check    # 三平台编译检查
make test           # 单元与集成测试
make e2e-systemdns  # --system-dns 端到端（仅 Linux，需 root、systemd、Docker、dnsutils）
```

端到端脚本会临时安装 `mdnsd` systemd 服务并改写 `/etc/resolv.conf`（退出时恢复），请只在一次性测试机或 CI 上运行。

`mdnsd --version` / `mdns-cli --version` 显示版本：`make` 构建取自 `git describe`，Release 取自标签。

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

工作流会以 `CGO_ENABLED=0` 编译 Windows x64、Linux x64、Linux ARM64、macOS ARM64 四个版本，每个版本将 `mdnsd`、`mdns-cli`、`README.md`、`LICENSE` 打成一个 zip 及对应 `.sha256`，并发布到该标签的 GitHub Release。`workflow_dispatch` 可手动触发构建（仅产出 artifacts，不发布 Release）。

## 目录结构

```
cmd/mdnsd/       守护进程入口：serve / consume / service install|uninstall|status|restart|logs
cmd/mdns-cli/    客户端：list / query / monitor / doctor
internal/daemon/ 守护进程运行逻辑：发布、消费、网卡监控、节点标识
internal/config/ 命令行参数解析、主机名规整、服务类型校验
internal/registry/ 注册表数据模型与合并、过期、冲突标记
internal/mdns/   纯 Go mDNS 报文、responder、querier
internal/sync/   节点同步通道（Announce / Snapshot / Bye）与 --peer 单播
internal/ports/  TCP 端口探测
internal/refresh/ 消费模式刷新本机系统 mDNS 缓存
internal/proxy/  consume --proxy-publish 代理发布
internal/systemdns/ --system-dns 共享 DNS（仅 Linux 可用）
internal/status/ 本机回环状态端点
internal/client/ 客户端查询逻辑、服务类型筛选、IP 可达性、monitor
internal/platform/ 网卡筛选、默认路由、按地址选网卡、解析提示（按 OS 分文件）
internal/netutil/  socket 复用与组播出口（按 OS 分文件）
internal/service/  系统服务安装（按 OS 分文件）
internal/version/  版本号
internal/testnet/  测试用网卡与网络命名空间
scripts/e2e-systemdns.sh  --system-dns 端到端测试（Linux + systemd + Docker）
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
- 混跑旧版本节点时，旧节点转发快照可能丢弃服务类型字段，建议全网使用同一版本。旧节点可能不返回摘要或忽略应答数量限制，建议同时升级桥接节点、本网段服务节点和客户端。
- 公用网络下的 Windows 可能禁用 mDNS 解析：切换为专用网络，或设置注册表 `HKLM\SYSTEM\CurrentControlSet\Services\Dnscache\Parameters\EnableMulticast=1`。
- macOS 15 起，程序需要「本地网络」权限才能收发组播，否则发送时报 `no route to host`。从「终端」或 SSH 运行以及以 root 运行不受限制，但 `service install` 安装的 LaunchAgent 受限制：请在「系统设置 > 隐私与安全性 > 本地网络」中允许 `mdnsd`；列表里没有它时，可改为在「终端」中前台运行。日志中的组播自检告警会提示这个问题。
- 组播需二层可达；Wi-Fi 客户端隔离或交换机 IGMP snooping 会阻断发现，可用 `mdns-cli doctor` 排查；跨网段用 `--peer`。
- 主机名冲突只标记不阻断：同名时仍按 `seq` 决胜，请根据 `query` 列出的声明者自行改名。

## 许可证

[MIT](LICENSE)
