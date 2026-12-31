# mdns

纯 Go 实现的局域网 mDNS 主机名注册与节点发现工具，**不依赖 CGO**（`CGO_ENABLED=0` 即可交叉编译）。
包含两个二进制：

- `mdnsd`：守护进程。`serve` 把本机主机名发布到 mDNS 并参与注册表同步；`consume` 只读注册表并刷新本机系统 mDNS 缓存。
- `mdns-cli`：一次性前台客户端。`list` / `query` / `monitor` / `doctor` 发现局域网里的其他机器，不常驻、不依赖本机 daemon、也不会被安装成系统服务。

设计说明见下文「设计说明」章节，协议细节与跨平台代码布局见 [docs/design.md](docs/design.md)。

## 设计原则

1. **为局域网服务提供 mDNS 能力**
   每台机器可以用自己的主机名发布 `<host>.local` 及 A 记录，局域网内任何设备无需改 hosts 或配置 DNS，就能直接用 `http://dev-01.local:8080`、`ssh dev-01.local` 访问。
2. **提供一个个性化的本地发现服务**
   节点在独立的同步通道上广播自己的主机名、域名、显示名称、开放端口、服务类型和端口开关状态。一次查询即可枚举全网已注册主机，按服务类型、域名、开放状态筛选，并从本机验证哪些 IP 真正可达。
3. **角色分离，客户端无常驻**
   - `mdnsd serve`（提供者）：发布主机名与服务，是注册表的权威来源。
   - `mdnsd consume`（消费者）：不对外发布、不响应查询，只让**本机**对 `.local` 的解析更快生效、保持新鲜。
   - `mdns-cli`（客户端）：临时发现，用完即退，不常驻、不装服务。
4. **尽量不侵入系统**
   不修改 hosts、不替换系统 DNS、不伪造 DNS 记录；纯 Go 实现，零外部依赖。
5. **局域网优先，按需跨网段**
   默认依赖组播；跨 VLAN / VPN 时通过 `--peer` 单播同步，必要时用 `--proxy-publish` 把对端主机代理发布到本网段。
6. **容器友好**
   Linux 上可选的 `--system-dns` 共享 DNS 代理让 Docker 容器也能解析 `.local` 域名（见[场景 5](#场景-5docker-容器解析-local--system-dns)）。

## 支持平台

| 平台 | 构建目标 | 系统服务托管 |
|---|---|---|
| Windows x64 | `windows/amd64` | 计划任务（SYSTEM，开机启动，进程退出后 1 分钟内重新拉起） |
| Linux x64 | `linux/amd64` | systemd |
| Linux ARM64 | `linux/arm64` | systemd |
| macOS ARM64 | `darwin/arm64` | launchd（LaunchAgent） |

`.local` 解析依赖系统内置 mDNS：macOS Bonjour 开箱即用；Windows 10 1803+ 需网络为「专用网络」；Linux 需 `systemd-resolved`（`MulticastDNS=yes`）或 `nss-mdns`。未开启时 `mdns-cli doctor` 会判定为降级并打印各平台开启命令（见文末「系统 mDNS 未开启时」）。

## 按场景使用

### 场景 1：发布一台服务服务器（provider）

在要对外提供服务的机器上运行 `mdnsd serve`，设置自己的主机名/域名，并声明开放的端口：

```bash
# 主机名缺省取本机 hostname（规整为合法 DNS label），自动选网卡
mdnsd serve --service 8080:openai-compatible

# 显式设置主机名、域名、显示名称，并声明开放端口及服务类型
mdnsd serve --host dev-01 --domain dev-01.corp --name "构建机01" \
  --service 22:ssh --service 8080:http,openai-compatible

# 指定物理网卡与网卡地址，缩小发布/访问范围
mdnsd serve --iface en0 --ip 192.168.1.20 \
  --service 8080:openai-compatible --service 5173:video
```

要点：

- **主机名**（`--host`）决定可解析的域名 `<host>.local`；冲突时自动追加 `-2`、`-3` 后缀。
- **域名**（`--domain`）是给发现服务用的标签（如 `dev-01.corp`），供 `mdns-cli list --domain` / `query` 匹配，**不改变**实际解析的 DNS 名字，解析仍是 `<host>.local`。
- **开放端口**（`--service`）声明本机监听的 TCP 端口，可附带服务类型（`8080:http,openai-compatible`）。`mdnsd` 每 `--port-check`（默认 15s）探测一次，只有能从对外 IP 连上的端口才标记 `open`；仅监听 `127.0.0.1` 的端口记为 `closed`。
- 同网段其他机器立刻可见：

```bash
mdns-cli list                       # 看到 dev-01.local 及端口、服务类型、端口状态
curl http://dev-01.local:8080/      # 直接用主机名访问
ssh dev-01.local
```

安装为常驻系统服务（开机自启、退出自动拉起）：

```bash
# Linux 需 sudo；Windows 需管理员；macOS 为用户级 LaunchAgent
mdnsd service install -- serve --iface en0 --ip 192.168.1.20 \
  --service 8080:openai-compatible --service 5173:video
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

### 场景 2：`consume` —— 更快更新当前服务器对本机 `.local` 的解析

```bash
mdnsd consume                 # 自动选网卡，仅在内存缓存注册表
mdnsd consume --iface en0     # 指定网卡
mdnsd service install -- consume   # 消费节点也可装成常驻服务
```

`consume` 不对外发布主机、不响应 mDNS 查询，只做一件事：让**本机**（浏览器、ssh、curl 等普通程序）通过系统解析器访问注册表里的 `<host>.local` 时更快拿到最新地址：

- 只在内存中缓存注册表，不写磁盘（`--state-dir` 仅用于保存节点 ID）。
- 注册表里出现新主机或 IP 变化时，立即用标准 mDNS（源端口 5353，组播应答）批量发出 A 查询（只查 IPv4），系统 responder（Bonjour / systemd-resolved / Windows DNS Client）随之缓存应答；再触发一次系统解析（只保留 IPv4）。
- 之后每 60s 对全部主机续期一次（每秒最多 32 个主机），避免系统缓存过期。
- 只在新增或变化时写日志，例如 `refresh: dev-01.local -> [192.168.1.20]`。
- 本机 `127.0.0.1:<sync-port>`（TCP）提供只读状态，`mdns-cli doctor` 用它显示 “Local daemon”。

适用场景：作为服务服务器但本机也想访问其他机器的 `.local`，或希望本机系统缓存始终跟注册表同步，而不想在每台机器都分析/重启 responder。

### 场景 3：`mdns-cli` —— 发现局域网里的其他机器（不常驻）

`mdns-cli` 是纯前台、一次性执行完就退出的客户端，不监听端口、不驻留后台，也不需要本机运行 `mdnsd`：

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
mdns-cli doctor                      # 完整诊断；--json 结构化输出，--iface 指定网卡
```

说明：

- `mdns-cli query` 在输出前会通过标准 mDNS（默认 5353，组播应答）刷新匹配主机的 A 记录（IPv4），并触发一次系统解析，让本机系统 mDNS 缓存尽快跟上；这只是 best-effort 刷新，不修改 hosts、不刷全局系统 DNS 缓存、不伪造记录，也不影响 `mdns-cli` 的无状态特性。`--no-refresh` 可跳过该步骤用于对比。
- `mdns-cli monitor` 是前台只读监控：启动时拉一次快照，之后监听同步通道的 `announce` / `bye` 实时捕获新增、IP/服务/端口状态变化和移除，并默认每 10s 重新对账一次防止丢包漏变更；表格带 `UPDATED` 列（条目的更新时间），仅在有内容变化时重绘（`--interval` 可调对账周期，默认监控全部节点，也支持 `--type` / `--open` / `--domain` 过滤）。不做 JSON 流输出。
- 筛选参数 `--type`（可重复或用逗号分隔多个类型）、`--open`、`--domain` 可与 `--json` 组合使用。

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

### 场景 4：跨网段（VLAN / VPN）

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

### 场景 5：Docker 容器解析 `.local`（`--system-dns`）

`--system-dns` 的主要目的是**让 Docker 容器也能解析 `.local` 域名**。宿主机自身通常已有系统 mDNS（macOS Bonjour、Linux `systemd-resolved` / `nss-mdns`、Windows DNS Client），但容器有独立的网络命名空间，默认 DNS 是 Docker 内置的 `127.0.0.11`，不会走宿主机的 mDNS 解析。`mdnsd consume --system-dns` 或 `mdnsd serve --system-dns` 在宿主机上提供 UDP/TCP 53 的共享 DNS 监听（回环 `127.0.0.1` + `docker0` 的 IPv4 地址），把容器的 DNS 指向它就是给容器接上了 `.local` 解析。

> 仅 Linux 可用。

#### 行为说明

- **只启动代理，不替换系统 DNS**（包括通过 `service install` 启动时），不会修改 Docker、系统解析配置或防火墙。
- 仅按注册主机名解析 `<host>.local`，A 记录 TTL 10 秒；已知主机的 AAAA 返回空成功；未知 `.local` 返回 NXDOMAIN，不转发。
- 其他普通域名转发到启动时读取的 `/etc/resolv.conf` 上游，**不跟随** VPN 或网络切换。
- 宿主机可用 `dig @127.0.0.1 dev-01.local` 和 `dig @127.0.0.1 example.org` 显式验证；`mdnsd service status` 显示监听情况。
- 回环监听独立于 `docker0`。网桥存在时也监听其 IPv4 地址，并允许来自容器网桥子网的查询；容器内的 `127.0.0.1` 不是宿主机。
- 地址变化时自动重新监听，并在启动和每次变化时打印要用的值。`docker0` 默认是 `172.17.0.1`，会随 `/etc/docker/daemon.json` 的 `bip` 变化，**以日志为准**：

```
system dns (bridge): listening on 172.17.0.1:53; containers: docker run --dns 172.17.0.1
```

#### 启动方式

不需要以 root 运行，只需要绑定 53 端口的 `CAP_NET_BIND_SERVICE` 能力：

1. **推荐：`sudo mdnsd service install -- serve --system-dns`**（或 `consume`）。安装本身要 sudo（写入 `/etc/systemd/system`），但生成的 systemd 单元以 `DynamicUser=yes` 的临时非 root 用户运行，只保留 `CAP_NET_BIND_SERVICE`，并设置 `NoNewPrivileges=yes`（不带 `--system-dns` 的服务不授予任何能力）。节点 ID 仍保存在 `StateDirectory`（systemd 自动迁到 `/var/lib/private/mdnsd` 并修正属主）。日志进 journald。该沙箱下除状态目录外文件系统只读，因此带 `--log-file` 或 `--state-dir` 安装时单元仍以 root 运行（与旧版相同）；二进制也不能放在 `/tmp`、`/var/tmp`（服务有私有 `/tmp`）或其他用户无法执行的路径下（见[场景 1](#场景-1发布一台服务服务器provider)），安装时会报错。
2. **前台运行**：先执行一次 `sudo setcap cap_net_bind_service=+ep "$(command -v mdnsd)"`，之后普通用户直接运行 `mdnsd serve --system-dns`。替换或升级二进制后 setcap 会失效，需要重新执行。未授权时不会退出：日志和 `mdnsd service status` 会给出 `permission denied binding port 53; grant once: sudo setcap ...` 提示，并每 2 秒重试。
   **风险**：能力加在文件上，本机任何能执行这个二进制的用户都能用它绑定 1024 以下的任意端口，包括在服务启动前抢先占用 `:53`，替宿主机和容器应答 `.local` 或转发查询。多用户主机请改用上面的 `service install`；确需 setcap 时，至少限制可执行的用户组，例如 `sudo chown root:mdnsd mdnsd && sudo chmod 750 mdnsd`（这样收紧后的二进制不能再用于 `service install`）。

#### Docker 设置方案

先确认监听地址（以上面日志打印的地址为准，下面以默认 `172.17.0.1` 为例）：

**方案 A：单个容器临时指定**

```bash
docker run --rm --dns 172.17.0.1 alpine nslookup dev-01.local
```

**方案 B：docker compose 按服务指定**

```yaml
services:
  app:
    image: alpine
    dns:
      - 172.17.0.1
```

**方案 C：Docker daemon 全局默认 DNS**

编辑 `/etc/docker/daemon.json`，然后重启 Docker：

```json
{
  "dns": ["172.17.0.1"]
}
```

仅对之后新建的容器生效；已存在的容器需要重建。

说明：

- 默认 bridge 和自定义 bridge 网络上的容器都能访问宿主机 `docker0` 的 IPv4 地址；自定义网络中 Docker 内置 DNS（`127.0.0.11`）会把 `--dns`（或 daemon 默认）作为上游转发过去。
- 默认 bridge 和 Compose 自动继承均未验证，不保证容器自动生效，请用 `nslookup` 实测确认。
- 验证方式：容器内 `docker run --rm --dns 172.17.0.1 alpine nslookup dev-01.local`；宿主机 `dig @127.0.0.1 dev-01.local`。
- **实验功能**：请勿将系统唯一 DNS 指向此服务，尚无持久上游备份和崩溃恢复，重启后可能失去普通域名解析。Windows、Docker Desktop 暂不支持。

## 设计说明

### 为什么主机名统一用 `.local`

mDNS 是链路本地协议，**只有 `.local` 结尾的名字才会被操作系统内置解析器当作 mDNS 查询**：

| 平台 | 原生 mDNS 解析能力 | 是否需要管理员 |
|---|---|---|
| macOS | Bonjour（mDNSResponder）内置，开箱即用 | 否 |
| Windows 10 1803+ | DNS Client 原生支持 `.local`；网络须为「专用」配置文件，公用网络被策略禁用时需一次性设置 `EnableMulticast=1` | 运行不需要；改注册表需一次 |
| Linux | `systemd-resolved`（`MulticastDNS=yes`）或 `nss-mdns`，视发行版配置 | 否（多数桌面发行版默认启用其一） |

因此规范主机名是 `<hostname>.local`，发布标准 mDNS 记录后系统自带解析器直接可解析，DNS 解析是默认能力，不需要用户额外操作。

`--domain`（如 `dev-01.corp`）和 `--name`（如 `构建机01`）不满足系统对 `.local` 的识别规则，系统不会为其发 mDNS 查询，所以它们只作为注册表字段、同步报文和 `.local` 服务实例 `TXT` 中的发现元数据存在，由 `mdns-cli query` 匹配；**不会写成非 `.local` 的 mDNS 记录，也不写 hosts 文件**。唯一例外是 `--system-dns` 的容器 DNS，同样只解析注册主机名的 `.local`，其他非 `.local` 名字交给上游解析。

本机访问 `<host>.local` 有两条路径：

| 路径 | 是否需要管理员 | 对所有程序生效 | 定位 |
|---|---|---|---|
| A. `.local` + 系统原生 mDNS | 否（Windows 公用网络需一次性设置） | 是 | 默认 |
| B. 客户端进程内直接 mDNS 解析 | 否 | 否（仅 `mdns-cli` 自身） | 兜底，`query` 始终可用 |

`mdns-cli doctor` 逐项检查这两条路径并给出修复提示。

### 为什么单网段还需要节点同步

单网段里靠 DNS-SD `PTR` 浏览也能看到所有节点，但同步通道解决两个问题：

1. **一次请求拿到聚合结果**：任一服务节点都保存全网注册表，新设备发一次请求即收到完整列表。
2. **完整数据可见**：原始 OS 主机名、域名、显示名称、服务类型、端口状态只存在于同步数据中。

### 架构总览

```
                 ┌──────────── mdnsd serve（服务节点） ────────────┐
  CLI 参数 ──────►│ --host --domain --name --service --iface --ip   │
                 │                 │                               │
                 │   registry（本地 + 全网缓存）                     │
                 │                 │                               │
                 │   ┌─────────────┴─────────────┐                 │
                 │ mDNS 发布/查询          peer sync（同组播 5354）   │
                 │ A/PTR/SRV/TXT/NSEC     Announce/Snapshot/Bye    │
                 └────────┬──────────────────────┬─────────────────┘
                          ▼                      ▼
         标准 mDNS 5353 (224.0.0.251)   同步通道 5354 (224.0.0.251)
         OS 解析器直接解析 .local        节点间交换/聚合注册表

  mdnsd consume ──► 只监听同步通道，内存缓存注册表，刷新本机 mDNS 缓存（不发布、不响应查询）
  mdns-cli      ──► 同步通道请求快照 + mDNS 查询，无需本地 daemon
```

### 两种运行模式

| 模式 | 启动方式 | 行为 |
|---|---|---|
| **服务模式（发布者）** | `mdnsd serve [flags]` | 发布 mDNS 记录、参与同步、响应快照、探测端口；主机名取 `--host` 或规整后的本机 hostname |
| **消费模式（仅本机）** | `mdnsd consume [flags]` | **不发布、不响应查询**，只加入组播监听 Announce/Snapshot，在**内存**中维护本机注册表缓存并刷新系统 mDNS 缓存 |

### 数据模型与合并规则

注册表条目（`Entry`）：

| 字段 | 说明 |
|---|---|
| `origin` | 节点稳定 ID（持久化在 `--state-dir`） |
| `hostname` | 广播用主机名，规范名 `<hostname>.local`；冲突后实际名称可能带 `-2`、`-3` 后缀 |
| `os_hostname` | 机器原始主机名（`os.Hostname()`），只读，供查询匹配 |
| `ips` | 对外发布的 IPv4 地址 |
| `domain` | `--domain` 设定域名，只存在于注册表/同步报文/TXT |
| `display_name` | `--name` 设定显示名称，同上 |
| `services` | 每个 TCP 服务的 `{port, types, state("open"\|"closed"), checked_at, changed_at}` |
| `seq` | origin 内单调递增版本号 |
| `started_at` | origin daemon 启动时间（`UPTIME` 由此计算） |
| `updated_at` | 最近一次收到/更新该条目的时间 |
| `conflict` | 接收端计算的冲突标记（`duplicate-hostname` / `seq-jump`），不信任网络输入 |
| `age_ms` | 转发快照中距 origin 上次被直接听到的时间，接收方据此计算过期，防止互相转发“续命” |

合并与过期规则：

- key = `hostname`；同一 key 按 `(seq, origin)` 决胜（大者胜）。
- 同一 origin 且 `started_at` 更晚的条目直接替换当前条目（节点重启），不受 `seq` 限制。
- 条目有效期 = origin 自己的 3 个 `--sync-interval`（`ttl_ms`，缺省 90s，限制在 6s..24h）；相同 `seq` 的重复 announce 也会续期 TTL。
- 正常退出发送 `bye` 立即移除；超时未刷新则过期删除。
- 主机名冲突与 `seq` 突增只做标记，不改变合并规则。

### 发布内容

mDNS 记录（端口 5353，组播组 224.0.0.251）：

| 类型 | 名称 | 内容 |
|---|---|---|
| `A` | `<hostname>.local` | 发布的 IPv4 地址 |
| `PTR` | `_mdnsreg._udp.local` | `<hostname>._mdnsreg._udp.local` |
| `SRV` | `<hostname>._mdnsreg._udp.local` | `<hostname>.local`，同步端口 |
| `TXT` | `<hostname>._mdnsreg._udp.local` | `id=`（origin）、`os=`、`name=`、`domain=`、`ports=`（旧版兼容）、`svc=`（`port:type+type:state`）、`ver=` |

- 启动时按 RFC 6762 探测（3 次查询）；同名 `A` 记录指向其他 IP 时自动改为 `<name>-2`、`<name>-3`…。多网卡时第一个网卡完成探测，其余网卡发布同一主机名。
- 记录 TTL 120s，每 60s 重发一次，避免系统解析器缓存在 daemon 运行期间过期。
- 查询主机名没有的记录类型（如 `AAAA`）时返回 `NSEC`（只列 `A`），避免解析器等待。
- 正响应带 100ms 收集窗口；TTL 为 0 的 goodbye 撤回对应记录。
- 来自非 5353 源端口的查询用单播应答（回显查询 ID 与问题、不带 cache-flush 位、TTL 10s）。应答只含相关附加记录（`PTR → SRV/TXT → A`）。

同步通道（端口 5354，组播组 224.0.0.251，JSON）：

- `announce`：启动/变化时连发 3 次，之后每 `--sync-interval`（默认 30s）广播。
- `snapshot_request` / `snapshot`：新节点与 `mdns-cli` 请求快照；消费节点不应答。有摘要对账时只让 3 个节点回完整快照，其余返回 `snapshot_summary{origin, digest}`，发现摘要不一致再补拉（见[场景 4](#场景-4跨网段vlan--vpn)）。
- `bye`：优雅退出，接收方移除该 origin 的条目。

完整报文格式、摘要算法与限制见 [docs/design.md](docs/design.md)。

### 端口状态模型（仅 TCP）

- 端口通过 `--service <port>[:<type>[,<type>...]]` 声明，类型不设封闭枚举（推荐 `http`、`https`、`ssh`、`openai-compatible`、`video`、`rtsp` 等）；同一端口可挂多个类型，共用一个开关状态。
- daemon 每 `--port-check`（默认 15s）对本机发布的每个 IPv4 地址拨号 `<ip>:<port>`；回环地址（`127.0.0.0/8`、`::1`）从不探测，因此仅监听 `127.0.0.1` 的端口记为 `closed`。
- 状态变化（open↔closed）立即 `seq++` 并重发 announce / 更新 `TXT`。
- 状态是节点**本地自检**结果，最长滞后一个探测周期；`mdns-cli query --verify-ports` 可从客户端实际拨号做端到端复核。

### 网卡选择与自检

1. 跳过 down、回环、非组播、仅 link-local 以及虚拟网卡（`docker*`、`br-*`、`veth*`、`virbr*`、`vmnet*`、`vboxnet*`、`utun*`、`tun*`、`tap*`、`wg*`、`zt*`、`tailscale*`、`podman*`、`cni*`、`flannel*`、`Hyper-V Virtual*` 等名称模式，以及无 MAC、单 `/32` 点对点隧道等特征）；只保留可路由 IPv4 单播地址。
2. 优先选择持有默认路由的网卡，否则取第一个合格网卡。
3. `--iface` 显式覆盖自动筛选（跳过虚拟网卡过滤，但仍要求 up 且有可用地址）；`--ip` 把发布地址收窄到指定 IPv4 并选择拥有它的网卡。
4. 启动时没有可用网卡不退出：两种模式都记录原因并每 5 秒重试（拼错的 `--iface` 同样等待）；单个网卡打不开时跳过它继续用其他网卡，全部不可用才退出。
5. 服务模式启动时做一次组播自检。
6. 两种模式每 10s 重新扫描网卡；同步通道使用所有选中网卡，新插入/重新配置的网卡会获得新 socket 并重新请求快照，服务模式重新发布，消费模式重新查询已知主机。

## mdnsd 参数说明

### 子命令

| 命令 | 说明 |
|---|---|
| `mdnsd serve [flags]` | 发布本机的主机名与端口，参与注册表同步，响应 mDNS 查询 |
| `mdnsd consume [flags]` | 只读注册表，不发布、不响应查询；刷新本机系统 mDNS 缓存 |
| `mdnsd service install -- <serve\|consume> [flags...]` | 安装为系统服务（Linux systemd / macOS LaunchAgent / Windows 计划任务） |
| `mdnsd service uninstall` | 卸载系统服务 |
| `mdnsd service status [--sync-port N]` | 查看托管状态与本机 daemon 状态（模式、PID、运行时长、主机数、冲突、System DNS）；`--sync-port` 指定 daemon 实际使用的同步端口，默认 5354 |
| `mdnsd service restart` | 重启已安装的服务 |
| `mdnsd service logs [-n LINES] [-f]` | 查看日志；`-n` 行数（默认 200），`-f` 跟随输出（Windows 直接读日志文件） |
| `mdnsd --version` / `mdnsd --help` | 版本 / 用法 |

### `serve` / `consume` 参数

| 参数 | 适用 | 说明 |
|---|---|---|
| `--host <label>` | `serve` | 主机名标签，最多 60 个 ASCII 字符（为冲突后缀预留 3 字节）；缺省取 `os.Hostname()`，转小写、非法字符替换为 `-`、去掉首尾 `-`、截断到 60 字符。规整后为空时报错，需显式指定 |
| `--service <spec>` | `serve` | 可重复：`<port>[:<type>[,<type>...]]`，例如 `8080:openai-compatible`、`8080:http,openai-compatible`、`22`（无类型）。同一端口可重复出现以合并类型 |
| `--name <text>` | `serve` | 显示名称，最多 250 字节，供 `mdns-cli query` 匹配 |
| `--domain <name>` | `serve` | 域名标签（发现用），最多 248 字节；供 `mdns-cli list --domain` / `query` 匹配，不改变 `<host>.local` 的解析名 |
| `--port-check <duration>` | `serve` | 端口探测周期，默认 15s |
| `--iface <name>` | 两者 | 物理网卡，可重复或逗号分隔；缺省自动筛选承载默认路由的网卡并排除 docker、veth、bridge、utun、tailscale 等虚拟网卡。显式指定时允许非白名单接口，但仍须 up 且有可用地址。启动时没有可用网卡会写日志并每 5 秒重试，运行中每 10 秒检查一次网卡和地址变化 |
| `--ip <addr>` | 两者 | 只发布这些 IPv4 地址，可重复（或逗号分隔）；IPv6 会报错（`only IPv4 is supported`）。必须属于所选网卡（只给 `--ip` 时自动选择拥有该地址的网卡）。缺省发布所选网卡全部可用 IPv4 地址。`consume` 下不发布记录，但仍用于选择使用哪个本机地址/网卡 |
| `--sync-interval <duration>` | 两者 | 同步周期（announce 间隔），默认 30s。各节点可以不同：公告里带有自己的有效期（3 个周期），接收方按它判断过期 |
| `--group <addr>` | 两者 | 组播组，默认 `224.0.0.251`，一般无需修改 |
| `--mdns-port <port>` | 两者 | mDNS 端口，默认 5353，一般无需修改 |
| `--sync-port <port>` | 两者 | 同步通道端口，默认 5354，一般无需修改 |
| `--state-dir <dir>` | 两者 | 状态目录（节点 origin 持久化）。缺省依次使用 systemd 提供的 `$STATE_DIRECTORY`（`/var/lib/mdnsd`）、用户配置目录下的 `mdnsd`；无法写入时日志会告警，此时每次启动都会被当作新节点 |
| `--peer <host[:port]>` | 两者 | 其他网段的服务节点，可重复或逗号分隔，缺省端口为 `--sync-port`；见[场景 4](#场景-4跨网段vlan--vpn) |
| `--log-file <path>` | 两者 | 日志同时写入文件（10MB 轮转为 `.1`） |
| `--system-dns` | 两者 | 启动共享 DNS 监听（`127.0.0.1:53` 与 `docker0:53`），默认关闭，仅 Linux，见[场景 5](#场景-5docker-容器解析-local--system-dns) |
| `--proxy-publish` | `consume` | 把从 `--peer` 学到的、不在本机任何子网内的主机代理发布到本网段；需至少一个 `--peer` |

`consume` 不接受 `serve` 专属参数（`--host`、`--name`、`--domain`、`--service`、`--port-check`），传入会报错。

**配置长度限制**：每个 TXT 字符串（含 `key=`）最多 255 个 UTF-8 字节。重复的 `--service` 合并后，`ports=` 和 `svc=` 两个完整列表分别计算，包含端口、类型、状态和分隔符。超限在启动或安装服务前报错，不截断或自动拆分。升级前请检查已有配置。

服务类型约定：

- 小写字母、数字开头，可含 `.` `_` `-`，最长 32 字符；不设封闭枚举。
- 推荐值：`http`、`https`、`ssh`、`openai-compatible`、`video`、`rtsp` 等。
- 同一端口可挂多个类型，共用一个端口开关状态。

其他说明：

- 只支持 TCP 端口；探测范围为实际发布的 IP（`--ip` 收窄后只拨这些地址）。
- 仅监听 `127.0.0.1` 的端口记为 `closed`，必须能从对外 IP 连上才算 `open`。
- 无配置文件，全部通过命令行传入。

## mdns-cli 参数说明

### 子命令

| 命令 | 说明 |
|---|---|
| `mdns-cli list [flags]` | 列出局域网内已注册的主机、端口、服务类型与端口状态 |
| `mdns-cli query <target> [flags]` | 查看单个主机详情；target 可匹配主机名、域名（`--domain`）、显示名称或原始 OS 主机名 |
| `mdns-cli monitor [flags]` | 前台持续监控注册表变化，有变更时刷新表格 |
| `mdns-cli doctor [flags]` | 完整诊断：网卡、组播、系统 mDNS 配置、发现通道与 peer、注册表冲突、主机解析对比、本机 daemon、hosts 覆盖；有 FAIL 时退出码 1 |
| `mdns-cli --version` / `mdns-cli --help` | 版本 / 用法 |

### 通用参数

以下参数对 `list` / `query` / `monitor` / `doctor` 均可用（部分只对特定子命令有意义，见“适用”列）：

| 参数 | 适用 | 说明 |
|---|---|---|
| `--iface <name>` | 全部 | 指定使用的网卡；缺省自动选择承载默认路由的网卡。`doctor` 只检查该网卡 |
| `--group <addr>` | 全部 | 组播组，默认 `224.0.0.251` |
| `--mdns-port <port>` | 全部 | mDNS 端口，默认 5353 |
| `--sync-port <port>` | 全部 | 同步通道端口，默认 5354（也是查询本机 daemon 状态用的端口） |
| `--timeout <duration>` | 全部 | 收集应答的超时时间，默认 1500ms |
| `--peer <host[:port]>` | 全部 | 额外向其他网段的同步节点要快照，可重复或逗号分隔，缺省端口为 `--sync-port` |
| `--json` | `list`、`query`、`doctor` | 输出 JSON（`doctor` 输出 `{checks, summary}`；`monitor` 不支持，会报错） |
| `--verify-ports` | `query` | 从本机实际拨号复核每个发布端口的开关状态 |
| `--system` | `query` | 只显示操作系统解析器结果（仍会做 mDNS 刷新，但不再显示客户端直连解析结果） |
| `--no-refresh` | `query` | 跳过输出前的标准 mDNS 刷新，仅查询 |
| `--no-verify` | `list`、`query` | 跳过本机可达性检查（`list` 的 IP `*`/`?` 标记） |

### 筛选与监控参数

| 参数 | 适用 | 说明 |
|---|---|---|
| `--type <type>` | `list`、`monitor` | 按服务类型筛选，可重复或逗号分隔多个类型 |
| `--open` | `list`、`monitor` | 只显示 `open` 的服务；排除所有 IP 都拨号失败的主机 |
| `--domain <domain>` | `list`、`monitor` | 按 `--domain` 设置的域名筛选 |
| `--interval <duration>` | `monitor` | 快照对账周期，默认 10s |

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

## 5354 同步通道与系统 mDNS 同步

### 为什么同时监听 5353 和 5354

- **5353（`--mdns-port`）**：标准 mDNS/DNS-SD 端口，`internal/mdns` 在这里发布 A/PTR/SRV/TXT/NSEC 记录，供系统解析器使用。
- **5354（`--sync-port`）**：项目自己的节点同步通道，组播组仍是 `224.0.0.251`，但载荷是 JSON（`announce` / `snapshot_request` / `snapshot` / `snapshot_summary` / `bye`），承载 DNS 记录放不下的注册表字段（原始主机名、域名、显示名、服务类型、端口状态等）。
- **分开的原因**：同步报文不是 DNS 线格式，发到 5353 会被 Bonjour / systemd-resolved / Windows DNS Client 等标准 responder 当作畸形 DNS 丢弃，反过来也会干扰本项目的应答器；而这些系统 responder 长期占用 5353。分端口后互不影响，同时仍共用组播组，天然限制在链路本地（路由器不转发）。跨网段时用 `--peer` 单播到对端的同步端口。
- 两个端口都可通过参数覆盖；`--sync-port` 同时是本机状态端点 `127.0.0.1:<sync-port>` 的端口。

### 如何同步到本机系统 mDNS

项目不写 hosts、不替换系统 DNS、不注入记录，而是让系统自带的 mDNS responder 在标准 5353 组播上“看到”记录并自行缓存：

- **`mdnsd serve`**：发布标准 A/PTR/SRV/TXT 记录，TTL 120s，每 60s 重发一次避免系统缓存过期；启动时探测主机名冲突（冲突则改用 `-2`、`-3`…）；对 AAAA 等不存在的类型回 NSEC，避免解析器等待；退出时发 goodbye（TTL=0）。系统解析器查询 `<host>.local` 或收到组播公告后即会缓存。
- **`mdnsd consume`**（`internal/refresh`）：注册表出现新主机或 IP 变化时立即触发刷新。它从源端口 5353 向 `224.0.0.251:5353` 组播批量 A 查询（约 1200 字节一包），被查节点按规范用组播回答，本机系统 responder 顺带听到问题和回答并缓存；随后再通过系统解析器查询一次，照顾只缓存自己查询结果的解析器（如 systemd-resolved）。之后每 60s 续期一次（记录 TTL 的一半），每秒最多刷新 32 台主机。
- **`mdnsd consume --peer ... --proxy-publish`**：把跨网段学到的主机用标准 mDNS 记录代理发布到本网段 5353（TXT 带 `via=`），本网段所有机器即可通过系统 mDNS 解析；对端消失时发 goodbye。
- **`mdnsd serve|consume --system-dns`**（仅 Linux）：在 `127.0.0.1:53` 和 docker0 地址的 53 端口提供共享 DNS，`.local` 从注册表按主机名回答，其他域名转发上游，供容器使用。
- **`mdns-cli query`**：打印结果前也会做一次同样的标准 mDNS 刷新和系统解析（`--no-refresh` 可跳过，`--system` 只看系统解析器结果）。
- **限制**：只同步 IPv4 `.local` 名字；依赖系统启用 mDNS（macOS Bonjour 开箱即用，Linux 需 systemd-resolved `MulticastDNS=yes` 或 nss-mdns，Windows 需专用网络）；刷新是 best-effort，不会刷系统全局 DNS 缓存。

## 系统 mDNS 未开启时

Linux（systemd-resolved 默认 `MulticastDNS=no` 且未装 nss-mdns）和 Windows（公用网络 / `EnableMulticast=0`）可能没有启用系统自带 mDNS。此时项目的降级行为如下：

| 能力 | 系统 mDNS 关闭时 |
|---|---|
| `mdnsd serve` 发布、`--proxy-publish` | 不受影响，仍发布标准 mDNS 记录，其他启用了 mDNS 的机器可解析 |
| 同步通道（5354）与注册表 | 不受影响，`mdnsd consume`、`mdns-cli list/query/monitor` 仍可发现全网主机 |
| `mdns-cli` 直连解析 | 不受影响，客户端进程内直接收发 mDNS |
| 普通程序解析 `<host>.local`（浏览器、ssh、curl） | 失败，系统解析器不走 mDNS |
| `mdnsd consume` 缓存预热 | 失效：组播查询仍会发出但系统不缓存；daemon 状态 `system_mdns` 变为 `degraded`，日志告警一次 |
| Linux `--system-dns` | 仍可用，但只服务显式指向它的客户端（如容器 `--dns`） |
| hosts 文件 | 项目不会修改；存在的 `.local` 覆盖项会被 `doctor` 提示 |

### `mdns-cli doctor` 检测什么

按顺序检查，输出 `[ OK ] / [WARN] / [FAIL] / [INFO]`，有问题时附 `fix:` 命令：

1. 网卡选择（选中/跳过的原因）
2. 组播自检（逐网卡，含 macOS 本地网络权限提示）
3. 系统 mDNS 静态配置：Linux 读 `/etc/nsswitch.conf`、`resolved.conf` 与 `resolved.conf.d`、`resolvectl status`；Windows 查网络类别与 `EnableMulticast`；macOS 检查 Bonjour 与 `/etc/resolver/local`
4. 发现通道：分别报告 sync 5354 与 mDNS browse 5353，逐个 `--peer` 是否应答；空注册表给出 AP 隔离 / IGMP snooping / 跨网段提示
5. 注册表健康（主机名冲突、`seq-jump`）
6. 主机解析实测：逐主机对比系统解析与直连 mDNS，区分「系统 mDNS 未启用」「两者都失败」「仅系统缓存命中」「与注册表 IP 不一致」
7. 本机 daemon：未运行提示、冲突/代理/peer、`system_dns` 监听错误（附权限修复命令）、`system_mdns degraded`
8. hosts 文件中的 `.local` 覆盖项

有任一 `[FAIL]` 时退出码为 1，仅 `[WARN]` 时为 0；`--json` 输出 `{checks, summary}` 供脚本使用。

### 开启系统原生 mDNS（需要管理员权限）

`doctor` 会打印以下命令，但只打印不执行；程序不会自动修改系统配置。

- **Linux（systemd-resolved）**
  - 临时：`sudo resolvectl multicastdns <iface> yes`
  - 持久化：创建 `/etc/systemd/resolved.conf.d/mdns.conf`，内容为 `[Resolve]` 与 `MulticastDNS=yes`，然后 `sudo systemctl restart systemd-resolved`
  - 或安装 nss-mdns，并在 `/etc/nsswitch.conf` 的 `hosts:` 行加入 `mdns4_minimal`（仅 IPv4）
  - 验证：`resolvectl status | grep -i multicastdns`、`getent hosts <host>.local`
- **Windows**
  - 专用网络：`Set-NetConnectionProfile -InterfaceAlias "<iface>" -NetworkCategory Private`
  - 或允许公用网络 mDNS：`reg add "HKLM\SYSTEM\CurrentControlSet\Services\Dnscache\Parameters" /v EnableMulticast /t REG_DWORD /d 1 /f`，然后 `Restart-Service Dnscache` 或重启系统
  - 验证：`Resolve-DnsName <host>.local`
- **macOS**：Bonjour 默认开启，无需开启命令；若直连组播正常但系统解析失败，检查「系统设置 > 隐私与安全性 > 本地网络」权限，并确认没有 `/etc/resolver/local` 覆盖。
- **不依赖系统 mDNS 的兜底**：`mdns-cli list/query/monitor` 使用进程内直连 mDNS；Linux 上 `--system-dns` 可为显式指向它的客户端提供 `.local` 解析（如 `docker run --dns <docker0 ip>`）。项目不会写 hosts 文件，也不会自动修改系统 DNS。

## 许可证

[MIT](LICENSE)
