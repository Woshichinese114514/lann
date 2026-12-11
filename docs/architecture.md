# lann 架构说明

> 先读 [protocol.md](protocol.md) 了解线格式；本文讲组件怎么拼、谁调谁、进程与 goroutine 怎么活。
> 使用方式见 [README](../README.md)，排错速查见技能 SKILL.md（本机 ~/.dsh/skills/lann-notify/SKILL.md）。

## 1. 一句话

lann = 一套 UDP 通知协议 + 一个单 socket 收发引擎 + 四层外壳：

    CLI（send/listen/discover/doctor）
     └─ web 控制台（HTTP 编排 CLI）
         └─ lannd 守护（bash，看护 web + listen）
             └─ dsh-go 插件（引擎启动时 boot lannd，每 60s 看护）

通知后端可替换：Android dsh-go 桥 / Linux notify-send / Windows Toast / exec / 日志。

## 2. 组件图（逻辑）

    ┌────────────────────────── cmd/lann（进程入口、flag、装配）──────────────────────────┐
    │  send / listen / discover / doctor / web / config / setup / version                │
    └───────────────┬──────────────────────────────────────────────┬────────────────────┘
                    │                                              │
                    ▼                                              ▼
          ┌──────────────────┐                          ┌────────────────────┐
          │ engine（编排）    │                          │ web 子进程管理器    │
          │  · 收发循环       │                          │  · 起停 listen      │
          │  · ACK/重试       │                          │  · exec send 等     │
          │  · 去重/验签      │                          │  · 日志 tail        │
          └───┬──────┬───────┘                          └────────────────────┘
              │      │
      ┌───────┘      └───────────────┬───────────────┬─────────────────┐
      ▼                              ▼               ▼                 ▼
┌───────────┐  ┌────────────────┐  ┌──────────┐  ┌────────────┐  ┌─────────────┐
│ transport │  │ discovery      │  │ security │  │ notifier   │  │ proto/clock │
│ UDP/组播  │  │ peer 表/心跳   │  │ HMAC/去重 │  │ 后端链     │  │ 帧/载荷/时间 │
└─────┬─────┘  └───────┬────────┘  └──────────┘  └────────────┘  └─────────────┘
      │                │
      └──────► proto ◄─┘       （transport 与 discovery 都只依赖 proto 等叶子包）

## 3. 包职责与依赖

| 包 | 负责 | 直接依赖 | 明确不做 |
|---|---|---|---|
| internal/proto | 40B 帧头、JSON 载荷、编解码、MsgID/SenderID | 标准库 | 不碰 socket、不验签 |
| internal/security | HMAC-SHA256 签名/校验、去重 TTL、重放窗口、每发送方限速 | 标准库 | 不知道帧字段、不读写文件 |
| internal/transport | 单 UDP socket、逐网卡 JoinGroup、按网卡发组播、SO_REUSEADDR、收包元数据 | proto | 不解析载荷、不管 ACK |
| internal/discovery | peer 表、ANNOUNCE 心跳、启动 DISCOVER 探测、静态 peer、TTL 过期 | clock, proto | 不构建帧（通过 Sender 接口回调 engine） |
| internal/notifier | Notifier 接口、平台后端、回退链、Android 桥 | 标准库 | 不知道协议、不 import engine |
| internal/engine | 编排：收包校验→去重→分发、ACK/重试、send/listen/discover 行为 | 上面全部 | 不含平台分支、不解析 flag |
| internal/config | JSON 配置、默认值、校验、环境变量覆盖 | 标准库 | 不启动任何东西 |
| internal/state | 持久化 node-id（0600，原子写） | config, proto | 不持有运行时状态 |
| internal/clock | 可注入的时间源 | 标准库 | — |
| internal/version | 构建元信息（ldflags 注入） | 标准库 | — |
| cmd/lann | 子命令、flag、日志、装配、web HTTP、doctor | 所有 internal 包 | 不放协议细节 |

### 依赖方向规则

- 只允许「cmd → engine → transport/discovery/notifier/security/proto/clock」与「叶子包之间」的边。
- proto、clock、security、notifier、config、version 是叶子；transport/discovery 只向下依赖叶子或半个叶子。
- discovery 通过自己定义的 Sender 接口回调 engine（依赖倒置），不 import transport 实现，测试可用 fake。
- engine 不 import cmd；notifier 不 import 任何 lann 包；没有循环依赖。
- 自检：`go list -deps ./internal/...` 或 `go vet ./...`。

## 4. 进程模型

### 4.1 手机常态（插件 + lannd + web + listen）

    dsh-go App 引擎（Node，插件宿主）
    └─ local-lann 插件（引擎启动时 lannd boot；之后每 60s 看护）
       └─ lannd run（bash，setsid 常驻；每 2s 轮询 /api/status）
          └─ lann web（HTTP 0.0.0.0:8787；lannd 唯一直接看护的子进程）
             ├─ lann listen（UDP 0.0.0.0:47890）   ← POST /api/listen/start 拉起，归 web 管
             ├─ lann send …（每次请求一个短命子进程）
             ├─ lann discover/doctor …（同上，均用 <state>/client 作 state-dir）
             └─ 读写 ~/.config/lann/daemon/web-listen.log

### 4.2 手动 / 桌面模式

    终端
    ├─ lann listen（常驻：UDP socket + 3 个发现 goroutine + 读循环）
    └─ lann send（一次性：临时 UDP 端口，等 ACK 后退出）

### 4.3 每个进程的并发与连接

| 进程 | socket / 连接 | goroutine | 退出方式 |
|---|---|---|---|
| lann listen | 1 个 UDP socket（绑 0.0.0.0:port，逐网卡 JoinGroup）；Android 后端起 1 条 unix abstract socket 长连接 | 读循环 1 + discovery 3（heartbeat/sweep/probe）+ 信号 | SIGINT/SIGTERM → 发 BYE → 关 socket |
| lann send | 1 个 UDP socket（临时端口，收 ACK 用）；组播仍发到配置端口 | Run 1 + discovery 3 + 主 goroutine（重试/等 ACK） | ACK 或超时后进程退出，全部 goroutine 结束 |
| lann web | 1 个 TCP 监听（HTTP）；不占 UDP 端口 | 每请求 1 个 HTTP goroutine；每个 send/discover/doctor 是子进程 | SIGINT/SIGTERM → 停子进程 → Shutdown |
| lannd | 无 socket，只有 HTTP 轮询（curl 2s） | 单 bash 循环 | TERM → 先停 web 与监听 |
| local-lann 插件 | 无 | Node 定时器（60s） | 引擎停止即停 |

### 4.4 共享状态与并发约定

- peer 表：RWMutex；Deduper：Mutex + TTL LRU；ACK 等待表：Mutex + 每消息 channel。
- transport 的组播发送用一把 Mutex 串行（SetMulticastInterface 是 socket 级选项，必须逐卡切换）。
- 只有一个读循环消费 socket；SendNotify 可被多 goroutine 调用（CLI 串行，web 每次请求独立进程）。
- transport.Recv 用 250ms 读超时轮询 ctx，取消后最多 250ms 退出。

## 5. NOTIFY 时序（send → listen → ACK）

    发送端                                             接收端
    ─────────────────────────────────────────────────────────────────
    解析目标（ip:port 或 peer 表名字）
    组 NOTIFY 帧（MsgID/TS/SenderID，有 key 则加 HMAC tag）
    单播 UDP ───────────────────────────────────────► 读循环
                                                       帧头校验（magic/version/长度）
                                                       验签（有 key 必验）
                                                       重放窗口（±5m）
                                                       每发送方限速（32/s，突发 64）
                                                       JSON 解码 + 字段校验
                                                       去重 (SenderID,MsgID)
                                                       未见过：通知后端 → 回 ACK ok
                                                       见过：只回 ACK dup，不重复通知
    等 ACK（0/300/900/2100ms 重发同一 MsgID）◄───────── 单播 ACK
    ACK ok/dup → 退出 0；超时 → 退出 4

细节：

1. 发送前 `SendNotify` 先解析目标；名字走 peer 表，表空时 send 会先跑约 1.5s 发现（web 也一样）。
2. 每次重发用**同一个** MsgID，接收端因此能区分「重传」和「新消息」。
3. 接收端先通知再 ACK：通知失败回 `rejected`（发送端退出 5），成功回 `ok`；重复帧回 `dup`。
4. 有 key 时任何验签失败整帧丢弃，不回 ACK（发送端只会看到超时）。
5. Android 路径：notifier → dsh-go 桥（unix abstract socket）→ JSON-RPC `initialize` → `tools/call notify` → 系统通知栏；桥断开只重连一次。
6. 无桌面/无桥时链式回退到 log，发送端仍然拿到 ACK（投递成功指的是「接收端处理完」）。

## 6. 发现与 peer 表

- 启动：向组播组发 3 次 DISCOVER（间隔 500ms），同时向每个静态 peer 单播 DISCOVER。
- 心跳：每 30s 向组播组发 ANNOUNCE，并向每个静态 peer 单播 ANNOUNCE；seq 单调递增。
- 收到 DISCOVER：向源地址单播 ANNOUNCE（不回组播）。
- peer 表：动态 peer 90s 未刷新过期；静态 peer 不删除，静默只标记 silent。
- 自己的组播回环由 SenderID 过滤；发送**永远单播**，组播只用于发现。

## 7. 生命周期与关闭顺序

### listen

1. 读配置 → 校验 → logger → node-id → key（可选）→ notifier → transport（绑定/加入组播）→ engine。
2. `Run` 启动 discovery 三个 goroutine，进入读循环。
3. 收到信号：ctx 取消 → 读循环退出 → 发 BYE（500ms 超时）→ 关 socket。

### web

1. 只读配置和 node-id，**不绑定 UDP 端口**（端口留给 listen）。
2. `POST /api/listen/start`：`exec` 自己起 `listen` 子进程，日志写 `web-listen.log`，监视 `Wait`。
3. `POST /api/listen/stop`：SIGINT → 最多等 3s → KILL；web 退出时也会停掉子进程。
4. 每个 send/discover/doctor 请求：`exec` 自己，带超时；send/discover 强制 `--state-dir <state>/client`，避免与监听共用 node id。

### lannd

1. `start`：清上次残留的 web/监听孤儿 → `setsid nohup lannd run` → 起 web → 最多等 28s 到「web 活着 + 监听 running=true」。
2. 主循环每 2s：校验 web pid（`/proc/<pid>/cmdline`）、必要时重启；轮询 `/api/status`，监听不在就 `POST /api/listen/start` 补拉；原子写 `status.json`。
3. 连续失败退避 1/2/4/8/15/30s；稳定运行 30s 后退避清零。
4. `stop`：TERM → 优雅停 web（web 会停监听）→ 超时 KILL。

### dsh-go 插件（local-lann）

引擎启动后 2s 检查 lannd，没在跑就 `lannd boot`；之后每 60s 看护；失败退避 1/2/4/8/10 分钟；面板「停止」暂停看护。

## 8. 文件与状态布局

| 路径 | 内容 | 写者 |
|---|---|---|
| ~/.config/lann/config.json | 配置 | 用户 / lann config init |
| ~/.config/lann/node-id | 8 字节 hex 节点 ID（0600） | listen/send 首次运行 |
| ~/.config/lann/key | 可选预共享密钥 | 用户 |
| ~/.config/lann/daemon/ | lannd 状态目录（pid/status.json/lannd.log/web.log/web-listen.log） | lannd / web |
| ~/.config/lann/daemon/client/node-id | web 代发时用的独立 node-id | web 子进程 |
| /var/lib/dsh-app/phone/bridge.json | dsh-go 手机桥描述（abstract socket + token） | dsh-go App |
| /sdcard/Download/DSH-Go/lann/ | 发布产物（三平台二进制 + README/SKILL/协议） | 维护者 |

## 9. 扩展点

| 接口 | 当前实现 | 替换方式 |
|---|---|---|
| transport.Transport | UDP（单 socket + 逐网卡组播） | 加 TCP（长度前缀）/ QUIC；engine 不变 |
| proto.Codec | JSON | BSON 等，帧头不变 |
| security.Signer | HMAC-SHA256 | noop / 其它算法 |
| notifier.Notifier | android / notify-send / toast / exec / log 链 | 新平台后端 |
| notifier.Runner | exec 命令 | 测试 fake |
| clock.Clock | 真实时间 | 测试 fake 时间 |
| discovery.Sender | engine 实现 | 测试 fake sender |

## 10. 设计取舍与已知限制

- 仅 UDP、仅 IPv4；单包 payload ≤ 1400B，不分片。
- 不加密：HMAC 只保证完整性与来源，正文在局域网明文可见。
- ACK 是应用层确认，不等价于用户看到通知（后端失败会回 rejected）。
- 组播在虚拟网卡/手机上常不可用：默认跳过并通过静态 peer 单播兜底。
- 手机 Tailscale 是 userspace 模式（无 TUN）：UDP 到 100.x 不通，见 README「Tailscale」。
- web 无认证，默认绑 0.0.0.0 时只应放在可信网络。
- 本机 proot 无法跑 -race（ThreadSanitizer 不支持该 VMA 范围），属环境限制。

## 11. 排错索引

| 症状 | 先看 |
|---|---|
| send exit=4 | 接收端是否在跑、端口/防火墙、HMAC key、是否发了 100.x |
| 收到但没弹窗 | `lann doctor` 的 notifier 行；Android 桥状态；web-listen.log |
| discover 为空 | doctor 的 interfaces/joined；换 --peer 单播；虚拟网卡用 --no-multicast |
| 网页打不开 | `lannd status --json`；curl 127.0.0.1:8787/api/status；lannd logs |
| 监听反复重启 | lannd.log / web-listen.log（端口占用、配置错误） |
| Web 发送无反应 | 监听是否 running；网页发 send 用 client state-dir，属独立节点 |
