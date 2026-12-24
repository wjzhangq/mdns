# Go mDNS 主机名注册与联邦发现 — 设计方案

## 1. 背景与目标

在单一二层局域网内，用 Go 实现一套 mDNS 主机名注册与发现系统：

- **只有提供服务的机器**才配置固定主机名并对外广播（`mdnsd <hostname> [port1,port2,...]`）。未配置主机名的机器不被发现，只以消费模式运行，用于维护本机注册表/解析缓存（纯内存）。
- 服务启动时带上指定的主机名作为广播信息，可选指定对外提供服务端口（**仅 TCP**）；**端口实际是否对外开放由 daemon 主动探测**，未打开的状态也明确发布出去。
- **节点之间相互通讯**：各节点同步注册表，新设备一次询问即可拿到当前**全部**已注册主机（穷举）。
- **服务端长期运行**：每台提供服务的机器都是对等节点；无中心服务器。
- **客户端 `mdns-cli`**：`list` / `query` / `doctor`，可查询规范主机名、原始 OS 主机名、设定域名/名称、IP、端口及端口状态；DNS 解析（`<host>.local`）默认由系统 mDNS 生效。
- 平台：Linux / macOS / Windows；网络：单一局域网（组播可达）。

---

## 2. 核心设计判断

### 2.1 规范主机名统一用 `.local`

mDNS 是链路本地协议，**只有 `.local` 结尾的名字才被操作系统内置解析器当作 mDNS 查询**：

| 平台 | 原生 mDNS 解析能力 | 是否需要管理员 |
|---|---|---|
| macOS | Bonjour（mDNSResponder）内置，开箱即用 | 否 |
| Windows 10 1803+ | DNS Client 原生支持 `.local` 的 mDNS 解析，**网络须为「专用」配置文件**；公用网络被策略禁用时需一次性设置 `EnableMulticast=1` | 运行客户端不需要；改注册表那一步需要一次 |
| Linux | `systemd-resolved`（`MulticastDNS=yes`）或 `nss-mdns`，视发行版配置 | 否（多数桌面发行版默认已启用其一） |

因此：**规范主机名是 `<hostname>.local`**，注册成标准 mDNS 记录（仅 IPv4 的 `A`，以及反向 `PTR`）后系统自带解析器直接可解析，DNS 解析是默认能力，不需要用户额外操作。

### 2.2 自定义域名/名称作为注册表字段，不写入非 `.local` mDNS 记录

用户设定的域名（如 `dev-01.corp`）和名称（如 `构建机01`）不满足系统对 `.local` 的识别规则，系统不会为其发 mDNS 查询。做法：

- 域名/名称只存在注册表、节点同步报文和 `.local` 服务实例的 `TXT` 里（供发现）。
- `mdns-cli query <域名|名称|主机名>` 查注册表映射到规范主机名/IP 并返回。
- **不为宿主机提供**本地 DNS 代理，**不写** hosts 文件（已明确排除）；唯一例外是 `--docker` 模式，仅为 Docker 容器提供 DNS（见 README「Docker 容器」），且同样不解析自定义域名；非 `.local` 名字只通过 `mdns-cli` 解析。

### 2.3 单网段为什么还要节点同步

单网段里靠 DNS-SD `PTR` 浏览也能看到所有节点，但同步通道解决：

1. **一次请求拿到聚合结果**：任一节点都保存全网注册表，新设备发一次请求即收到完整列表。
2. **完整数据可见**：原始主机名、别名、端口状态只存在于同步数据中。

### 2.4 「保证本机访问」的最终方案

| 方案 | 是否需管理员 | 所有程序生效 | 结论 |
|---|---|---|---|
| A. `.local` + 系统原生 mDNS | 否（Windows 公用网络需一次性设置） | 是 | **默认** |
| B. 客户端进程内 mDNS 解析 | 否 | 否（仅本工具） | **兜底**，`query` 始终可用 |

宿主机的本地 DNS 代理、写 hosts 两种高权限方案**完全不考虑**；`--docker` 模式只服务容器，不改变宿主机的解析。`doctor` 逐项检测 A/B 两条路径并给出修复提示。

---

## 3. 架构总览

```
                 ┌────────────── mdnsd (提供服务节点) ──────────────┐
  CLI 参数 ──────►│ flags: hostname ports --name --domain --iface   │
                 │                 │                               │
                 │   registry (本地 + 全网缓存)                      │
                 │                 │                               │
                 │        ┌────────┴────────┐                      │
                 │   mDNS 发布/查询     peer sync (同组播)            │
                 │  A/PTR/SRV/TXT     Announce/Snapshot/Bye        │
                 └────────┬────────────────┬──────────────────────┘
                          ▼                ▼
         标准 mDNS 5353 (224.0.0.251)  同步通道 5354 (224.0.0.251)
         OS 解析器可直接解析 .local     节点间交换/聚合注册表

  mdns-cli (list/query/doctor) ──► 同步通道请求快照 + mDNS 查询，无需本地 daemon
```

### 两种运行模式

| 模式 | 启动方式 | 行为 |
|---|---|---|
| **服务模式（发布者）** | `mdnsd <hostname> [port1,port2,...] [flags]` | 发布 mDNS 记录、参与同步、响应快照、探测端口 |
| **消费模式（仅本机）** | 不带 hostname（如 `mdnsd`） | **不发布、不响应查询**，只加入组播监听 Announce/Snapshot，在**内存**中维护本机注册表/解析缓存，供本机查询使用 |

无 hostname 的机器不会被其他设备发现，也不会出现在 `list` 结果里。

---

## 4. 数据模型

```go
type Entry struct {
    Origin      string       // 节点稳定 ID（持久化 UUID）
    Hostname    string       // 广播用主机名（配置值），规范名 = <Hostname>.local
    OSHostname  string       // 机器原始主机名（os.Hostname()），只读，供查询
    IPs         []net.IP     // 本机发布的 IPv4 地址
    Domain      string       // 设定域名/别名，如 "dev-01.corp"（可空）
    DisplayName string       // 设定显示名称（可空）
    Ports       []PortStatus // 设定的 TCP 服务端口及其实际状态
    Seq         uint64       // Origin 内单调递增版本号
    UpdatedAt   time.Time
    ExpiresAt   time.Time    // 接收端按 TTL 计算
}

type PortStatus struct {
    Port      uint16
    State     string    // "open" | "closed"
    CheckedAt time.Time // 最近一次探测时间
}
```

- **合并规则**：key = `Hostname`；同 key 冲突按 `(Seq, Origin)` 决胜（大者胜）。
- **过期**：条目 3 个公告周期（默认 90s）未刷新则过期删除；正常退出发 `Bye` 立即移除。
- `Domain`、`DisplayName` 只存在于注册表/同步报文，不写成非 `.local` 的 mDNS 记录。

### 端口状态模型（仅 TCP）

- 端口写法：位置参数中每个元素是一个 TCP 端口号，如 `8080,3000`（不接受 UDP、不接受端口范围）。
- daemon 每隔 `--port-check 15s` 探测一次：对每个端口尝试连接**本机发布的对外 IPv4**（各合格网卡的 IPv4 地址）的 `<port>`（超时 200ms）；**只监听 127.0.0.1 不算开放**，必须能从对外地址连上才记为 `open`，否则 `closed`；结果记 `CheckedAt`。
- 端口状态变化（open↔closed）立即 `Seq++` 并重发 Announce；`TXT` 里携带紧凑摘要 `ports=8080:o,3000:c`。
- 状态是节点**本地自检**结果，最长滞后一个探测周期；`mdns-cli query --verify-ports` 可额外从客户端实际连接一次做端到端比对。

---

## 5. 组件设计

### 5.1 配置方式：纯命令行参数（不使用 YAML）

```
mdnsd <hostname> [port1,port2,...] [flags]

flags:
  --name string           显示名称
  --domain string         设定域名/别名
  --ip strings            静态 IPv4（默认自动探测；IPv6 报错 only IPv4 is supported）
  --iface strings         指定网卡（默认自动筛选）
  --sync-interval 30s     公告周期
  --port-check 15s        端口探测周期
  --group 224.0.0.251
  --state-dir string      状态目录（仅持久化 Origin）
```

- 示例：`mdnsd dev-01 8080,3000 --name "构建机01" --domain dev-01.corp`
- 服务模式 = 带 hostname；消费模式 = `mdnsd` 不带 hostname（无任何发布参数，无持久状态）。
- `mdnsd service install -- <上述参数>` 把参数原样写入 systemd unit / launchd plist / Windows Service，无需配置文件。

### 5.2 网卡选择与主动检查（`internal/platform`）

- 枚举 `net.Interfaces()`，只保留：`Up`、非回环、`FlagMulticast`、至少有一个可路由的 IPv4 单播地址（过滤 `169.254.0.0/16` 与全部 IPv6）。
- **主动屏蔽虚拟网卡**（按名称与特征）：
  - 名称模式：`lo*`、`docker*`、`br-*`、`veth*`、`virbr*`、`vmnet*`、`vboxnet*`、`utun*`、`tun*`、`tap*`、`wg*`、`zt*`、`tailscale*`、`podman*`、`cni*`、`flannel*`、`Hyper-V Virtual*` 等；
  - 特征：`FlagPointToPoint` 且仅有一个 /32 地址的隧道接口、无 MAC 地址的接口、仅含 link-local 的接口。
  - 默认取持有默认路由的接口作为主网卡；若主网卡被屏蔽则回退到第一个通过筛选的接口。`--iface` 可显式覆盖并跳过自动筛选（仅保留 Up 校验）。
- **主动检查**：
  - 选中接口后，用独立 socket 向 `224.0.0.251:5353` 发一个自检探测并从监听 socket 验证能收到（验证 OS 组播加入/回环正常）；
  - 每 30s 重新枚举一次：网卡 up/down、IP 变化 → 更新 `IPs`、重新发布记录、重新加入组播组；
  - 启动时若没有任何合格接口，明确报错（不静默降级），`mdns-cli doctor` 打印每个接口被选/被屏蔽的原因。

### 5.3 mDNS 发布与查询（`internal/mdns`）

- 纯 Go UDP 组播 responder（无 cgo）：监听 `:5353`，`SO_REUSEADDR` / `SO_REUSEPORT`，按网卡加入 IPv4 `224.0.0.251`。
- 发布记录：
  - `A` `<host>.local`（仅 IPv4；多网卡逐接口发布；含逆向 `PTR`）
  - `PTR _mdnsreg._udp.local` → `<instance>._mdnsreg._udp.local`
  - `SRV <instance>` → `<host>.local:<sync-port>`
  - `TXT`：`id=<origin>`、`os=<osHostname>`、`name=<displayName>`、`domain=<domain>`、`ports=<compact>`、`ver=<seq>`
- 启动时 RFC 6762 probing（3 次）；同名冲突自动加后缀 `-2`，实际使用的主机名回写注册表（原始 `OSHostname` 保持不变）。
- 查询器：只做 `A`（IPv4）查询，以及 `PTR _mdnsreg._udp.local` 浏览，带 known-answer 抑制，收集 1–2s 窗口。
- 平台适配：定义 `Publisher` 接口；默认各平台纯 Go 实现。macOS 若实测与 `mDNSResponder` 发布/探测冲突，再加 `dns_sd.h` cgo 后端，接口不变。

### 5.4 节点间同步（`internal/sync`）

- 传输：组播 `224.0.0.251:5354`（IPv4），JSON 报文，单包控制在 MTU 内，超长分片（阶段二可换 protobuf）。
- 报文：
  - `Announce{Origin, Seq, Entries, Removed}`：启动/任何变更（端口状态、IP）立即连发 3 次，之后每 30s 广播增量。
  - `SnapshotRequest{}`：新设备或 `mdns-cli list/query` 组播发出；各服务节点把自己聚合后的完整注册表以 `Snapshot{Origin, Chunk i/n, Entries}` 单播回请求者。消费模式节点**不响应**。
  - `Bye{Origin}`：优雅退出。
- 合并规则同 §4；同 `Origin` 只接受更高 `Seq`。
- 消费模式节点只接收不响应，缓存纯内存，进程退出即丢弃。

### 5.5 常驻服务与客户端

**`mdnsd`**（daemon）：
- 服务模式：解析参数 → 选网卡 → 发布 mDNS → 启动同步与端口探测 → 维护注册表。
- 消费模式：选网卡 → 加入组播监听 → 内存中维护本地注册表缓存（不发布、不响应、不落盘）。
- `mdnsd service install|uninstall` 生成并安装 systemd unit / launchd plist / Windows Service（`golang.org/x/sys/windows/svc`）。

**`mdns-cli`**（客户端，无本地 daemon 也能工作）：

- `mdns-cli list`：`SnapshotRequest` + mDNS 浏览聚合去重，输出表格：`主机名(.local) / 原始主机名 / 名称 / 域名 / IP / 端口(状态) / 更新时间`；`--json` 供脚本用。
- `mdns-cli query <主机名|域名|名称|原始主机名>`：显示该节点详情 —— 规范主机名与 `.local` 解析结果（系统解析 + 客户端兜底）、原始主机名、IP、端口及状态（含 `CheckedAt`）；`--verify-ports` 实测从客户端连接；`--system` 仅验证 OS 解析。
- `mdns-cli doctor`：网卡筛选结果、组播自检、可见节点数、每个条目的系统解析 vs 客户端解析、平台修复提示（Windows 专用网络、Linux systemd-resolved）。
- 客户端无持久状态。

---

## 6. 项目结构

```
go.mod                       module mdns
cmd/mdnsd/                   daemon：服务模式 + 消费模式 + service install/uninstall
cmd/mdns-cli/                客户端：list / query / doctor
internal/config/             命令行参数解析与校验（无 YAML）
internal/registry/           Entry、合并、Seq 决胜、TTL 过期、事件订阅
internal/mdns/               responder / publisher / querier、probe 冲突处理
internal/sync/               组播传输、报文编解码、announce/snapshot 状态机
internal/ports/              端口配置解析与 TCP 状态探测
internal/client/             list / query / doctor 逻辑
internal/service/            systemd / launchd / windows svc 安装
internal/platform/           网卡筛选、默认路由、组播自检、OS 解析测试
docs/design.md               协议与记录格式说明
```

---

## 7. 实施里程碑

1. **M1 核心**：`registry` + `mdns` 发布/查询；`mdnsd dev-01` 单节点发布 `<host>.local`，`mdns-cli list/query --system` 验证系统可解析。
2. **M2 联邦同步**：`sync` 的 Announce/Snapshot/Bye 与过期合并；多进程本机回环联调，含消费模式节点不发布、缓存纯内存。
3. **M3 端口状态**：`ports` TCP 周期探测（仅对外 IP 可连才 open）、状态发布与变更重发；`mdns-cli` 展示端口与状态。
4. **M4 网卡与平台**：网卡主动筛选/自检、IP 变化重发；三平台 service install、`docs/design.md`；按 macOS 实测决定是否加 DNSSD 后端。

---

## 8. 验证

- **单元测试**：registry 合并/Seq 决胜/TTL；sync 编解码与分片；主机名规范化与冲突后缀；参数解析；端口探测（本地起临时 listener，分别验证 0.0.0.0 监听 = open、仅 127.0.0.1 监听 = closed、无人监听 = closed）；网卡名称过滤规则。
- **集成测试**（本机回环组播，起 3 个服务实例 + 1 个消费实例）：
  - `mdns-cli list` 看到 3 条且看不到消费实例；
  - `mdns-cli query dev-02` 显示原始主机名、端口（对外监听中为 open、仅回环或未监听为 closed）；
  - kill 一个实例后 90s 内（或 Bye 后立即）消失。
- **手工验收（每平台）**：
  - macOS：`dns-sd -B _mdnsreg._udp`、`dscacheutil -q host -a name <host>.local`、`ping <host>.local`
  - Linux：`avahi-browse -rt _mdnsreg._udp`、`resolvectl query <host>.local`
  - Windows：`Resolve-DnsName <host>.local`（专用网络配置）

---

## 9. 风险与边界

- **组播可达性**：Wi-Fi 客户端隔离、交换机 IGMP snooping 会阻断发现；`doctor` 给出网络诊断提示。跨网段用 `--peer` 单播同步，需要系统解析时在本网段跑 `consume --peer --proxy-publish`（见 README「跨网段」）。
- **Windows 网络配置文件**：公用网络下系统 mDNS 解析可能被禁用，需改为专用网络或注册表开关；运行 daemon/客户端本身不需要管理员（5353/5354 非特权端口）。
- **安全**：mDNS/同步默认信任局域网；v1 不做认证，后续可加同步通道 HMAC。
- **与系统 responder 共存**：macOS `mDNSResponder`、Windows DNS Client 也占用 5353；实测冲突则 macOS 切 DNSSD 后端。
- **端口状态为本地自检**：只探测本机对外 IP，最长滞后一个探测周期；远程真实可达性用 `query --verify-ports` 验证。
- **非 `.local` 域名**：系统不为其发 mDNS 查询，只能由 `mdns-cli` 解析（已排除宿主机 DNS 代理与 hosts 方案，`--docker` 的容器 DNS 也不解析）。

---

## 10. TODO

### 待设计/确认
- [x] macOS 是否必须用 DNSSD cgo 后端（M1 实测：纯 Go responder 在 5353 上可被 Bonjour 解析，无需 cgo）。

### 实施清单
- [x] M1-1 `internal/config`：位置参数 `hostname [ports...]` 与 flags 解析校验
- [x] M1-2 `internal/registry`：Entry 模型、合并、Seq、TTL 过期、订阅
- [x] M1-3 `internal/mdns`：responder、A/PTR/SRV/TXT 发布、probe 冲突后缀
- [x] M1-4 `internal/mdns`：querier（A + PTR 浏览）
- [x] M1-5 `cmd/mdns-cli`：`list` / `query` 基础输出
- [x] M2-1 `internal/sync`：报文编解码、分片、Announce/SnapshotRequest/Snapshot/Bye
- [x] M2-2 消费模式：不发布只监听，内存缓存（不落盘）
- [x] M2-3 多实例回环集成测试
- [x] M3-1 `internal/ports`：TCP 端口解析、对外 IP 周期探测（回环监听不算 open）、状态变更触发重发
- [x] M3-2 `mdns-cli query` 展示端口状态与 `--verify-ports`
- [x] M4-1 `internal/platform`：网卡筛选、虚拟网卡黑名单、默认路由选择、组播自检、IP 变更重发
- [x] M4-2 `internal/service`：systemd / launchd / Windows Service 安装卸载
- [x] M4-3 `mdns-cli doctor` 全平台检查项
- [x] M4-4 `docs/design.md` 与三平台实测验收

### M5 产品改进
- [x] M5-1 消费模式刷新本机系统 mDNS 缓存（新增/变化立即查询，60s 续期，每秒最多 32 个），本机回环状态端点
- [x] M5-2 主机名冲突（`duplicate-hostname`）与 `seq-jump` 只做标记：list/query/doctor/日志展示，不改合并规则
- [x] M5-3 `mdnsd service status|restart|logs` 三平台、`--log-file`、消费模式可装为服务
- [x] M5-4 `mdns-cli list` 多 IP 本机可达性确认（`*` / `?` 标记、可达优先、`--no-verify`）
- [x] M5-5 跨网段：`--peer` 单播拉取/推送，`consume --proxy-publish` 代理发布，`doctor` 无节点提示，`age_ms` 防止互相转发续命
- [x] M5-6 `started_at` / `changed_at`：`UPTIME` 列、重启识别、monitor 变化说明
- [x] M5-7 同步修复：相同 `seq` 的 announce 续期 TTL；`bye` 在进行中的 announce 之后发送

### M6 可靠性
- [x] M6-1 节点标识持久化（`--state-dir`）、启动快照、`ttl_ms`、改名清理旧记录、同机多进程共用同步端口
- [x] M6-2 服务安装：systemd `StateDirectory`、Windows 计划任务无时限且自动拉起
- [x] M6-3 同步通道使用所有选中网卡并跟随变化，两种模式共用网卡监控，启动时等待网卡
- [x] M6-4 mDNS 兼容：缺失类型用 NSEC 应答、单播应答回显 ID 和问题、超长 `svc=` 分段
- [x] M6-5 快照只由 3 个节点应答，不足时再问全部；`query` 收到应答即返回，`doctor` 并发检查
- [x] M6-6 `--version` / `--help`，PR 自动检查（Linux、macOS、Windows）
