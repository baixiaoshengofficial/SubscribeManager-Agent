# 测速 Agent

在 SubscribeManager 的「Agent 管理 → 添加 Agent」创建配对记录，在执行测速的设备上运行网页生成的安装命令。Agent 显示在线后，浏览器可以测延迟、测下载速度、查看结果和排序。关闭浏览器后 Agent 仍可保持连接。

| 系统 | 可用架构 |
| --- | --- |
| Windows | x86-64、ARM64 |
| macOS | Intel、Apple 芯片 |
| Linux / OpenWrt | x86-64、ARM64、ARMv5/v6/v7、MIPS/MIPSEL（软浮点）、MIPS64/MIPS64EL、RISC-V 64 |

Agent 会优先使用经过验证的 Mihomo 版本，首次需要时从正式发布页下载并校验 SHA256。下载失败时会尝试设备已有的 Mihomo 或 OpenClash 内核。可以用 `--mihomo` 指定路径，Agent 日志会记录实际版本。Agent 为测速单独启动临时内核进程，控制接口绑定到本机，TUN 关闭。

长期运行时，可以把配对令牌放在仅运行 Agent 的账号可读的文件中，并用 `--token-file` 启动。Agent 主动连接 SubscribeManager 的 HTTPS 地址，断线会自动重连。

代理延迟和下载测速通过所选节点发起。下载测速可选择单连接或 8 路并发，通过 Cloudflare 的下载端点测量吞吐量。各节点依次测速，每个节点可选择 25 MB、250 MB 或 1 GB 的下载上限。单次 HTTP 请求最多下载 25 MB，一轮下载采样最长 10 秒。TCP 延迟测量 Agent 到节点端口的连接时间，ICMP 使用测速设备自带的 `ping` 或 `ping6`。

使用 Tailscale 地址或 MagicDNS 名称的节点时，运行 Agent 的设备应通过系统隧道加入 tailnet。Agent 从本机 Tailscale 客户端读取对端地址。

Linux 和 OpenWrt 上，Agent 会自动识别本机正在使用的 Tailscale 子网路由，以及 Tailscale 已建立直连、路由落在本地网段的对端。其他私有地址可在 Agent 设备上通过 `--allow-private 192.168.50.4` 单独授权，多个 IP 用逗号分隔。OpenWrt 的对应 UCI 选项是 `subscribemanager-agent.main.allow_private`。

## OpenWrt 开机启动

运行 `uname -m` 查看路由器架构。需要手动安装时，下载对应 Agent 和发布页提供的开机启动脚本，将它们复制到路由器上的 `/usr/bin/subscribemanager-agent` 和 `/etc/init.d/subscribemanager-agent`。

在 `/etc/config/subscribemanager-agent` 填写服务器地址和令牌文件路径：

```text
config agent 'main'
    option server 'https://subscribe.example.com'
    option token_file '/etc/subscribemanager-agent.token'
```

把网页命令中 `--token` 的值写入令牌文件，然后启用服务：

```sh
chmod 600 /etc/subscribemanager-agent.token
chmod 755 /usr/bin/subscribemanager-agent /etc/init.d/subscribemanager-agent
/etc/init.d/subscribemanager-agent enable
/etc/init.d/subscribemanager-agent start
logread -e subscribemanager-agent
```

未安装内核时，配置中可通过 `option data_dir` 指定有足够空间的缓存目录。默认使用 `/tmp/subscribemanager-agent`，重启后需要重新下载；可通过 `option mihomo` 使用已有内核。

## 开发

使用 Go 1.24 或更新版本。运行 `go run ./cmd/build` 生成各架构的可执行文件和清单。运行 `go test ./...` 执行测试。

## 一键安装

在 SubscribeManager 的「Agent 管理」创建记录。根据目标设备的系统复制一条命令，在该设备上运行。脚本识别处理器架构、校验下载内容，并注册启动项。Windows 使用登录任务，macOS 使用 LaunchAgent，支持 systemd 的 Linux 使用用户服务，OpenWrt 使用 procd。没有用户 systemd 的 Linux 会启动后台进程，重启后可重新执行安装命令。

安装命令可通过 SubscribeManager 站点下载发布文件，也可以从 GitHub 发布页运行安装脚本。配对令牌由 SubscribeManager 生成并保存在设备本地。重新安装时请在管理页获取新命令。管理页删除记录后设备的旧令牌会失效。

## 发布

推送形如 `v0.1.0` 的标签后，GitHub Actions 会从同一个提交构建安装脚本、原生 Agent 和校验文件。也可在 Linux 上运行 `./installer/package.sh v0.1.0`，获取 `dist/` 下的发布文件。
