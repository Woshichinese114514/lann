# Windows 部署提示

## 1. 注册 Toast AppID（免管理员）

    lann setup windows-appid

它只写 HKCU\Software\Classes\AppUserModelId\Lann.Notify（DisplayName=lann），
不碰 HKLM、不改系统设置。没注册时 Toast 可能不显示或显示成别的应用名。

## 2. 防火墙放行 UDP

首次绑定端口时 Windows 可能弹出防火墙询问；选「专用网络」允许即可。
若错过，用管理员 PowerShell 补一条（端口按 config.network.port，默认 47890）：

    New-NetFirewallRule -DisplayName "lann" -Direction Inbound -Protocol UDP -LocalPort 47890 -Action Allow -Profile Private

## 3. 开机自启（当前用户，无需管理员）

    schtasks /Create /TN lann /SC ONLOGON /RL LIMITED ^
      /TR "C:\Users\<you>\bin\lann.exe listen"

或用「启动」文件夹放一个指向 lann.exe 的快捷方式（参数 listen）。

## 4. 排错

    lann doctor
    lann listen --log-level debug --log-file %TEMP%\lann.log

- Toast 不弹：先跑 lann setup windows-appid；仍不行时 lann doctor 里 notifier 会显示 log 回退。
- 收不到包：确认防火墙、两台机器 port 一致、静态 peer 写的是对端可达 IP（Tailscale 下用 100.x 地址）。
