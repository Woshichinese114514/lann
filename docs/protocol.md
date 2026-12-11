# lann 线协议 v1

> 组件划分、依赖方向、进程/goroutine 模型与 NOTIFY 时序见 [architecture.md](architecture.md)。

所有多字节整数采用大端（big-endian）。一个 UDP 数据报承载一个帧。

## 帧格式

| 偏移 | 长度 | 字段 | 说明 |
|---|---|---|---|
| 0 | 4 | Magic | 固定 ASCII "LN01"（0x4C4E3031） |
| 4 | 1 | Version | 协议版本，当前为 1 |
| 5 | 1 | Type | 1 ANNOUNCE / 2 NOTIFY / 3 ACK / 4 DISCOVER / 5 BYE |
| 6 | 2 | Flags | bit0 = 带 HMAC；其余位必须为 0，否则丢弃 |
| 8 | 8 | MsgID | 随机消息 ID，ACK 通过它引用原消息 |
| 16 | 8 | SenderID | 节点持久身份（首次运行生成，跨重启不变） |
| 24 | 8 | Timestamp | Unix 毫秒，接收端用它做重放检查 |
| 32 | 4 | PayloadLen | payload 字节数（不含头、不含 tag） |
| 36 | 4 | Reserved | 必须为 0 |
| 40 | N | Payload | UTF-8 JSON |
| 40+N | 32 | Tag | Flags.bit0=1 时存在：HMAC-SHA256(前 40 字节 || payload) |

- 默认 max_frame = 1472（1500 MTU − 20 IP − 8 UDP），payload 上限 = 1472 − 40 − 32 = 1400。
- 解码拒绝：长度不足、magic/version 不符、未知 Type、保留位非 0、PayloadLen 与实际不符、超过 max_frame、payload 超限。
- Tag 覆盖 header（含 PayloadLen/Flags）与 payload；不带 tag 的帧在 require 模式下被拒。

## 载荷（JSON）

所有载荷带 "v": 1（载荷版本，独立于帧版本）。

    ANNOUNCE {"v":1,"node":"pc-01","port":47890,"caps":["notify"],"seq":12}
    NOTIFY   {"v":1,"title":"构建完成","body":"耗时 42s","level":"info","tag":"ci","ts":1765432100123}
    ACK      {"v":1,"ref":"<16 hex msg id>","status":"ok|dup|rejected","err":""}
    DISCOVER {"v":1,"nonce":"<16 hex>"}
    BYE      {"v":1,"node":"pc-01"}

- NOTIFY 的 title 与 body 至少有一个非空；level ∈ info / warn / error（缺省 info）。
- ANNOUNCE 的 seq 单调递增，接收端用 seq 丢弃乱序旧数据（但仍刷新 LastSeen）。

## 行为

- 发现：启动时向组播组发 probe_count 次 DISCOVER（间隔 probe_interval），并在每次心跳（默认 30s）向组播组发 ANNOUNCE、向每个静态 peer 单播 ANNOUNCE。收到 DISCOVER 后向源地址单播 ANNOUNCE。
- peer 表：动态 peer 超过 peer_ttl（默认 90s）未刷新即过期；静态 peer 永不过期，但长时间静默会标记 silent。
- 发送：NOTIFY 单播，重试间隔 300ms / 900ms / 2100ms（共 4 次尝试），总等待 ack_wait（默认 5s）。--wait 0 表示发完即走。
- 接收：回 ACK；重复的 NOTIFY（同 SenderID+MsgID）只回 status=dup，不重复弹通知。
- 去重：TTL 默认 10 分钟，容量 4096，TTL 必须 ≥ 2 × 心跳周期。
- 重放：Timestamp 偏离本地时钟超过 replay_window（默认 ±5m）即丢弃，不会触发通知。
- 限速：每个 SenderID 默认 32 帧/秒、突发 64，超出静默丢弃。
- 签名：有 key 时每个出站帧都签名；任一帧验签失败整帧丢弃，不回 ACK、不通知。
- ACK 的 status=rejected 表示接收端通知投递失败（发送端退出码 5）。

## 传输细节

- 接收 socket：绑定 0.0.0.0:port（Unix 设 SO_REUSEADDR），用 golang.org/x/net/ipv4 逐网卡 JoinGroup；单播与组播共用同一 socket。
- 发送组播：逐网卡 SetMulticastInterface + WriteTo，串行加锁，避免 socket 级选项竞态；单播不受影响。
- send 命令绑定临时端口收 ACK，但组播目的端口固定为配置端口，方便按名字发现。
- 虚拟网卡（tailscale/zt/wg/tun/tap/utun）默认跳过组播，只走静态 peer 单播。
- IPv4 only；暂不支持 IPv6、分片、加密。

## 示例（NOTIFY，无签名）

    4c4e3031 01 02 0000 6c8f...（MsgID 8B）... 时间戳 8B ... 长度 4B ... 0
    {"v":1,"title":"hi","body":"there","level":"info","ts":1765432100123}

（完整十六进制可用 lann doctor 或测试里的 golden 用例核对；帧头常量见 internal/proto/frame.go。）
