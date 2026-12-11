# 中转接法（进阶）

平台所在的机器没有公网 IP（在局域网里：办公室或家里的一台机器、一台虚拟机）时用。一台有固定公网 IPv4 的中转服务器对外提供
`https://中转公网IP/`：中转只转发 TCP，经 WireGuard 隧道到平台所在的机器，HTTPS 在那台机器上的 Caddy 解开。证书签给中转的公网 IP
（这种接法不签域名）。

这份文档的小节号和[部署手册](README.md)（下文的"手册"）一一对应：中转专有的步骤写全，其余的写"照手册"，再列出不同的地方。
按顺序做。

脚本和模板的提示里写 `deploy/RELAY.md` 的，指这份文档的小节；写"手册"的，指部署手册。

**约定**（其余同手册）

- 地址都是示例，照着敲时换成自己的：
  - `203.0.113.10`：中转的公网 IP；
  - `10.8.0.1` / `10.8.0.2`：隧道里中转 / 平台机器的地址（和局域网网段不冲突就不用改）；
  - `192.168.1.0/24`、`192.168.1.50`：局域网网段、平台机器在局域网里的地址。
- 端口：命令里的 `22`（SSH）、`443`（HTTPS）、`51820`（WireGuard）是默认值。用了别的端口时，命令里这几个数字、云安全组、
  两端的防火墙、浏览器和拨测的网址（`https://203.0.113.10:8443/`）、证书核对命令里的 `:443` 都要一起换。
- 每段命令前写了在哪台机器上运行：**你的电脑**、**中转**、**平台机器**（平台所在的机器）、**本地控制台**（平台机器自己的控制台：
  是虚拟机的，用虚拟化平台网页上的控制台；是实体机的，接上显示器和键盘）、**云控制台**（云服务商网页上的远程连接）。

## 目录

1. [整体是怎么接的](#1-整体是怎么接的)
2. [需要准备什么](#2-需要准备什么)
3. [传包](#3-传包)
4. [平台机器：准备系统](#4-平台机器准备系统)
5. [中转：安装、防火墙、SSH 加固](#5-中转安装防火墙ssh-加固)（[5.4 网易接口经中转](#54-网易接口经中转可选)）
6. [平台机器：接通隧道](#6-平台机器接通隧道)
7. [平台机器：防火墙](#7-平台机器防火墙)
8. [平台机器：安装平台，签证书](#8-平台机器安装平台签证书)
9. [第一个管理员](#9-第一个管理员)
10. [告警和备份](#10-告警和备份)
11. [升级](#11-升级)
12. [从备份恢复](#12-从备份恢复)
13. [日常要看什么](#13-日常要看什么)
14. [出了问题怎么查](#14-出了问题怎么查)
15. [上线前的验证清单](#15-上线前的验证清单)
16. [文件都在哪](#16-文件都在哪)

---

## 1. 整体是怎么接的

```text
成员的浏览器（电脑 / 手机）
   │  https://203.0.113.10/        HTTPS 一直加密到平台机器里的 Caddy 才解开
   ▼
中转服务器（固定公网 IPv4，Debian 13）
   nginx 只做四层转发：TCP 443、80 原样转给平台机器，每条连接开头加一行 PROXY 头（写明来访 IP）。
   不解密、不存证书。上面只有它自己的 WireGuard 私钥。
   │  WireGuard 隧道：平台机器主动连出去，每 25 秒保活；中转 10.8.0.1 ⇄ 平台机器 10.8.0.2
   ▼
平台机器（局域网里；Debian 12、Debian 13 或 Ubuntu 24.04）
   Caddy：只在 10.8.0.2 上监听 443/80，只接受带 PROXY 头的连接；Let's Encrypt 给 203.0.113.10 签的证书
          （160 小时有效，Caddy 自动续期）；在这里解开 HTTPS
   │  http://127.0.0.1:8000，X-Forwarded-For = PROXY 头里的来访 IP（Caddy 自己写，访问者带来的一律不认）
   ▼
   平台（arris）：只监听 127.0.0.1:8000，只信本机传来的来访 IP
   │
   └─ 往外的连接（网易开发者平台、飞书告警、apt）：直接走平台机器所在网络的宽带，不经过中转。
      例外：网易的接口和登录可以在平台里改成经中转（5.4）——经隧道连中转的 10.8.0.1:8443，中转按主机名原样转过去
```

- 证书 160 小时有效。每次续期 Let's Encrypt 都要从公网经中转打进来验证，中转的 80 和 HTTPS 端口必须一直对全世界开放。
- 服务器密钥同手册第 1 节。

### 1.1 信任边界

在手册 1.1 的基础上，中转接法换掉第一行、多出下面几行：

| 谁 | 能做什么 | 怎么防、怎么发现 |
|---|---|---|
| 中转的 root、云服务商账号（控制台能重装系统、远程执行命令） | 看不到明文。能改平台看到的来访 IP（PROXY 头是中转写的：审计、登录限速都以它为准）、能断流量。它掌握这个 IP 的 80 端口，可以向 Let's Encrypt 另签一张这个 IP 的有效证书，用它冒充站点，解开**此后**连到它的连接；平台机器上的证书私钥不会因此泄露。网易接口经中转时（5.4），看得到平台什么时候连了哪台网易主机、传了多少字节，能断开这些连接；看不到内容（TLS 在平台和网易之间，平台照常校验网易的证书） | 云账号启用 MFA、只给负责人；中转上不放别的服务；第 13 节在 crt.sh 上查有没有不是自己申请的证书 |
| 平台机器上的任何进程、能登录平台机器的账号 | 能直连 `127.0.0.1:8000`（平台信任本机的 X-Forwarded-For）或隧道地址（自带 PROXY 头），伪造任意来访 IP；root 能读服务器密钥和数据库 | 平台机器上不给别人开账号、不装别的服务 |
| 局域网上的机器 | 隧道地址 `10.8.0.2` 的 80 和 HTTPS 能不能从局域网连到，只取决于第 7 节的防火墙；连得到就能自带 PROXY 头伪造来访 IP | 第 7 节；第 15 节第 8 步实测 |
| WireGuard | 只认对方的公钥。中转的私钥泄露等于中转被控制 | 私钥文件 600，只在各自的机器上 |

### 1.2 备份和镜像里有什么

同手册 1.2，另外：

- 平台机器的整机备份、快照（虚拟化平台的整机备份，或者磁盘镜像）里还有 WireGuard 私钥：拿到它的人还能冒充这台机器连上中转。
- 和平台机器在同一个地方（同一台宿主机、同一个机房、同一块备份盘）的备份不算异地。

## 2. 需要准备什么

**中转服务器**

- 有**固定**公网 IPv4 的云服务器（不用会回收 IP 的抢占式实例）。IP 一变网址就变。
- Debian 13（`install-relay.sh` 只认 Debian 13），1 核、1–2 GB 内存。有一个**不是 root、能 sudo** 的登录账号（最小安装没有 sudo 时：`su -` 后
  `apt install sudo && usermod -aG sudo 用户名`，重新登录）。
- 云账号启用 MFA。
- 云服务商的安全组入站放行：**TCP 80、TCP 443、UDP 51820**；**SSH（TCP 22）** 只放行你的 IP。
- **云控制台**的远程连接（VNC 或串口）能用那个账号登进系统并 `sudo`：动手之前先实际登一次。5.2、5.3 万一把 SSH 挡住，要从这里进去。
- 你的电脑上配好 SSH 公钥登录（5.3 要用）：

  ```bash
  ssh-keygen -t ed25519                      # 已经有 ~/.ssh/id_ed25519 就跳过
  ssh-copy-id -p 22 用户名@203.0.113.10
  ssh -p 22 -o ControlMaster=no -o ControlPath=none -o PreferredAuthentications=publickey 用户名@203.0.113.10 true; echo "退出码 $?"
  ```

  不问密码、`退出码 0` 就是配好了。

- 买之前先做第 15 节验证清单的第 1–3 步。

**平台机器**

- Debian 12、Debian 13 或 Ubuntu 24.04，x86-64：1–2 GB 内存（平台本身最多用 512 MB）、20 GB 以上磁盘、局域网里固定的 IP。
  装系统时选上 SSH 服务（`openssh-server`）；有一个不是 root、能 sudo 的账号，并且能在**本地控制台**里用它登录。
- 是虚拟机的：装上虚拟化平台的客户机代理（例如 QEMU 的 `qemu-guest-agent`），设成随宿主机开机自启。
- 宿主机（或者这台实体机）的 BIOS 里启用「来电自动开机」；最好配一个小 UPS。

**其它**：同手册第 2 节。

## 3. 传包

照手册第 3 节取得发布包。中转和平台机器**两台都要**传、核对、解开：

```bash
scp -P 22 arris-版本-linux-amd64.tar.gz 用户名@192.168.1.50:
scp -P 22 arris-版本-linux-amd64.tar.gz 用户名@203.0.113.10:
```

每一台上都照手册 3.3 解进一个新的 root 私有目录、和 `SHA-256` 那一行逐字对照。

## 4. 平台机器：准备系统

### 4.1 基础软件

照手册 4.1，另外装上 `wireguard-tools`、`iputils-ping`（是虚拟机的，还有客户机代理，例如 `qemu-guest-agent`）：

```bash
sudo apt install -y wireguard-tools iputils-ping
```

### 4.2 Caddy

照手册 4.2。

### 4.3 生成平台机器的 WireGuard 密钥，启用 BBR

**平台机器**：

```bash
sudo bash 包/deploy/vm/setup-wireguard.sh
```

它打印一串 44 个字符、以 `=` 结尾的**平台机器的公钥**，装中转时要用。私钥在 `/etc/wireguard/wg0.key`。

在这之前它把 TCP 拥塞控制设成 BBR（跨境隧道丢包时默认的 CUBIC 很慢）：写 `/etc/sysctl.d/99-zz-arris-bbr.conf`
（`net.core.default_qdisc = fq`、`net.ipv4.tcp_congestion_control = bbr`），当场套用、读回来核对，看到 `TCP 拥塞控制 bbr，默认队列 fq。`。
套用之后新建的 TCP 连接马上用 BBR；默认队列只对之后新建的队列生效，已经启用的网卡要重启后才换成 fq。
开机时自动套用（`tcp_bbr` 模块随之自动加载，不用另配）。中转的 `install-relay.sh` 写同一个文件（5.1），第 6 节再运行这个脚本时再核对一次。
这个文件已经有了（以前手工加过）：内容和脚本的一样就不动；不一样就换成脚本的，打印 `原来的内容不一样，已换成脚本的。`

看到 `注意：BBR 没有生效：……`：脚本照常往下做，隧道照样能用。按提示最后那条命令查，`modprobe` 报找不到模块说明内核没带 `tcp_bbr`。

## 5. 中转：安装、防火墙、SSH 加固

### 5.1 安装

**中转**：

```bash
sudo bash 包/deploy/relay/install-relay.sh 平台机器的公钥
```

对外不用 443 时加 `--https-port 8443`（第 8 节用同一个端口；这时网易接口转发换一个端口，例如 `--netease-port 9443`）；
改 WireGuard 端口用 `--wg-port`（第 6 节用同一个 `--port`）。

它做：装软件 → 生成中转的 WireGuard 密钥、启动隧道 → 配 nginx（只做四层转发；另有隧道地址 `10.8.0.1:8443` 上的网易接口转发，
5.4）→ 停用 IP 转发 →
TCP 拥塞控制改用 BBR（和平台机器写同一个文件 `/etc/sysctl.d/99-zz-arris-bbr.conf`，套用后读回来核对，其余同 4.3）→ 启用自动安全更新。
nginx 的新配置先过 `nginx -t`；nginx 在运行时只重载（正在用的连接不断开），新配置没生效就放回原来的。
**不动防火墙和 SSH**（5.2、5.3 是人工步骤）。成功时最后打印**中转的公钥**，记下来，第 6 节要用；公钥下面接着是 `TCP 拥塞控制：bbr（默认队列 fq）。`

| 看到 | 下一步 |
|---|---|
| `端口 80 已经被 X 占用`（或 443、8443） | 这台机器要专门做中转：停掉 X 的服务再运行 |
| `/etc/wireguard/wg0.conf 已经存在、不是这个脚本生成的` | 挪走它（`sudo mv /etc/wireguard/wg0.conf /root/`）再运行 |
| `没有可用的 DNS` | 加 `--resolver 'IP IP'`（阿里云上是 `100.100.2.136 100.100.2.138`） |
| `隧道没能按新配置启动：已放回原来的配置` / `nginx 没能按新配置运行：已放回原来的配置` | 看提示里的命令，修好后再运行同一条命令。nginx 的多半是隧道地址不在 wg0 上（`ip -4 addr show wg0`） |
| `……放回原来的配置也失败了：原件在 /var/lib/arris-relay/prev/…` | 用云控制台：`sudo cp -a` 原件放回提示里的位置，`sudo systemctl restart` 对应的服务 |
| `注意：BBR 没有生效：……`，最后是 `TCP 拥塞控制：BBR 没有生效` | 安装照常完成。按提示最后那条命令查（同 4.3） |

重复运行同一条命令没有副作用；上次写了配置却没重启成功的，这次会重启。用新的 `--https-port`、`--wg-port`、`--netease-port`
重新运行过的，接着改 5.2 的防火墙（放行的端口要跟着变）。

### 5.2 中转的防火墙（人工步骤）

【注意】改错了会把 SSH 挡在外面。原则：**留底 → 只在运行中加载 → 从新连接经公网验证 → 才写进开机配置**。

在**中转**上照手册第 5 节第 1–5 步做（原来的 SSH 窗口一直开着；两个窗口都断了时从云控制台登进去撤销），只有第 3 步不同：
模板换成中转的，改开头六行 `define`（SSH 端口、允许连 SSH 的来源、HTTPS 端口、WireGuard 端口、平台机器的隧道地址、
网易接口转发的端口——后两行和 5.1 的 `--vm-addr`、`--netease-port` 一致，用默认值的不用改）：

```bash
sudo install -m 600 包/deploy/relay/nftables.conf "$b/candidate.nft"
sudoedit "$b/candidate.nft"
sudo nft -c -f "$b/candidate.nft"; echo "退出码 $?"
sudo nft -f "$b/candidate.nft"; echo "退出码 $?"
```

两条都要 `退出码 0`。`arris_ssh_sources` 写原来就有的来源限制；原来没有就写 `0.0.0.0/0`，靠安全组限制来源。
第 4 步的新连接登的是 `用户名@203.0.113.10`。重启验证放在第 15 节第 6 步（约好时间、云控制台开着）。留底目录 `$b` 留着，直到重启验证通过。

### 5.3 中转的 SSH 加固（人工步骤）

在**中转**上照手册第 6 节做，一次只改一项、每项都从新连接验证。

### 5.4 网易接口经中转（可选）

平台机器直连网易开发者平台的接口主机往返慢、常有超时（例如平台机器在境外），而中转到同一台主机只要几毫秒时用。
平台里把「连网易的出口」改成经中转后，平台连下面三台主机的 443 时，把 TCP 连接拨到中转的隧道地址 `10.8.0.1:8443`；
中转读 TLS 握手里的主机名（SNI），在名单里就把这条连接原样转到那台主机的 443，不在就断开：

- `mc-launcher.webapp.163.com`（开发者平台接口）、`dl.reg.163.com`（登录）、`mcdev.webapp.163.com`（登录跳转的产品主机）。
  名单在两处，要一起改：平台的 `internal/netease/egress.go`（`relayHosts`）、中转的 `deploy/relay/nginx.conf`（`map` 那一块）；
  CI 的 `deploy/test/relay-test.sh` 核对两边一致。不放行通配。

要点：

- **不解密**：TLS 在平台和网易之间，平台照常校验网易的证书，中转看不到 Cookie 和内容。
  中转只记时间、状态、主机名、字节数、耗时（`/var/log/nginx/netease.log`，状态 200 正常、500 名单外、502 连不上网易）。
- **网易的文件服务器不走这条路**（`fp.ps.netease.com`、`pfp.ps.netease.com`、`x19.fp.ps.netease.com`：传资源包、图片）：
  文件大，中转的出带宽还要给网页用；它们一直直连。
- **公网连不到**：只在隧道地址上监听，防火墙只放行平台机器从 wg0 来的连接（5.2 的模板）。云安全组**不要**开这个端口。
- **回程限速**：网易 → 中转 → 平台机器走中转的出带宽。每条连接每秒最多 190 KB（约 1.5 Mbps，`proxy_download_rate`），
  是每条连接的上限、不是加起来的；平台同时开几条时会超过。拉取时网页明显变慢就调小，网易的大回复太慢就调大：改
  `deploy/relay/nginx.conf` 后出新包、重跑 5.1（直接改 `/etc/nginx/nginx.conf` 的，下次运行安装脚本时会被覆盖）。上行不限。
- 中转查网易主机的 DNS 用它自己的（安装时取 `/etc/resolv.conf`，阿里云上是 `100.100.2.136`、`100.100.2.138`；
  `--resolver` 可以指定）。

**装**（按顺序；每一步做完平台照旧直连，最后一步才切过去）：

1. **中转**：用这一版的包重跑 5.1 的同一条命令（原来加过的选项照旧加）。看到
   `网易接口：隧道 10.8.0.1:8443，按 SNI 转到网易主机的 443（DNS …）` 就是装上了。
   在装过以前版本的中转上它只多做这些：写 `/etc/systemd/system/nginx.service.d/20-arris-wg.conf`（开机时 nginx 排在隧道之后：
   nginx 要绑定隧道地址）→ 换 `/etc/nginx/nginx.conf`（先过 `nginx -t`）→ 重载 nginx（网页的连接不断）→ 核对 80、HTTPS 端口、
   `10.8.0.1:8443` 都由 nginx 在听，不对就放回原来的配置再重载。隧道、BBR、IP 转发这些没变的不动，SSH 的设置不碰。
2. **中转的防火墙**：照 5.2 用这一版的模板重做一遍（多了 `arris_vm_tunnel`、`arris_netease_port` 两行 `define` 和一条规则）。
   原来那份的 `define` 照抄过来：`sudo grep '^define' /etc/nftables.d/arris.nft`。
3. **平台机器**：加中转地址、重启平台（正在用的人断开几秒）：

   ```bash
   sudo cp -a /etc/arris/arris.env /root/arris.env.before-relay
   sudoedit /etc/arris/arris.env          # 加一行：ARRIS_NETEASE_RELAY=10.8.0.1:8443
   sudo arris-cli version; echo "退出码 $?"
   sudo systemctl restart arris
   ```

   `退出码 0` 才重启：不是 0 就是写法不对，照提示改（同一个名字只能有一行）。不配这一行，平台里就没有「经中转」可选。
   这一行升级时原样保留。
4. **验证**（平台机器）：

   ```bash
   echo | openssl s_client -connect 10.8.0.1:8443 -servername mc-launcher.webapp.163.com 2>/dev/null | openssl x509 -noout -subject -issuer
   echo | timeout 10 openssl s_client -connect 10.8.0.1:8443 -servername example.com; echo "退出码 $?"
   ```

   第一条打印网易的证书（`subject` 里是 163.com 的名字）；第二条被断开：没有证书、`退出码 1`。
   你的电脑：`curl -sk --max-time 5 https://203.0.113.10:8443/; echo "退出码 $?"` 是 `7` 或 `28`（连不上）。
   中转：`sudo tail -n 5 /var/log/nginx/netease.log` 里有这两次，状态分别是 200、500。
5. **切过去**：管理员在「系统 → 拉取计划」的「网易连接」里先测一次（直连、经中转各发一个不带凭据的请求，比耗时；`POST /api/netease/connection/test`），
   再把出口改成「经中转」（要身份确认、记审计；`PUT /api/netease/connection`）。立即生效。之后拉取一次，看各账号的登录状态。

**回退**：平台里把出口改回直连，立即生效。中转上这一段、防火墙那条留着无害（没有连接进来）。要彻底去掉：删掉 `arris.env` 的那一行、
重启平台（之后平台里不能再选经中转）。

**已知的风险**：

- 网易看到的来访地址从平台机器的宽带变成中转所在的云机房：登录状态可能失效，重新登录可能多出安全验证。挑不急着拉取的时候切，
  切完看各账号的登录状态（平台在切换后 10 分钟内的登录失效会带标记）。
- 经中转时中转或隧道断了，网易的请求直接失败，**不会自动改回直连**（平台有意这样：出口来回跳比失败更糟）。拉取大面积失败时
  先看隧道和中转的 nginx（第 14 节）。
- 中转的 root 看得到平台何时连了哪台网易主机、传了多少字节，能断开这些连接（1.1）。

## 6. 平台机器：接通隧道

**平台机器**：

```bash
sudo bash 包/deploy/vm/setup-wireguard.sh 203.0.113.10 中转公钥
```

它先核对一次 4.3 设好的 BBR（文件没变就不动）。成功时看到 `隧道已握手。`、`能 ping 通中转 10.8.0.1。`、
`TCP 拥塞控制：bbr（默认队列 fq）。`，最后给出一条测 MTU 的命令，照着敲：

```bash
ping -c 3 -M do -s 1352 10.8.0.1        # 3 个都回来、没有 "message too long"
```

丢包或者报 `message too long`：两边都把 MTU 调小 20 再运行（中转 `install-relay.sh … --mtu 1360`，这里 `… --mtu 1360`）。
中转的 WireGuard 端口不是 51820 时，这里加 `--port 端口`。

| 看到 | 下一步 |
|---|---|
| `还没有握手成功。逐项检查：……`（退出码 1） | 按列出的四项查；中转上 `sudo wg show` 看 `latest handshake`。新配置这时在用：要回到上一份，照最后一行的命令做 |
| `握手成功但 ping 不通中转的隧道地址` | 两边的 `--relay-addr`、`--vm-addr` 要一致 |
| `wg0 上的对端是……不是……` | 中转公钥抄错了 |
| `隧道没能按新配置启动：已放回原来的配置` | 看 `sudo journalctl -u wg-quick@wg0 -n 30 --no-pager` |
| `TCP 拥塞控制：BBR 没有生效，见上面的「注意」。` | 隧道已经通了；BBR 按 4.3 查 |

## 7. 平台机器：防火墙

【注意】在**本地控制台**里做，不要通过 SSH。原则和 5.2 一样：留底 → 只在运行中加载 → 新开 SSH 验证 → 才写进开机配置。

1. 留底、准备撤销用的文件：照手册第 5 节第 1 步原样做（`b=$(sudo mktemp -d /root/nft-before.XXXXXX)` 起，到 `grep -n include /etc/nftables.conf`）。
2. 查 SSH 实际在哪些端口上监听、局域网的网段：

   ```bash
   sudo ss -Hltnp | grep -E '"(sshd|systemd)"'
   systemctl show -p Listen --value ssh.socket
   ip -4 addr show
   ```

   平台机器的地址是 `192.168.1.50/24`，网段就是 `192.168.1.0/24`。
3. 生成规则，改开头四行 `define`（局域网网段、SSH 端口、中转的隧道地址、HTTPS 端口），检查，只在运行中加载：

   ```bash
   sudo install -m 600 包/deploy/vm/nftables.conf "$b/candidate.nft"
   sudoedit "$b/candidate.nft"
   sudo nft -c -f "$b/candidate.nft"; echo "退出码 $?"
   sudo nft -f "$b/candidate.nft"; echo "退出码 $?"
   ```

4. 从局域网里另一台电脑**新开**一个 SSH 连接登录平台机器，`sudo true; echo "退出码 $?"`。登不上：在本地控制台
   `sudo nft -f "$b/revert.nft"`（撤销），回第 2 步。
5. 写进开机配置：照手册第 5 节第 5 步做（文件名同样是 `/etc/nftables.d/arris.nft`），失败时同样全部放回。

效果：局域网上只开 SSH（只给这个网段、这几个端口），80 和 HTTPS 只接受中转经隧道连进来的连接，往外的连接不限制。
第 8 节的安装脚本在这张表不存在、input 链不是默认拒绝、没有只给 wg0 的 HTTPS 放行或者 nftables 没设成开机加载时拒绝安装；
局域网实际连不连得到隧道地址，按第 15 节第 8 步实测。

## 8. 平台机器：安装平台，签证书

前提：第 15 节第 4 步核对过这个包里的程序（安装脚本依赖它的 `db-check`、`init`）。

### 8.0 先放服务器密钥

照手册 8.0，在平台机器上做。

### 8.1 先用测试证书

【注意】Let's Encrypt 正式环境对同一组标识（这里就是这一个 IP）七天最多签 5 张新证书（符合条件的续期不计入）。
第一次安装、调试一律加 `ACME_STAGING=1`。

**平台机器**：

```bash
sudo ACME_STAGING=1 bash 包/deploy/install.sh relay 203.0.113.10 10.8.0.2
echo "退出码 $?"
```

HTTPS 端口不是 443 时最后加上端口：`… relay 203.0.113.10 10.8.0.2 8443`。

它依次：检查（包、Caddy、隧道、平台机器的防火墙、端口、生成的 Caddyfile）→ 判断这台机器装没装过 → 把程序装到
`/opt/arris/releases/版本/` → 用新程序检查数据库 → 写文件 → 第一次安装时在数据目录里的临时目录建库、检查好再放上去 →
启动平台并检查 → 配置、重启 Caddy，核对 80 端口的跳转 → 启用每日备份和健康检查 → 从这台机器经中转访问公网地址验收。成功时最后是：

```text
==> 公网验收：https://203.0.113.10/api/health（从这台机器经中转访问）
==> 20261208-0123456789ab 在运行，经公网访问 https://203.0.113.10 正常（HTTP 200）；证书是测试环境签的，没有校验。
    还不能发给成员：去掉 ACME_STAGING 重新运行安装那条命令（relay，deploy/RELAY.md 8.2）。
退出码 4
```

浏览器打开 `https://203.0.113.10/`：提示证书不受信任，证书详情的签发者带 `STAGING`。

### 8.2 换正式证书

```bash
sudo bash 包/deploy/install.sh relay 203.0.113.10 10.8.0.2
echo "退出码 $?"
```

成功时：

```text
==> 已部署 20261208-0123456789ab：https://203.0.113.10（公网 HTTPS：HTTP 200，正式证书，证书链和 IP 校验通过）
退出码 0
```

然后在**你的电脑**（另一个网络）上核对，不加 `-k`：

```bash
curl -sS https://203.0.113.10/api/health
echo | openssl s_client -connect 203.0.113.10:443 2>/dev/null | openssl x509 -noout -issuer -serial -enddate -ext subjectAltName
```

要看到 `{"ok":true}`；签发者是 Let's Encrypt、不带 `STAGING`；`IP Address:203.0.113.10`。序列号和到期时间记下来（第 15 节第 12 步对照）。

### 8.3 退出码和失败时看到什么

照手册 8.3。中转接法另有这几条（退出码 1）：

| 看到 | 下一步 |
|---|---|
| `没找到 WireGuard 接口 wg0` / `wg0 上的地址是……不是……` / `wg-quick@wg0 没有设成开机启动` | 第 6 节；核对命令里的本机隧道地址 |
| `没找到这台机器的防火墙` / `不是默认拒绝` / `没有只给 wg0 放行` / `nftables 没有设成开机加载` | 第 7 节 |
| `缺少命令 wg` | `sudo apt install wireguard-tools` |

`隧道最近 3 分钟没有握手` 只是提醒：证书要等隧道通了才签得下来，公网验收会不通过。

### 8.4 跳过了 8.0 时：把脚本生成的密钥存出来

照手册 8.4。

## 9. 第一个管理员

照手册第 9 节。浏览器打开 `https://203.0.113.10/`。

## 10. 告警和备份

照手册第 10 节，不同的地方：

- **飞书告警**（10.1）：检查项里没有"公网访问"，换成"隧道"（最近一次握手多久以前，超过 `alert.env` 的 `HANDSHAKE_MAX_SECONDS`、默认 180 秒算断）和
  "整条链路"（从平台机器经所在网络的宽带、中转、隧道再回来）。
- **外部拨测**（10.2）：平台机器那边整个断网、停电、中转宕机、平台机器自己停了、健康检查自己停了时，平台机器报不出来。
  拨测 `https://203.0.113.10/api/health`；拨测服务的证书提醒只能按"天"设时，对 160 小时的证书没用，证书交给 10.1 的检查。
- **异地备份**（10.4）：不要传到中转上。和平台机器在同一个地方的盘不算异地。
- **整机备份**：平台机器是虚拟机的，可以在虚拟化平台里每晚备份整台；它里面有什么、谁能读，见 1.2 和手册 1.2。

## 11. 升级

照手册第 11 节：`upgrade` 按 `install.conf` 里记着的接法（`relay`）和参数走。老版本装的、`install.conf` 里还没有 `MODE` 这一项的，一律当 `relay`。

新版本的 `deploy/relay/` 有改动时，在中转上用新包重跑 5.1 的同一条命令（重复运行没有副作用）。

## 12. 从备份恢复

12.1、12.3 照手册。

### 12.2 换一台平台机器恢复（原来那台坏了）

1. 新的平台机器按第 3–7 节准备。它的 WireGuard 密钥是新的：中转上用新的平台机器公钥重新运行 `install-relay.sh`（5.1），
   这台再运行 `setup-wireguard.sh`（第 6 节）。【注意】不要把旧平台机器的整机备份恢复到一台联网的机器上：
   两台用同一个 WireGuard 身份连中转会互相顶掉。
2. 按手册 8.0 放回原来的服务器密钥（离线保存、和这份备份配对的那一把）。
3. 第 8 节安装（会建一个空库）。
4. 备份放进 root 私有目录（手册 12.1"异地的备份"），按手册 12.1 运行 `restore-db`。
5. `sudo arris-cli user list`，用浏览器登录核对。

## 13. 日常要看什么

照手册第 13 节，另外：

- 证书核对的命令连中转的 IP：`echo | openssl s_client -connect 203.0.113.10:443 2>/dev/null | openssl x509 -noout -issuer -serial -enddate`。
  证书大约每 4.4 天换一次：序列号变了、`notAfter` 总在 2 天以后。
- **每月**：中转也 `sudo apt update && apt list --upgradable`；中转、平台机器上 `ls /run/reboot-required` 存在就找时间重启
  （中转重启时网站断一两分钟）。
- 在 crt.sh 上搜中转 IP：只应该有自己申请的证书。

## 14. 出了问题怎么查

**网站打不开**：从外往里一段一段看。

| 查哪 | 在哪台上 | 命令 | 正常的样子 |
|---|---|---|---|
| 云安全组 | 云控制台 | 入站规则 | TCP 80、HTTPS 端口、WireGuard 的 UDP 端口对所有来源放行 |
| 中转的 nginx | 中转 | `sudo systemctl status nginx`；`sudo tail -n 20 /var/log/nginx/stream.log` | active；日志末尾的状态是 200。502 表示连不上平台机器（隧道断了或 Caddy 没起） |
| 中转的防火墙 | 中转 | `sudo nft list table inet arris` | 放行 80、HTTPS 端口、WireGuard 端口 |
| 隧道 | 中转、平台机器 | `sudo wg show`；平台机器上 `ping -c 3 10.8.0.1` | latest handshake 在 2 分钟以内；ping 得通 |
| 平台机器的防火墙 | 平台机器 | `sudo nft list table inet arris` | 有这张表，wg0 那条规则里是中转的隧道地址和 HTTPS 端口 |
| Caddy、平台、维护门禁、公网验收 | 平台机器 | 同手册第 14 节那张表 | 同手册 |

**收到证书告警**：照手册第 14 节，第 3 步沿进来的路查：云安全组的 TCP 80 和 HTTPS 端口 → 中转防火墙 → 中转 nginx
（`stream.log` 里有没有 Let's Encrypt 的连接）→ 隧道 → 平台机器的防火墙 → Caddy。剩下不到 12 小时还没修好：告诉负责人，
并经平台以外的渠道通知成员。

**常见情况**（另见手册第 14 节）

- **宽带重拨、停电恢复后打不开**：隧道一般一分钟内自己恢复；平台机器上 `sudo systemctl restart wg-quick@wg0` 可以手动重连。
- **拉取大面积失败，原因是"经中转连接网易失败"**（出口是经中转时，5.4）：平台机器上
  `echo | openssl s_client -connect 10.8.0.1:8443 -servername mc-launcher.webapp.163.com 2>/dev/null | openssl x509 -noout -subject`
  拿不到证书时依次看：隧道（`sudo wg show`）→ 中转 `sudo systemctl status nginx`、`sudo ss -Hltn | grep 8443`（应是 `10.8.0.1:8443`）→
  中转防火墙有没有放行平台机器连 8443（`sudo nft list chain inet arris input`）→ 中转的 `/var/log/nginx/netease.log`、`error.log`
  （`could not be resolved` 是中转查不到 DNS，`connect() failed` 是中转连不上网易）。急着用就先在平台里切回直连。

## 15. 上线前的验证清单

按顺序做。第 1–3 步在定中转之前做。第 4、9–11、14、15 步的命令和手册第 15 节对应的那几步一样（下表括号里是手册的步号）。

| # | 做什么 | 看到什么算通过 |
|---|---|---|
| 1 | **实测机房能不能给纯 IP 签证书**：用可以丢弃的按量实例、它真实的公网 IPv4，安全组开 TCP 80/443，按手册 4.2 装官方源的 Caddy，把 `/etc/caddy/Caddyfile` 换成下面的测试配置，`sudo systemctl restart caddy`，看 `sudo journalctl -u caddy -f` | 日志里有 `certificate obtained successfully`；从外网（你的电脑）`echo \| openssl s_client -connect 候选IP:443 2>/dev/null \| openssl x509 -noout -issuer -serial -ext subjectAltName` 看到 STAGING 签发者和 `IP Address:候选IP`。先不要删这台的 Caddy，第 2 步还要用 |
| 2 | **实测运营商**：分别用电信、联通、移动的家庭宽带和手机流量打开 `https://候选IP/` | 都能打开（提示证书不受信任是对的），页面显示 `ok`。1、2 都做完再 `sudo apt purge -y caddy`，或者直接释放这台实例 |
| 3 | **定中转**：按 1、2 的结果定下来，优先用全新的实例 | 中转是全新的 Debian 13 |
| 4 | **平台命令的前提**（手册第 1 步） | 同手册 |
| 5 | **搭隧道**（5.1、第 6 节）；手动重拨一次平台机器所在网络的宽带；测 MTU | `sudo wg show` 有握手；重拨后 1 分钟内握手恢复；`ping -M do -s 1352 10.8.0.1` 不丢包 |
| 6 | **中转防火墙和 SSH**（5.2、5.3）；然后约好时间、开着云控制台，重启中转（`sudo systemctl reboot`） | 每一步都从新连接验证过；重启后从你的电脑经公网新开 SSH 能登进去并 `sudo`，`sudo nft list table inet arris` 和 `$b/candidate.nft` 一致（模板里的协议号 `1, 58` 会显示成 `icmp, ipv6-icmp`），`sudo sshd -T` 的那几项和改完时一样；`systemctl is-active wg-quick@wg0 nginx` 两行都是 `active`，`sudo ss -Hltn \| grep -c 10.8.0.1:8443` 是 `1`（nginx 排在隧道之后起来了）；之后才删 5.2 的留底目录 |
| 7 | **平台机器的防火墙**（第 7 节） | 新开 SSH 能登平台机器并 `sudo` |
| 8 | **测试证书**（8.1）。平台机器上：`sudo caddy adapt --config /etc/caddy/Caddyfile --pretty`。**中转**上（经隧道）：正例、负例用同一个目标，只差 PROXY 头：`curl -sk --max-time 5 --haproxy-protocol --connect-to 203.0.113.10:443:10.8.0.2:443 https://203.0.113.10/api/health; echo "退出码 $?"` 和去掉 `--haproxy-protocol` 的同一条。然后从局域网实测（命令见表格下面） | 退出码 4；adapt 的输出里 `10.8.0.2:443`、`10.8.0.2:80` 两个服务器的 `listener_wrappers` 第一个都是 `proxy_protocol`、`fallback_policy` 是 `REQUIRE`；带头的回答 `{"ok":true}`，不带头的被断开（curl 退出码 35、52 或 56）；局域网那条 curl 超时（退出码 28），平台机器上 `policy-drop` 的计数跟着涨 |
| 9 | **正式证书**（8.2）；各种浏览器（手册第 4 步） | 同手册 |
| 10 | **真实 IP**（手册第 5 步；网址换成 `https://203.0.113.10`） | 同手册 |
| 11 | **加固回归**（手册第 6 步） | 同手册 |
| 12 | **自然续期**：从第一次正式签发起连续观察，直到 Caddy 自己续期一次（约 4.4 天后）；在 crt.sh 上搜中转 IP | 第 13 节那条 openssl 命令看到和 8.2 记下的不同的序列号和新的 `notAfter`；续期记录（手册第 15 节表格下面的命令）里有成功的那次，记下时间；crt.sh 只有自己的证书 |
| 13 | **告警演练**（先约好时间：断隧道期间所有人都打不开）：平台机器上 `sudo systemctl stop wg-quick@wg0`，等到群里收到"隧道""整条链路"的【故障】（两次检查之后，最多约 15 分钟），再 `sudo systemctl start wg-quick@wg0`，等到【恢复】；然后把 `/etc/arris/alert.env` 的 `CERT_MIN_HOURS` 临时改成 `200`，等到证书的【故障】，改回原来的值，等到【恢复】 | 每一项各一条【故障】、一条【恢复】，外部拨测也各报一次；`sudo journalctl -u arris-health` 里看得到连续两次失败后才发 |
| 14 | **升级和恢复演练**（手册第 9 步）：中途断电用的是关掉平台机器的电源（虚拟机在虚拟化平台里强制关机） | 同手册 |
| 15 | **恢复演练**（手册第 10 步） | 同手册 |
| 16 | **断电**：先在约好的时间对平台机器（是虚拟机的，连同宿主机）做一次受控重启；拔电源只在可丢弃的数据或者单独的设备上先试；对生产机器拔电、测 UPS，要在第 15 步通过之后、提前通知的停机时间里做 | 机器自动开机、虚拟机自启、隧道恢复、网站能打开、两只定时任务都在跑；记下总用时 |
| 17 | **BBR**（中转在第 6 步、平台机器在第 16 步重启过，这一步同时确认开机后还在）：两台上各 `sudo sysctl net.ipv4.tcp_congestion_control net.core.default_qdisc`；浏览器开着网站时，中转上 `sudo ss -tin dst 10.8.0.2`、平台机器上 `sudo ss -tin dst 10.8.0.1` | 两台都是 `net.ipv4.tcp_congestion_control = bbr`、`net.core.default_qdisc = fq`；`ss` 列出的每条连接，下面那行里都有 `bbr`，没有 `cubic` |
| 18 | **网易接口经中转**（要用时，5.4；先约好时间，切换可能让网易的登录状态失效）：照 5.4 装好、做第 4 步的验证；在平台里测一次连接，再切到经中转、拉取一次；最后切回直连再拉取一次 | openssl 拿到网易的证书；名单外的主机名被断开；你的电脑连 `203.0.113.10:8443` 是 `7` 或 `28`；连接测试两条路都通、经中转的耗时明显短；两次拉取都成功，各账号的登录状态正常；`netease.log` 里经中转那次的连接状态是 200，切回直连后不再有新的 |

第 1 步的测试配置（`203.0.113.10` 换成候选中转的 IP）：

```caddyfile
{
	default_sni 203.0.113.10
}

https://203.0.113.10 {
	tls {
		issuer acme {
			profile shortlived
			dir https://acme-staging-v02.api.letsencrypt.org/directory
		}
	}
	respond "ok"
}
```

第 8 步从局域网实测（Caddy 已经在跑；局域网里另一台 Linux 上）：

```bash
ip route get 10.8.0.2                                  # 先看：已经有到 10.8.0.2 的路由的，不要加、也不要删，直接测
sudo ip route add 10.8.0.2/32 via 192.168.1.50 && echo "已添加"
curl -k --max-time 5 https://10.8.0.2/; echo "退出码 $?"
sudo ip route del 10.8.0.2/32 via 192.168.1.50         # 只在上面打印了"已添加"时运行
```

测之前、之后各在平台机器上看一次被默认拒绝的包数（模板的 input 链最后一条是 `counter comment "policy-drop"`）：

```bash
sudo nft list chain inet arris input | grep policy-drop
```

后一次的 `packets` 比前一次多，说明局域网的包到了平台机器、被这张表挡住；没变而 curl 也超时，说明包根本没到平台机器（路由不对），这次不算数。

## 16. 文件都在哪

**平台机器**：同手册第 16 节，另外：

| 路径 | 内容 |
|---|---|
| `/etc/wireguard/wg0.conf`、`wg0.key` | 隧道配置和私钥（600）；`.wg0.conf.prev` 上一份配置（也含私钥）；`.wg0.loaded` 上一次启动成功时的配置摘要 |
| `/etc/sysctl.d/99-zz-arris-bbr.conf` | TCP 拥塞控制 BBR（`setup-wireguard.sh` 写，4.3） |
| `/etc/arris/arris.env` 里的 `ARRIS_NETEASE_RELAY` | 网易接口经中转的地址（5.4） |
| systemd 单元 | 另有 `wg-quick@wg0.service` |

**中转**

| 路径 | 内容 |
|---|---|
| `/root/arris-pkg.*/` | 每次解开的发布包（root 私有） |
| `/etc/nginx/nginx.conf` | 只有 stream 段（安装脚本生成，重新运行会覆盖；最初的留底在 `nginx.conf.orig-arris`）。网易接口的放行名单在里面的 `map`（5.4） |
| `/etc/systemd/system/nginx.service.d/20-arris-wg.conf` | nginx 开机时排在隧道之后、起不来时每 5 秒重试（`install-relay.sh` 写） |
| `/etc/wireguard/wg0.conf`、`wg0.key` | 隧道配置和中转的私钥（600） |
| `/etc/nftables.d/arris.nft` | 防火墙（5.2 验证后放上，`/etc/nftables.conf` 里 include 它）；`/root/nft-before.*/` 是改之前的留底 |
| `/etc/ssh/sshd_config.d/00-arris-hardening.conf` | SSH 加固（5.3，人工维护） |
| `/etc/sysctl.d/99-zz-arris-relay.conf` | 停用 IP 转发 |
| `/etc/sysctl.d/99-zz-arris-bbr.conf` | TCP 拥塞控制 BBR（`install-relay.sh` 写，5.1） |
| `/var/lib/arris-relay/` | 安装脚本的工作目录：上一份配置（`prev/`）、各服务上一次启动成功时的配置摘要（`loaded-*`） |
| `/var/log/nginx/stream.log` | 连接日志（有来访 IP） |
| `/var/log/nginx/netease.log` | 网易接口经中转的连接日志（时间、状态、主机名、网易的地址、字节数、耗时；没有内容）。和 `stream.log` 一样按 `/etc/logrotate.d/nginx` 轮转 |
