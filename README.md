# lann — 局域网通知（Go，单二进制）

在同一局域网（含 Tailscale / WireGuard 等虚拟局域网）里把桌面通知发给另一台机器。

    lann listen     # 常驻收包 -> 弹系统通知（无桌面时写日志）
    lann send       # 构造 NOTIFY -> UDP 单播 -> 等 ACK
    lann discover   # 看在线节点（组播探测 + 静态 peer）

- 文档：[协议](docs/protocol.md) · [架构/生命周期](docs/architecture.md)
- 传输：UDP 单播（P2P），组播只用于发现；可选 HMAC-SHA256 预共享密钥
- 可靠性：应用层 ACK + 重试；去重键 (SenderID, MsgID)
- 零依赖：除 golang.org/x/net（逐网卡组播）外全部标准库，CGO 关闭，静态二进制

> 注意：只做 P2P 单播发送；组播广播发送留了接口但 v1 不实现。消息不加密（仅完整性 + 来源校验），见「安全模型」。

## 快速开始

    # 1) 生成默认配置（~/.config/lann/config.json）
    lann config init

    # 2) 自检：网卡、组播、端口、密钥、通知后端
    lann doctor

    # 3) A 机常驻接收
    lann listen

    # 4) B 机发送（IP 从 Tailscale 或局域网拿到）
    lann send --to 100.64.0.5:47890 --title "构建完成" --body "耗时 42s"

    # 5) 看谁在线
    lann discover --timeout 3s

    # 6) 网页控制台（可选）
    lann web --addr 0.0.0.0:8787     # 浏览器打开 http://<本机IP>:8787

    # 7) 手机本机常驻（listen + web 一起跑，收通知弹 Android 通知）
    deploy/android/lannd start

首次运行会在配置目录生成 node-id；同一台机器跑两个 lann 进程做测试时必须用不同的 --state-dir，否则会共用 node id 而互相丢包。

## 批量发送与网页控制台

    lann send --to laptop --title "批 {n}/{total}" --body "第 {n} 条" --repeat 50 --rate 20
    lann web --addr 0.0.0.0:8787

- --repeat N：发 N 条，标题/正文里的 {n} / {total} 会替换成序号和总数；消息 ID 每条都不同。
- --rate R：每秒最多 R 条（0 = 不限速）；配合 --wait 0 可以压测，配合 --wait 5s 则逐条等 ACK。
- --repeat 的输出是汇总：acked/failed/elapsed/rate/p50/p95，--json 可脚本消费。
- lann web 是单文件内嵌的本地控制台：发送、发现、启停监听、看日志、跑 doctor，全部通过本机 lann 子进程执行。
- 网页默认 127.0.0.1:8787；手机或另一台机器访问用 --addr 0.0.0.0:8787。**没有登录**，只接受同源 POST，局域网暴露前确认网络可信。
- 想让它常驻（关掉终端/回合后还在），用 scripts/web.sh start 0.0.0.0:8787；stop/status 同理。直接放后台的普通 job 可能被环境回收，所以脚本用 setsid 脱离终端。
- 手机本机推荐用 `deploy/android/lannd`：listen + web 一起常驻、自动重拉、收通知弹 Android 通知，见下面两节。
- 网页里的 send/discover 会自动用 <state-dir>/client 作为独立 state-dir，避免和监听共用 node id 而互相丢包。

## Android 手机通知（dsh-go 手机桥）

手机本机（Android + dsh-go App）可以把收到的通知直接弹成 **Android 系统通知**，走 dsh-go App 的手机桥，不需要 root、不需要 Termux:API：

    cd /root/workspace/lann
    make build
    lann config init          # 生成 ~/.config/lann/config.json
    # 把 config.json 里的 "notify": {"backend": "auto"} 改成 "backend": "android"
    lann doctor               # notifier=android，"android bridge" 行应为 connected
    lann listen               # 收到通知 -> Android 通知栏

- 桥：dsh-go App 每次启动会重写 `/var/lib/dsh-app/phone/bridge.json`（unix abstract socket + token）；`notify.backend=android` 通过它调用 App 的 `notify` 工具。App 不在跑时桥文件会过期/连不上，通知无处可弹。
- 描述文件路径可用 `LANN_DSH_BRIDGE=/path/to/bridge.json` 覆盖（测试或换位置时用）。
- 一个进程维持**一条持久连接**，单条通知约 20–70ms；`lann listen` 是同步投递，持续高频（>20 条/秒）时发送端会排队变慢，普通用途足够。
- 失败语义：显式 `backend=android` 且桥不可用时 `lann listen` 启动即失败、doctor 的 android bridge 行 FAIL；`backend=auto` 的链是 android → notify-send → 日志，桥不在会自动退回，发送端仍能收到 ACK（ack 成功但只写了日志）。
- 通知标题 = title，正文 = body；能识别发送方名字时正文末尾附 `来自 <node>`。

## 守护进程 lannd（listen + web 一起常驻）

`deploy/android/lannd` 是给手机准备的 supervisor（纯 bash，无 systemd）：

    deploy/android/lannd start      # 后台常驻：web(:8787) 拉起并看护 listen(:47890)
    deploy/android/lannd status     # 一行状态；--json 给脚本/插件
    deploy/android/lannd logs       # 守护日志（-f 跟随，-n N 行数）
    deploy/android/lannd restart
    deploy/android/lannd stop       # 连 listen + web 一起停

- 分工：lannd 直接看护 `lann web`，监听由 web 通过 `POST /api/listen/start` 拉起并看管；lannd 每 2 秒轮询 `/api/status`，哪个挂了就重拉（退避 1/2/4/8/15/30 秒），重拉次数写进状态文件。
- 网页里的「监听运行中」是真实状态；在网页点「停止监听」会被守护在几秒内拉回，要真正全停用 `lannd stop`。
- 状态/日志：`~/.config/lann/daemon/`（status.json / lannd.log / web.log / web-listen.log）。
- 默认 `LANND_WEB_ADDR=0.0.0.0:8787`，方便手机/局域网/Tailscale 访问；**网页没有登录**，只接受同源 POST，仅限可信网络。只想本机用就设 `LANND_WEB_ADDR=127.0.0.1:8787`。
- 自启：dsh-go 插件 `local-lann` 在引擎每次启动时执行 `lannd boot`，之后每 60 秒看护；App 输入框上方有状态条，面板里可启停/重启。proot 没有开机自启，手机重启后等 dsh-go 引擎起来，lannd 会自动恢复。
- 配置模板：`deploy/android/lannd.conf.example`（拷成脚本同目录的 `lannd.conf`，或用 `LANND_CONF=/path` 指定）。

## 配置

默认路径 os.UserConfigDir()/lann/config.json（Linux/macOS: ~/.config/lann/），flag 覆盖文件，环境变量少量覆盖（LANN_NAME / LANN_PORT / LANN_GROUP / LANN_KEY_FILE / LANN_LOG_LEVEL）。

    {
      "name": "pc-01",
      "node_id": "",
      "network": {
        "port": 47890,
        "group": "239.255.42.99",
        "max_frame": 1472,
        "interfaces": [],
        "exclude_interfaces": ["lo", "docker0", "veth*", "virbr*", "br-*"],
        "multicast_ttl": 1
      },
      "discovery": {
        "heartbeat": "30s",
        "peer_ttl": "90s",
        "probe_count": 3,
        "probe_interval": "500ms"
      },
      "security": {
        "mode": "auto",
        "key_file": "",
        "replay_window": "5m",
        "dedupe_ttl": "10m"
      },
      "notify": {"backend": "auto", "min_level": "info", "exec": ""},
      "peers": ["192.168.1.20:47890"],
      "log": {"level": "info", "format": "text", "file": ""}
    }

- network.interfaces 为空时自动选择 up、非 loopback、有 IPv4、支持组播的网卡；显式 --interface 会强制使用（可测 lo）。
- 名字以 tailscale / zt / wg / tun / tap / utun 开头的网卡视为虚拟网卡，默认不组播，只走静态 peer 单播。
- discovery.peer_ttl 必须 ≥ heartbeat；security.dedupe_ttl 必须 ≥ 2 × heartbeat。

## 密钥与安全模型

- 任一进程有 key 文件就签名并验签（mode=auto 自动升级为强制）；没有 key 时明文运行并打印一次警告。
- mode=require：没有 key 直接启动失败；mode=off：既不签也不验（仅调试）。
- key 文件内容可以是 hex、base64 或 ≥16 字节原文；权限非 0600 会警告。
- 生成：head -c 32 /dev/urandom | base64 > ~/.config/lann/key，两台机器放同一份。
- 不加密：载荷在局域网明文可见，HMAC 只保证完整性与来源。不要把密钥/敏感内容放进通知正文。

## 平台

| 平台 | 通知后端 | 说明 |
|---|---|---|
| Linux | notify-send → 日志 | 无桌面/无 D-Bus 时自动回退日志；exec 后端可接任意脚本 |
| Windows | PowerShell WinRT Toast → 日志 | 首次用 lann setup windows-appid 注册 HKCU AppID；防火墙需放行 UDP 47890 |
| Android（dsh-go） | dsh-go 手机桥 → Android 通知 | 配 notify.backend=android；App 在跑才有效；auto 时桥不可用退回 notify-send/日志 |
| macOS / 其他 | 日志 | 只保留 Notifier 接口，未实现平台适配（按需求不做 macOS 版） |

自定义后端：notify.backend=exec + notify.exec="notify-wrapper --flag"，命令会拿到 LANN_TITLE / LANN_BODY / LANN_LEVEL / LANN_TAG / LANN_SENDER 环境变量。

## Tailscale / 虚拟局域网

> ⚠️ 本机（Android proot）限制：tailscaled 跑的是 --tun=userspace-networking，**没有 TUN 网卡，100.x 不是本机地址**。UDP 发到 100.x（包括发给自己 100.93.217.37）不会回环到本地监听，也进不了 tailnet——实测永远 exit=4。
> 手机跨机请用同 Wi-Fi 的 192.168.x 地址；要远程走 Tailscale 得用 tailscale serve（把 web API 或 TCP 桥暴露到 tailnet），不能直接发 UDP。下面 100.x 的写法只适用于有 TUN 的普通 Linux/Windows/macOS。

组播在虚拟网卡上通常不通，所以（普通机器，有 TUN 时）：

    # 知道对端 Tailscale IP 就直接发；发现靠静态 peer
    lann listen --no-multicast --peer 100.64.0.5:47890
    lann send --to 100.64.0.5:47890 --title hi --body there

    # 用名字发送：discover 默认走组播；虚拟网卡下用静态 peer 做单播探测
    lann send --port 47890 --to laptop --title hi --body there

注意 send 用临时端口收 ACK，但组播探测仍发往配置里的 port，所以 send 的 --port 要和接收端一致（默认 47890）。

## 同一台机器自测

    /tmp/lann listen --interface lo --state-dir /tmp/lannA --port 47890 --count 1 --log-file /tmp/a.log &
    /tmp/lann send --to 127.0.0.1:47890 --state-dir /tmp/lannB --title 测试 --body 你好 --wait 3s
    /tmp/lann discover --interface lo --port 47890 --state-dir /tmp/lannC --timeout 2s

loopback 组播在本机可用；若 wlan0 组播被系统挡住，discover 会给出提示，改用 --peer。

## 退出码

0 成功；2 用法/配置错误；3 安全拒绝；4 等 ACK 超时；5 接收端通知投递失败；6 传输层错误。

exit=4 最常见的原因是**接收端根本没在跑**（本机测试时忘了先 `lann listen`，或网页里没点「启动监听」）；其次是端口/防火墙不通、两边 HMAC key 不一致。CLI 和网页都会给出提示。

## 构建与发布

    make build        # 本机 linux-arm64 静态二进制
    make test         # 单元测试（含 cmd/lann 的 web 辅助函数测试）
    make integration  # 真实 UDP loopback 集成测试
    make cross        # dist/{linux-arm64,linux-amd64,windows-amd64}
    make dist         # build + cross

Go 1.22+（本机用 1.27.5）；依赖固定 golang.org/x/net v0.33.0，GOPROXY 默认 goproxy.cn。

## 压测

    LANN_LOAD_N=1000 go test -tags integration ./test/ -run TestLoadLoopback -v

本机（Android proot arm64）实测：

| 场景 | 结果 |
|---|---|
| 1000 条顺序 ACK 发送 | 1000/1000 ack，1343 条/秒，p50 0.56ms / p95 1.3ms / p99 2.0ms |
| 1000 条 fire-and-forget 突发 | 1000/1000 收到（87ms 发完） |
| 2000 条顺序 ACK | 2000/2000 ack，1309 条/秒，p99 2.1ms，max 5.7ms |
| 2000 条突发 | 2000/2000 收到（225ms） |
| CLI 进程级 30 次 send | 30/30 ack，30 条通知，62ms/次 |
| CLI 进程级 100 次 send | 100/100 ack，100 条通知，86ms/次 |
| --repeat 20 逐条 ACK | 20/20 ack，904 条/秒，p50 0.87ms |
| --repeat 30 --rate 200 --wait 0 | 30/30 收到，165 条/秒（受 200/s 限速） |

突发是 UDP fire-and-forget，早期版本 1000 条突发只到 545/1000；把接收缓冲调到 4MB 后 2000 条也 100% 收到。CLI 每次调用都要起进程、读配置、开 socket，所以单次 60–90ms；需要高吞吐就别走多次进程，直接用引擎（send 加 --repeat 也留待后续）。

## 测试与已知限制

- go test ./... 全绿；真实 socket 集成测试见 test/e2e_loopback_test.go（-tags integration）。
- 本机（Android proot）无法运行 -race：ThreadSanitizer 不支持该 VMA 范围，属环境限制。
- 单包 payload 上限约 1400 字节（max_frame 1472）；超限报错，不做分片。
- 仅 IPv4；JSON 载荷（BSON/QUIC 只留接口）；发送端不做广播（P2P only）。
- Android 通知后端依赖 dsh-go App 的手机桥（/var/lib/dsh-app/phone/bridge.json）；App 被杀后桥断开，后续通知会失败/退回日志。
- 本机（Android proot）没有 systemd/cron 开机自启：重启手机后要等 dsh-go 引擎起来，插件才会把 lannd 拉起。

## 关于本项目：vibe coding 产物

这个项目基本是「vibe coding」写出来的：需求说个大概，代码主要由 AI 生成、反复迭代，人来试用和挑毛病。它能跑，也确实在本机日常用着，但请预期：

- 可能有**不少 bug**，尤其是边界情况、平台差异（Windows / Android / 各种网络环境）和异常路径；
- 文档与实现可能偶尔对不上，发现欢迎提 issue 指出；
- 协议 v1 只保证「目前够用」，后续仍可能调整；
- 不建议直接用在关键生产链路上，请自行评估风险。

用着有问题请见谅，欢迎提 issue / PR，或者直接 fork 改。
