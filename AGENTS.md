# AGENTS.md — lann

> 给 AI 编码代理（和人类贡献者）的工作规范。改代码前先读完这页，再按「文档地图」查细节。
> 优先级：本文件 / docs → 全局个人偏好；涉及线协议时以 docs/protocol.md 为准，改协议必须同步改文档。

## 1. 项目是什么

lann 是一个 **Go 单二进制** 的局域网通知器：把桌面通知从一台机器发到同一局域网（含 Tailscale / WireGuard 等虚拟局域网）的另一台机器。

- 传输：UDP 单播（P2P）；组播（`239.255.42.99:47890`）只用于发现。
- 可靠性：应用层 ACK + 重试 + 去重；不做 TCP。
- 安全：可选 HMAC-SHA256 预共享密钥，**只校验完整性和来源，不加密**。
- 后端：Linux notify-send / Windows Toast / Android（dsh-go 手机桥）/ exec / 日志。
- 外壳：CLI、内嵌网页控制台、Android 用 bash 守护 `lannd`、dsh-go 插件常驻。

## 2. 文档地图（先查文档，再读源码）

| 想了解 | 读 |
| --- | --- |
| 怎么用、各平台部署、排错、退出码 | README.md |
| 组件怎么拼、包依赖、进程/goroutine、NOTIFY 时序 | docs/architecture.md |
| 帧格式、JSON 载荷、发现/重放/去重/限速规则 | docs/protocol.md |
| 手机端 lannd 看护、status.json 契约 | deploy/android/README.md |
| Windows Toast/Firewall | deploy/README-windows.md |

## 3. 常用命令

```sh
cd lann
make build        # 本机静态二进制 ./lann（CGO_ENABLED=0）
make test         # go test ./...
make integration  # 真实 UDP loopback 集成测试（-tags integration）
make cross        # linux-arm64 / linux-amd64 / windows-amd64
make dist         # build + cross
make smoke        # build 后跑 scripts/smoke.sh

go vet ./...      # 改完必跑
```

运行：

```sh
./lann listen                 # 常驻收包（UDP 47890）
./lann send --to <ip>:47890 --title hi --body there
./lann discover --timeout 3s
./lann doctor                 # 网卡/端口/密钥/通知后端自检
./lann web --addr 0.0.0.0:8787
```

同机测两个进程必须各自 `--state-dir /tmp/xxx`，否则共用 node-id，接收端会把自己的包当回环丢掉。

## 4. 架构硬约束（改代码前确认不违反）

### 4.1 依赖方向

- 只允许 `cmd/lann → engine → transport/discovery/notifier/security/proto/clock`；叶子包之间可以互相依赖。
- `engine` 不 import `cmd`；`notifier` 不 import 任何 lann 包；禁止循环依赖。
- 接口定义在**消费方**（如 discovery.Sender、notifier.Runner），实现放提供方，测试用 fake。
- 改动后用 `go list -deps ./internal/...` 或 `go vet ./...` 自检。

### 4.2 分层职责

| 包 | 负责 | 不做 |
| --- | --- | --- |
| internal/proto | 40B 帧头 + JSON 载荷编解码 | 不碰 socket、不验签 |
| internal/security | HMAC、去重、重放窗口、限速 | 不认识帧外业务 |
| internal/transport | UDP socket、JoinGroup、组播逐网卡发送 | 不解析载荷、不管 ACK |
| internal/discovery | peer 表、心跳、DISCOVER 探测 | 不直接构造帧（走 Sender 接口） |
| internal/notifier | Notifier 接口、平台后端、回退链 | 不知道协议 |
| internal/engine | 编排：收包校验→去重→分发、ACK/重试 | 不含平台分支、不解析 flag |
| internal/config | JSON 配置、默认值、校验、env 覆盖 | 不启动任何东西 |
| internal/state | node-id 持久化（0600，原子写） | 不持有运行时状态 |
| cmd/lann | 子命令、flag、装配、web、doctor | 不放协议细节 |

### 4.3 协议是契约

- 帧 Magic/版本/字段布局、帧类型编号、Flags 位、保留位、载荷字段和语义都算对外契约。
- 改线格式必须：同步 docs/protocol.md、升级 version、考虑旧 peer 兼容（v1 已发布）。
- 所有整数大端；单包 payload 上限 1400B，**v1 不分片**；仅 IPv4。
- 发送永远单播，组播只用于发现；虚拟网卡（tailscale/zt/wg/tun/tap/utun）默认跳过组播。
- HMAC 只覆盖完整性和来源，不要把它当加密，也不要把秘密写进通知正文。

### 4.4 平台代码

- 用 build tag 隔离平台：`backend_linux.go` / `backend_windows.go` / `backend_other.go`。
- 新平台 = 实现 Notifier 接口 + 接进回退链，不在 engine 里加 if-OS。
- 自动回退链：android → notify-send → 日志；失败语义保持「后端失败回 ACK rejected，发送端退出码 5」。

### 4.5 退出码与配置（兼容性面）

- 退出码：0 成功 / 2 用法配置错 / 3 安全拒绝 / 4 等 ACK 超时 / 5 对端通知失败 / 6 传输错误。新增或改语义必须更新 README。
- 配置优先级：flag > 环境变量 > 配置文件 > 默认值。改默认值同步 README 的配置块。
- 状态文件 JSON 字段（lannd status.json）是 dsh-go 插件契约，**不要改 key**。

### 4.6 web 与守护

- web 无认证、只接受同源 POST，靠 `exec` 自己跑 CLI 子进程；不要引入前端构建链或外部依赖，页面是单文件内嵌的。
- web 不绑 UDP 端口；监听由 `POST /api/listen/start` 拉起，web 是它的父进程。
- lannd 只直接看护 web；listen 由 web 管，lannd 轮询 /api/status 补拉。别把 lannd 改成自己起 listen，否则网页显示与端口归属会双份。

## 5. 代码风格与测试

- Go 1.22+，标准库优先；唯一正式的第三方依赖是 `golang.org/x/net`（逐网卡组播）。新增依赖需说明理由。
- 必须 gofmt；小函数、小包、表驱动测试；错误用 `fmt.Errorf("...: %w", err)` 包装。
- 注释写「为什么/契约」，不复述代码。
- 协议测试有 golden 十六进制用例；改帧编码先补/改测试。
- 需要真实 socket 的测试放 `test/`，加 `//go:build integration`。
- 本机（Android proot）跑不了 `-race`（ThreadSanitizer 不支持该 VMA 范围），属环境限制，不是回归。

## 6. AI 协作流程

开工前：

1. `git status` + `git log --oneline -5`，确认工作区干净、不覆盖别人的改动。
2. 按文档地图读相关文档；找同类的现有实现照做，别自创模式。
3. 涉及协议/配置/状态文件/CLI 输出/退出码时，先判断是不是兼容性变更。

改动中：

- 一个 commit 只做一件事；提交信息用 `area: 简述`（参考历史：`proto:`、`android:`、`docs:`、`harden ...`）。
- 不要顺手大重构、不要重排文件、不要改无关格式。
- 不要在代码里硬编码个人 IP、路径、token。

收尾（把结果说清楚）：

1. `gofmt -l .`、`go vet ./...`、`make test`；改 socket/发现/传输加 `make integration`；跨平台加 `make cross`。
2. 确认 `git status` 里只有预期文件；二进制和 `dist/` 不提交（.gitignore 已挡）。
3. 汇报：改了什么、怎么验证的、有无协议/配置兼容影响、还有什么没做。

## 7. 禁区与坑（文档已验证）

- **不要提交** 密钥 `~/.config/lann/key`、bridge token、真实内网地址清单、日志。
- 同机测试不隔离 state-dir → 互相丢包（最常见假 bug）。
- 本机 Tailscale 是 userspace 模式（无 TUN）：UDP 发 100.x 永远 exit=4，不是代码 bug。
- 单包超 1400B 会报 `message too large`；v1 不做分片。
- web 默认 `0.0.0.0:8787` 且无认证，只能放在可信网络。
- Android 桥 token 会变；listener 只自动重连一次，App 重启后失败先看 `web-listen.log`。
- 改 lannd 状态 JSON key 会直接弄坏插件面板。

## 8. 目录速览

```
cmd/lann/         子命令 + web + doctor + 内嵌 webui
internal/         proto / transport / discovery / security / notifier / engine / config / state / clock / version
deploy/           systemd unit、launchd plist、Windows 说明、android/lannd
docs/             protocol.md（协议）、architecture.md（架构）
scripts/          smoke.sh、web.sh
test/             集成测试与压测（-tags integration）
```

## 9. 已知缺口（改动前知悉）

- 已采用 **AGPL-3.0**（见 LICENSE）；分发/修改时注意许可证义务。
- 无 CI；测试靠本地 make。
- web 无认证；macOS 无通知后端（只有日志）；IPv6、分片、加密均未实现（v1 明确不做）。
