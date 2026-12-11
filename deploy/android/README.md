# lannd —— lann 的看护进程（Android / proot）

`lannd` 是一个不依赖 systemd、cron 的纯 bash 看护进程（supervisor），让 lann 在
Android proot 的 Ubuntu 里常驻：它自己盯着 `lann web`，并保证网页控制台里的
**监听（listen）**一直在线。

## 分工

| 进程 | 谁启动 | 谁看护 | 端口 |
| --- | --- | --- | --- |
| `lann web` | lannd（唯一直接子进程） | lannd：死了按退避重启 | HTTP 8787 |
| `lann listen` | `lann web`（`POST /api/listen/start`） | lannd 轮询 `/api/status`，掉了再 POST 一次 | UDP 47890 |

为什么监听要交给 web 管：lann web 的网页控制台把监听当成自己的子进程（有状态显示和
「启动 / 停止监听」按钮）。如果 lannd 自己另起一个 `lann listen`，网页会一直显示
「监听未启动」，用户再去点按钮还会造成双份监听 / UDP 端口冲突。所以 lannd 只做两件事：
**web 挂了重启 web；监听挂了让 web 再拉一次**。

## 文件

```
deploy/android/
  lannd                 看护脚本（bash，无第三方依赖）
  lannd.conf.example    配置模板（复制成同目录 lannd.conf 生效）
  README.md             本文
```

状态目录默认 `~/.config/lann/daemon/`（权限 700）：

```
lannd.pid        看护进程 pid；第二行是脚本绝对路径（防止误认别人的 pid）
lannd.lock       单实例 flock 锁文件（0 字节，常驻无副作用）
status.json      单行 JSON，给 dsh-go 插件直接读
lannd.log        lannd 自己的日志
web.log          lann web 的 stdout / stderr
web-listen.log   web 拉起的监听进程的日志（web 写在 <state-dir>/web-listen.log）
node-id          web / 监听进程的 node id（因为 lannd 给 web 传了 --state-dir）
```

## 快速开始

```sh
cd /root/workspace/lann/deploy/android
./lannd start          # 等 web + 监听都就绪才返回 0
./lannd status         # 人读
./lannd status --json  # 给插件/脚本
curl -s http://127.0.0.1:8787/api/status
./lannd stop           # web 和监听一起关
```

`lannd start` 做的事：清理本守护上次的残留 → `setsid` 后台起 `lannd run` →
起 `lann web` → 等 `/api/status` 可达（≤10s）→ `POST /api/listen/start` →
确认 `listen.running=true`（≤8s）→ 返回 0。已在运行则幂等返回 0。

## 命令

| 命令 | 说明 |
| --- | --- |
| `lannd start` | 启动（幂等；web + 监听都就绪才返回 0） |
| `lannd boot` | 同 `start`（给 dsh-go 引擎插件在引擎启动时调用） |
| `lannd stop` | SIGTERM 看护进程，它先优雅停 web（web 会 SIGINT 监听），≤6s 后 KILL 兜底，再清残留 |
| `lannd restart` | `stop` + `start` |
| `lannd status [--json]` | 人读概况 / 单行 JSON；`--json` 退出码恒 0，请读 `.running` |
| `lannd logs [-f] [-n N]` | 看 lannd.log（默认 40 行，`-f` 跟踪） |
| `lannd run` | 前台跑看护循环（调试用，`start` 后台调用的就是它） |

## status.json（dsh-go 插件契约）

单行 JSON，字段顺序如下（插件按 key 读，别改 key）：

```json
{
  "running": true,
  "pid": 12345,
  "started_at": "2026-12-12T01:23:45+08:00",
  "uptime_s": 67,
  "web_addr": "0.0.0.0:8787",
  "web_url": "http://127.0.0.1:8787",
  "notifier": "android",
  "web":    { "pid": 12346, "running": true, "restarts": 0 },
  "listen": { "pid": 12347, "running": true, "restarts": 1,
              "log_path": "/root/.config/lann/daemon/web-listen.log" }
}
```

- `running/pid`：看护进程；`started_at` 带 `+08:00`，`uptime_s` 每秒重算写入。
- `web`：lannd 直接看护的子进程。
- `listen`：真实值取自 web 的 `/api/status`；`restarts` 是 lannd 拉起监听的次数。
- `notifier`：优先取 `/api/status` 的真实后端名，其次读 lann 配置的
  `notify.backend`，都没有是 `Auto`（小写 `Auto` → `auto`）。
- 每 ~5s 和状态变化时原子更新（临时文件 + mv）。

## 配置

环境变量或配置文件（`LANND_CONF` 指定，或脚本同目录 `lannd.conf`）：

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `LANN_BIN` | `../../lann`，回退 PATH | lann 可执行文件 |
| `LANND_STATE` | `~/.config/lann/daemon` | 状态目录 |
| `LANND_WEB_ADDR` | `0.0.0.0:8787` | web 监听地址 |
| `LANND_WEB_ARGS` | 空 | 追加给 lann web 的参数 |
| `LANND_NOTIFIER` | 空（自动） | 覆盖 status.json 的 notifier |

## 自启

Android proot 没有 systemd / cron 自启，pid 1 不是 init。由 dsh-go 的本地插件
`local-lann` 在每次引擎启动时调 `lannd boot`（幂等）；也可以手动写进 shell rc：

```sh
/root/workspace/lann/deploy/android/lannd boot >/dev/null 2>&1 || true
```

不要装 systemd unit（proot 里没 systemd）。

## 端口与安全

- UDP `47890`：`lann listen` 收通知（组播 `239.255.42.99`）。
- HTTP `8787`：`lann web` 网页控制台，**没有任何认证**。默认绑
  `0.0.0.0:8787`，同一局域网任何人都能发通知、看状态、启停监听。只给自己 /
  Tailscale 用请改成 `LANND_WEB_ADDR=127.0.0.1:8787`（然后 `lannd restart`）。
- lannd 不设置通知后端：Android 通知后端来自 lann 自己的
  `~/.config/lann/config.json` 的 `notify.backend`（其它任务负责写这份配置）。

## 已知限制 / 注意

- 在网页里点「停止监听」会在 ~2s 内被 lannd 拉回（这是设计目标）。要真正全停用
  `lannd stop`，别在网页里点。
- 只按「web 进程死亡」重启 web；如果 web 进程活着但 HTTP 卡死，lannd 只记日志
  （`web API 不可达`），需要手动 `lannd restart`。
- `lannd stop` 之后 status.json 的重启计数会复位为 0。
- `kill -9` 看护进程会留下 web / 监听孤儿；下一次 `lannd start` 或
  `lannd stop` 会扫 `/proc/*/cmdline` 精确清理：只杀「可执行路径 ==
  `$LANN_BIN`」且命令行含 `listen ... --log-file <state>/web-listen.log` /
  `web ... --addr <addr>` 的进程，不按进程名泛杀。
- web 用 `--state-dir $LANND_STATE` 启动，所以 web / 监听的 node-id 在
  `$LANND_STATE/node-id`，和 `lann doctor` 默认读的 `~/.config/lann/node-id`
  不是同一个；不影响收发（发通知的身份是发送方自己的 node-id）。
- 需要 curl（问 web 的 `/api/status`）。

## 排障

```sh
./lannd status --json            # 结构化状态
./lannd logs -n 60               # lannd 日志
tail -n 60 ~/.config/lann/daemon/web.log
curl -s http://127.0.0.1:8787/api/status   # 监听真相在这里
./lannd stop                     # 兜底：停掉并清理所有匹配进程
```

## 实测（本机 Android proot，Ubuntu 24.04 / bash 5.2）

2026-12-12 在本机实测（端口 8787 / 47890，仓库二进制 `lann 0.1.0-dev`，配置 `notify.backend=android`）：

| 用例 | 结果 |
| --- | --- |
| `lannd start` | 1.1s 返回 0：supervisor 22894 / web 23116 / 监听 23226；`/api/status` 里 `listen.running=true`，`GET /` 200 |
| `POST /api/listen/stop` | 2s 内监听被 lannd 重新 POST 拉起（pid 26050 → 26375），`listen.restarts` 0→1 |
| `kill -9` web 子进程 | 3s 内新监听 27026 起来，4s 内新 web 26978 可见（web_restarts 0→1）；孤儿监听 26375 被清掉，web/监听各 1 个 |
| 双 `lannd start` | 第二次输出「已在运行」，看护进程数 1、web 1、监听 1 |
| `lannd stop` | 0 个 lannd/web/监听进程残留，lannd.pid 已删，tcp 8787 / udp 47890 重新 bind 全部 FREE |
| `lannd restart` | 单看护进程 + 单 web + 单监听，notifier=android |
| `kill -9` 看护进程 | 下一次 start 按命令行特征清掉残留 web/监听后再拉起（日志「结束 残留 web pid=20107」），最终各 1 个 |

> 说明：`status.json` 的 restarts 是 supervisor 写的，事件后最多滞后约 2s；
> `lannd status --json` 的 listen pid/running 是实时问 web API 的。

> 端口可用性用 Python 直接 bind 验证（本机没装 ss/netstat/lsof）。
