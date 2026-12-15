# 部署手册

把平台装到一台有公网 IP 的 Linux 服务器上（云服务器之类），平台和 Caddy 都装在这一台上。访问者直接连这台服务器，
HTTPS 由这台的 Caddy 解开，证书签给你的域名，或者直接签给这台服务器的公网 IP。这是直连接法（`install.sh direct`）。

平台所在的机器没有公网 IP、要经一台有公网 IP 的中转服务器转发的，用中转接法，见 [RELAY.md](RELAY.md)。那份只写和这里不同的步骤，其余照这份手册做。

`deploy/vm/` 里是装在平台所在机器上的文件（备份、健康检查、自动更新的脚本和 systemd 单元），两种接法都用。目录名是早先的叫法，
已经装好的单元引用着这些路径，所以不改名。

**约定**

- 地址都是示例，照着敲时换成自己的：
  - `203.0.113.10`：服务器的公网 IP；
  - `arris.example.com`：域名。证书签给 IP 的，下文的 `arris.example.com` 一律换成 IP；
  - `arris-版本`：发布包的名字，例如 `arris-v1.0.0-20261208-0123456789ab`；
  - `包`：第 3 节解开的目录，例如 `/root/arris-pkg.Ab3dEf/arris-v1.0.0-20261208-0123456789ab`；
  - `用户名`：你在服务器上的登录账号（不是 root、能 `sudo`）。
- 端口：命令里的 `22`（SSH）、`443`（HTTPS）是默认值。用了别的端口时，命令里这几个数字、云安全组、防火墙、
  浏览器和拨测的网址（`https://arris.example.com:8443/`）、证书核对命令里的 `:443` 都要一起换。80 端口换不了：证书的 HTTP 验证和跳转都用它。
- 每段命令前写了在哪台机器上运行：**你的电脑**（Windows 的 Git Bash，或者 macOS、Linux 的终端）、**服务器**、
  **云控制台**（云服务商网页上的远程连接，VNC 或串口）。
- 命令后面的 `echo "退出码 $?"` 和它前面那条命令一起运行，看到的数字决定下一步。用 `&&` 连起来的，前一条成功才运行后一条。
- 密钥、密码只在**私人终端**里输入、查看：没有录屏、没有共享屏幕、终端不记日志；能用隐藏输入（`read -rs`）的不显示在屏幕上。
- 标着【注意】的先读完再敲。

## 目录

1. [整体是怎么接的](#1-整体是怎么接的)
2. [需要准备什么](#2-需要准备什么)
3. [取得发布包、传包、核对、解开](#3-取得发布包传包核对解开)
4. [准备系统](#4-准备系统)
5. [防火墙](#5-防火墙人工步骤)
6. [SSH 加固](#6-ssh-加固人工步骤)
7. [域名和证书](#7-域名和证书)
8. [安装平台，签证书](#8-安装平台签证书)
9. [第一个管理员，首次设置](#9-第一个管理员首次设置)
10. [告警和备份](#10-告警和备份)
11. [升级和回到旧版本](#11-升级和回到旧版本)（[11.4 自动更新](#114-自动更新)、[11.5 命令行工具](#115-命令行工具arrisctl)）
12. [从备份恢复，恢复演练](#12-从备份恢复恢复演练)
13. [日常要看什么](#13-日常要看什么)
14. [出了问题怎么查](#14-出了问题怎么查)
15. [上线前的验证清单](#15-上线前的验证清单)
16. [文件都在哪](#16-文件都在哪)

---

## 1. 整体是怎么接的

```text
成员的浏览器（电脑 / 手机）
   │  https://arris.example.com/（或 https://203.0.113.10/）
   ▼
服务器（公网 IP；Debian 12、Debian 13 或 Ubuntu 24.04）
   防火墙：进来的只放行 SSH、TCP 80、HTTPS 端口
   Caddy：听本机的 80 和 HTTPS 端口；Let's Encrypt 签的证书（域名 90 天，IP 160 小时），Caddy 自动续期；在这里解开 HTTPS
   │  http://127.0.0.1:8000，X-Forwarded-For = 连接的来源 IP（Caddy 自己写，访问者带来的一律不认）
   ▼
   平台（arris）：只监听 127.0.0.1:8000，只信本机传来的来访 IP
   │
   └─ 往外的连接（网易开发者平台、飞书、QQ 机器人、模型服务、apt、GitHub）：直接从这台服务器出去
```

- 每次续期 Let's Encrypt 都要从公网连进来验证：80 和 HTTPS 端口必须一直对全世界开放。
- 服务器密钥（`ARRIS_SECRET_KEY`，在 `/etc/arris/arris.env`）加密了双因素身份认证的密钥、网易账号的密码和会话、
  通知渠道的地址和密钥、QQ 机器人的 AppSecret、模糊指令识别的 API 密钥。它和数据库备份分开保管（1.2）。

### 1.1 信任边界

| 谁 | 能做什么 | 怎么防、怎么发现 |
|---|---|---|
| 云服务商账号（控制台能重装系统、远程执行命令、做快照）、服务器的 root | 一切：读服务器密钥和数据库、改平台、用这台机器冒充站点 | 云账号启用 MFA、只给负责人；服务器上不放别的服务 |
| 服务器上的任何进程、能登录服务器的账号 | 能直连 `127.0.0.1:8000`（平台信任本机的 X-Forwarded-For），伪造任意来访 IP（审计、登录限速都以它为准）；root 能读服务器密钥和数据库 | 服务器上不给别人开账号、不装别的服务 |
| 能改域名解析的人（用域名时） | 把域名指到别处，给这个域名另签一张有效证书，用它冒充站点 | DNS 服务商的账号启用 MFA；第 13 节在 crt.sh 上查有没有不是自己申请的证书 |
| 能往 GitHub 仓库的 `main` 推提交、推标签的人（启用了自动更新时） | 推一个 `v` 加数字开头的标签，检查通过后服务器就会装上那个提交的程序（11.4） | GitHub 账号启用双因素身份认证、不给别人写权限；出包流水线只发 `main` 上的提交，自动更新只往前装、可以随时暂停（11.4） |

### 1.2 备份和镜像里有什么

| 东西 | 在哪 | 里面有 | 拿到的人能做什么 |
|---|---|---|---|
| 每日备份、升级前备份 | 服务器 `/var/lib/arris/backups/*.db`（root 和服务用户 arris 能读） | 账目、成员、审计、推广素材的宣传图（缩过的源图和成图）和历史文案、推广位每周自动申请的授权、平台账号的密码哈希，以及用服务器密钥加密的凭据（双因素身份认证密钥、网易的密码和会话、通知渠道的地址和密钥）。数据库文件本身没有加密 | 能查看账目、人员和未发布的推广素材，另有服务器密钥时能解开全部凭据 |
| 异地备份 | 钩子传去的地方（10.4） | 上一行的内容，钩子加密过 | 没有离线私钥解不开 |
| 云服务器的快照、整机备份 | 云服务商的快照存储 | 上面全部，再加 `/etc/arris/arris.env`（服务器密钥）、Caddy 的证书私钥和 ACME 账户（`/var/lib/caddy`）、告警 Webhook、钩子的上传凭据、导入时暂存的旧库、`/etc/arris/update.env` 里读仓库的令牌（11.4） | 一切：解开全部凭据、冒充这个站点、读仓库的全部代码 |
| 离线保管的服务器密钥 | 密码管理器、纸 | 服务器密钥 | 加上任意一份数据库备份就能解开全部凭据 |

- 快照按"整套秘密"对待：只给负责人，恢复的权限单独给；不能因为 SQL 备份和密钥分开放了，就把快照当成同一级别的东西。
  同一个云账号下的快照不算异地：云账号出事时它们一起没了。
- 服务器密钥和数据库要成对：换过密钥以后，换之前的备份要用换之前的密钥恢复。两把都留着，标明各自对应的日期。

## 2. 需要准备什么

**服务器**

- 有**固定**公网 IPv4 的 Linux 服务器（云服务器、独立服务器都行；不用会回收 IP 的抢占式实例）。证书签给 IP 的，IP 一变网址就变。
- Debian 12、Debian 13 或 Ubuntu 24.04，x86-64，systemd。别的系统安装脚本一开始就拒绝。
- 1–2 GB 内存（平台本身最多用 512 MB）、20 GB 以上磁盘。
- 一个**不是 root、能 sudo** 的登录账号（最小安装没有 sudo 时：`su -` 后 `apt install sudo && usermod -aG sudo 用户名`，重新登录）。
- 云账号启用 MFA。
- 云服务商的安全组入站放行：**TCP 80、TCP 443**（HTTPS 端口）；**SSH（TCP 22）** 只放行你的 IP。
- **云控制台**的远程连接（VNC 或串口）能用那个账号登进系统并 `sudo`：动手之前先实际登一次。第 5、6 节万一把 SSH 挡住，要从这里进去。
- 你的电脑上配好 SSH 公钥登录（第 6 节要用）：

  ```bash
  ssh-keygen -t ed25519                      # 已经有 ~/.ssh/id_ed25519 就跳过
  ssh-copy-id -p 22 用户名@203.0.113.10
  ssh -p 22 -o ControlMaster=no -o ControlPath=none -o PreferredAuthentications=publickey 用户名@203.0.113.10 true; echo "退出码 $?"
  ```

  不问密码、`退出码 0` 就是配好了。

**域名（可选）**：不用域名也行，证书直接签给服务器的公网 IP。用域名、要备案的，见第 7 节，提前办。

**你的电脑**：浏览器（下载发布包）、`ssh`、`scp`（Windows 10/11 自带，Git Bash 里也有）。自己出包的另要 Go 和 Node（3.2）。

**其它**：一个飞书群和群机器人（10.1）；密码管理器（服务器密钥、管理员密码都从这里生成、存在这里），再加一份纸质的服务器密钥。

## 3. 取得发布包、传包、核对、解开

### 3.1 从发布页下载

公开仓库 `lovelyXiaoQi/addon-revenue-manager`（或者你们自己 fork 的仓库）的 Releases 页面上，每个正式发布有 6 个文件。服务器只用这两个：

- `arris-版本-linux-amd64.tar.gz`（平台的程序、部署文件、成员用的命令行工具 `arrisctl`）；
- `arris-版本-linux-amd64.tar.gz.sha256`。

另外四个是在自己电脑上运行用的（Windows 的 zip、macOS 的 tar.gz，各带 `.sha256`），见仓库根目录的 README。
发布说明里有一行 `SHA-256 …`（64 个十六进制字符），下面在服务器上逐字对照。

自己 fork 成私有仓库的：浏览器登录 GitHub 后下载，或者用 GitHub CLI：

```bash
gh release download v1.0.0 -R 所有者/仓库名 -p 'arris-*-linux-amd64.tar.gz*'
```

### 3.2 自己出包

要：git、GNU tar、gzip、sha256sum（Linux 和 Git Bash 都自带），Go（`go.mod` 写的版本，现在是 1.27.4），Node 24（带 npm）。
Linux 上 Go 在 `PATH` 里就行；Windows 的 Git Bash 里要把 Go 放在仓库的 `.tools/go` 下（`scripts/env.sh` 从那里找）。

**你的电脑**（仓库根目录）：

```bash
git status                    # 应该没有没提交的改动
bash scripts/release.sh
```

成功时最后是：

```text
==> 发布包已生成
    release/arris-20261208-0123456789ab/arris-20261208-0123456789ab-linux-amd64.tar.gz（25.4 MiB，26656165 字节）
    release/arris-20261208-0123456789ab/arris-20261208-0123456789ab-linux-amd64.tar.gz.sha256

    命令行工具（包里的 clients/，没压缩的大小）：
      arrisctl-windows-amd64.exe      9.7 MiB  10133504 字节
      ……（darwin-arm64、darwin-amd64、linux-amd64）

    本机运行用的包：
      ……（windows-amd64.zip、darwin-arm64.tar.gz，各带 SHA-256）

    SHA-256  （64 个十六进制字符）
```

`SHA-256` 那一行留在屏幕上（或者抄下来），下面在服务器上逐字对照。四个 `arrisctl` 里任何一个编不出来，出包就失败。
版本号是"提交日期-提交号"，提交上正好有标签时前面加上标签。试出包、不想动 `release/` 时加 `--out-dir 别的目录`。

| 看到 | 下一步 |
|---|---|
| `工作区有 N 处没有提交的改动` | 先提交；只想打包已提交的内容：`bash scripts/release.sh --allow-dirty` |
| `release/arris-版本/ 已经有了，但和这次出的不一样` | 核对后删掉那个目录再出包 |
| `release/arris-版本/ 已经有了，内容和这次出的一样` | 直接用那个目录里的包 |

### 3.3 传到服务器、核对、解开

**你的电脑**（在包所在的目录里；自己出包的在 `release/arris-版本/` 里）：

```bash
scp -P 22 arris-版本-linux-amd64.tar.gz 用户名@203.0.113.10:
```

**服务器**：每次都解进一个**新的** root 私有目录（不复用以前解过的目录）。【注意】部署脚本只在包的路径上每一级都归 root、
别人不可写时运行；解在家目录里会报"包要解在 root 私有的目录里"。

```bash
d=$(sudo mktemp -d /root/arris-pkg.XXXXXX) && echo "$d"
sudo install -m 600 -o root -g root ~/arris-版本-linux-amd64.tar.gz "$d"/ && rm ~/arris-版本-linux-amd64.tar.gz
sudo sha256sum "$d"/arris-版本-linux-amd64.tar.gz
```

第一行打印的目录记下来（换了终端 `$d` 就没了）。`install` 失败时 `rm` 不会运行，家目录里的包还在。
`sha256sum` 输出的 64 个字符和发布说明里 `SHA-256` 那一行（自己出包的：`release.sh` 最后打印的那一行）一字不差才继续；
不一样：`sudo rm -r "$d"`，重新拷。不要只信跟着包一起传过去的 `.sha256` 文件。

```bash
sudo tar -xzf "$d"/arris-版本-linux-amd64.tar.gz -C "$d" --no-same-owner; echo "退出码 $?"
```

`退出码 0` 才用 `"$d"/arris-版本`（下文的`包`）；不是 0：`sudo rm -r "$d"`，从头再来，不要用解了一半的目录。

## 4. 准备系统

### 4.1 基础软件

**服务器**：

```bash
sudo apt update
sudo apt install -y nftables curl openssl ca-certificates iproute2 unattended-upgrades perl
sudo dpkg-reconfigure -plow unattended-upgrades       # 问是否自动安装更新，选"是"
timedatectl                                            # 要看到 System clock synchronized: yes
```

时钟没有同步：`sudo apt install -y systemd-timesyncd`。动态验证码和证书都依赖准确的时间。
`perl` 是自动更新（11.4）解析 GitHub 的回答要用的（它带的 JSON::PP）：云镜像默认只有 perl-base，没有这个模块。

### 4.2 Caddy（Caddy 官方的 apt 源）

推广位的宣传图最大 10 MiB，和文案在一个请求里提交：安装脚本在直连和中转两种配置里都把 Caddy 的请求体上限设成 `12MB`。
前面另有反向代理的，也给整份表单留出这么大；`10MB` 的上限会让大图保存时报 HTTP 413。

【注意】系统源里的 caddy 太旧，给不了 IP 签证书。安装脚本要求 Caddy 官方的正式版 2.11.1 或更新。

```bash
sudo apt install -y debian-keyring debian-archive-keyring apt-transport-https curl gnupg
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | sudo gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' | sudo tee /etc/apt/sources.list.d/caddy-stable.list
sudo chmod o+r /usr/share/keyrings/caddy-stable-archive-keyring.gpg
sudo chmod o+r /etc/apt/sources.list.d/caddy-stable.list
sudo apt update
sudo apt install -y caddy
sudo systemctl stop caddy
apt-cache policy caddy                                 # Installed 那一版来自 dl.cloudsmith.io/public/caddy/stable
caddy version                                          # v2.11.1 或更新，不带 -beta、-rc
```

（重复执行第二行时 gpg 会问是否覆盖，回答 y。）装完 Caddy 会自动起一个监听所有网卡 80 端口的默认页面，所以先停掉；
第 8 节的安装脚本按生成的配置重新启动它。

## 5. 防火墙（人工步骤）

模板是 `包/deploy/direct/nftables.conf`：进来的只放行 SSH（指定的端口、来源）、TCP 80 和 HTTPS 端口，其余默认拒绝；
往外的连接不限制。云安全组是另一层，两层都要配。第 8 节的安装脚本在这张表不存在、input 链不是默认拒绝、没有放行 TCP 80 和
HTTPS 端口或者 nftables 没设成开机加载时拒绝安装。

【注意】改错了会把 SSH 挡在外面。原则：**留底 → 只在运行中加载 → 从新连接经公网验证 → 才写进开机配置**。
没写进开机配置之前，重启就是撤销（重启也会丢掉以前只在运行中加过、没写进开机配置的别的规则）。整个过程原来的 SSH 窗口一直开着；
两个窗口都断了时，从**云控制台**登进去撤销。

**服务器**（原来的 SSH 窗口里）：

1. 留底（运行中的、开机用的、启用状态），准备好撤销用的文件：

   ```bash
   b=$(sudo mktemp -d /root/nft-before.XXXXXX) && echo "$b"
   sudo sh -c "nft list ruleset > $b/ruleset.live"; echo "退出码 $?"
   sudo nft list tables
   ```

   第一行打印的目录记下来。第二条要 `退出码 0`。第三条的输出里**有** `table inet arris` 时（以前装过），再运行：

   ```bash
   sudo sh -c "nft list table inet arris > $b/arris-table.live"; echo "退出码 $?"
   ```

   然后（不管有没有那张表）：

   ```bash
   printf 'table inet arris\ndelete table inet arris\n' | sudo tee "$b/revert.nft" >/dev/null
   [ -n "$(sudo ls "$b/arris-table.live" 2>/dev/null)" ] && sudo sh -c "cat $b/arris-table.live >> $b/revert.nft"
   sudo nft -c -f "$b/revert.nft"; echo "退出码 $?"
   sudo cp -a /etc/nftables.conf "$b"/; echo "退出码 $?"
   [ -e /etc/nftables.d/arris.nft ] && sudo cp -a /etc/nftables.d/arris.nft "$b/arris.nft.persisted"
   systemctl is-enabled nftables | sudo tee "$b/nftables.enabled"
   grep -n include /etc/nftables.conf
   ```

   `revert.nft` 检查要 `退出码 0`（它把 `inet arris` 表恢复成原来的样子，原来没有就删掉它；别的表不动）。最后一条列出开机配置里
   已有的 include：有 `/etc/nftables.d/*` 这样的通配时，第 5 步一放文件开机就会加载，写之前要做完第 4 步的验证。

2. 查 SSH 实际在哪些端口上监听：

   ```bash
   sudo ss -Hltnp | grep -E '"(sshd|systemd)"'
   systemctl show -p Listen --value ssh.socket
   ```

3. 生成规则，改开头三行 `define`（SSH 端口、允许连 SSH 的来源、HTTPS 端口——和第 8 节安装命令里的端口一致），检查，只在运行中加载：

   ```bash
   sudo install -m 600 包/deploy/direct/nftables.conf "$b/candidate.nft"
   sudoedit "$b/candidate.nft"
   sudo nft -c -f "$b/candidate.nft"; echo "退出码 $?"
   sudo nft -f "$b/candidate.nft"; echo "退出码 $?"
   ```

   两条都要 `退出码 0`。`arris_ssh_sources` 写原来就有的来源限制；原来没有就写 `0.0.0.0/0`，靠安全组限制来源。
   同一台上跑着 Docker 这类要转发数据包的，删掉模板里的 `chain forward`（它会挡住容器的网络）。

4. 从**你的电脑**（经公网，不要从别的服务器跳过来）新开一个终端，用一条全新的连接登录并提权：

   ```bash
   ssh -p 22 -o ControlMaster=no -o ControlPath=none 用户名@203.0.113.10
   sudo true; echo "退出码 $?"
   ```

   登进去、`退出码 0` 才算数。登不上：回原来的窗口 `sudo nft -f "$b/revert.nft"`（撤销），回第 2 步查端口和来源。

5. 写进开机配置（第 4 步通过之后）：

   ```bash
   sudo install -d -m 755 /etc/nftables.d
   sudo install -m 644 "$b/candidate.nft" /etc/nftables.d/arris.nft
   grep -qxF 'include "/etc/nftables.d/arris.nft"' /etc/nftables.conf || echo 'include "/etc/nftables.d/arris.nft"' | sudo tee -a /etc/nftables.conf
   sudo nft -c -f /etc/nftables.conf; echo "退出码 $?"
   sudo cat "$b/nftables.enabled"
   ```

   最后一条是原来的启用状态。原来是 `disabled` 的，先 `sudo less /etc/nftables.conf` 读一遍整份开机配置（启用后开机就会加载它的全部规则），
   没有挡管理入口的规则再：

   ```bash
   sudo systemctl enable nftables; echo "退出码 $?"
   ```

   这一步里任何一条不是 `退出码 0`：全部放回去——

   ```bash
   sudo cp -a "$b/nftables.conf" /etc/nftables.conf
   sudo rm -f /etc/nftables.d/arris.nft        # 有 $b/arris.nft.persisted 时改成：sudo cp -a "$b/arris.nft.persisted" /etc/nftables.d/arris.nft
   sudo nft -f "$b/revert.nft"
   ```

   启用状态按 `$b/nftables.enabled` 恢复（原来 `disabled` 的：`sudo systemctl disable nftables`）。

6. 重启验证放在第 15 节第 2 步（约好时间、云控制台开着）。留底目录 `$b` 留着，直到重启验证通过。

Ubuntu 上装着的 ufw 是另一套规则：`sudo ufw status` 是 `inactive` 就不用管；启用着的，先弄清楚是谁配的，别让两套规则互相挡。

## 6. SSH 加固（人工步骤）

【注意】一次只改一项；每改一项都保持原来的 SSH 窗口不关，从你的电脑用**全新的连接经公网**登录并 `sudo` 成功才算数，然后才改下一项。
退路是原来的窗口，再不行是云控制台。

先看现在的设置：

```bash
sudo sshd -T | grep -E '^(passwordauthentication|kbdinteractiveauthentication|permitrootlogin|authenticationmethods|x11forwarding|allowtcpforwarding) '
sudo grep -rn -i '^[[:space:]]*match' /etc/ssh/sshd_config /etc/ssh/sshd_config.d/
```

`authenticationmethods` 不是 `any`（配了多重认证），或者第二条有输出（有 Match 块）：不要照下面做，先问清楚这些规则是谁配的、为什么。

前提：你的电脑能用公钥、以那个**非 root** 账号新登录并 `sudo`（第 2 节最后那条命令 `退出码 0`，登进去 `sudo true` 也是 0）。

每一项的做法都一样（**服务器**，原来的窗口里）：

```bash
sudo cp -a /etc/ssh/sshd_config.d/00-arris-hardening.conf /root/00-arris-hardening.conf.before 2>/dev/null; echo "退出码 $?"
sudoedit /etc/ssh/sshd_config.d/00-arris-hardening.conf      # 加一行（见下表）
sudo sshd -t; echo "退出码 $?"                                 # 0 才往下
sudo systemctl reload ssh; echo "退出码 $?"
sudo sshd -T | grep -E '^(passwordauthentication|kbdinteractiveauthentication|permitrootlogin|x11forwarding|allowtcpforwarding) '
```

第一次运行时第一条的退出码是 1（文件还不存在），没关系。`systemctl reload ssh` 报 `Unit ssh.service not loaded`
（用的是 ssh.socket）时不用 reload，新连接自己会读新配置。最后一条要看到刚加的那一项已经是新的值；没变：别的文件抢先设了它
（`sudo grep -rn -i 那一项 /etc/ssh/`），撤销这一步、先查明。

然后从**你的电脑**新开终端：

```bash
ssh -p 22 -o ControlMaster=no -o ControlPath=none 用户名@203.0.113.10
sudo true; echo "退出码 $?"
```

登不上：回原来的窗口撤销这一步——

```bash
sudo cp -a /root/00-arris-hardening.conf.before /etc/ssh/sshd_config.d/00-arris-hardening.conf   # 第一次改的：sudo rm /etc/ssh/sshd_config.d/00-arris-hardening.conf
sudo sshd -t && sudo systemctl reload ssh; echo "退出码 $?"
```

| 顺序 | 加的一行 | 前提 |
|---|---|---|
| 1 | `PasswordAuthentication no` | 公钥登录已验证 |
| 2 | `KbdInteractiveAuthentication no` | 上一项已验证；`authenticationmethods` 是 `any` |
| 3 | `PermitRootLogin no` | 非 root 账号能新登录并 sudo（已验证）；root 不是唯一的管理账号 |
| 4 | `X11Forwarding no` | — |
| 5 | `AllowTcpForwarding no` | — |

文件名 `00-` 开头：sshd 对每一项取最先读到的值，排在其它 drop-in 前面。只写比现在严的值，不写放宽的。
有的云镜像自带 `sshd_config.d/50-cloud-init.conf` 之类设了 `PasswordAuthentication yes` 的文件：`00-` 排在它前面，照样生效。

## 7. 域名和证书

证书签给谁，在第 8 节的安装命令里定：写域名就签给域名，写 IP 就签给 IP。

| | 签给公网 IP | 签给域名 |
|---|---|---|
| 网址 | `https://203.0.113.10/` | `https://arris.example.com/` |
| 证书 | 160 小时，Caddy 在剩约三分之一时自动续期（大约每 4.4 天换一张） | 90 天，同样自动续期（剩约三分之一时） |
| 要做的 | 无 | DNS 里加一条 A 记录指向服务器的公网 IP；服务器在中国内地的先备案（见下） |
| IP 变了 | 网址跟着变，成员都要换地址 | 改 A 记录 |

**备案**（服务器在中国内地时）：

- 用域名访问中国内地的服务器，域名要先在这台服务器所在的云服务商那里完成 ICP 备案（或接入备案）。没备案的域名解析到服务器上，
  云服务商会拦截这个域名的访问（腾讯云的说法是不论哪个端口都会被检测到），Let's Encrypt 的验证也过不去，证书签不下来。
- 不用域名、直接签给公网 IP 的，不会被这种按域名的检测拦下。但要不要备案，各家的说法不一样：腾讯云写"不使用域名解析指向服务器时，不需要进行备案"；
  阿里云写"直接通过 IP 地址对外提供服务也需要进行 ICP 备案"，它自己的代备案系统不办 IP 备案，要到当地通信管理局的备案系统办。
  以服务器所在服务商和当地通信管理局的要求为准。
- 服务器在中国内地以外（含中国香港）不需要 ICP 备案。

**Let's Encrypt 的限额**：同一组标识（就是这一个域名或者这一个 IP）七天最多签 5 张新证书（符合条件的续期不计入）。
第一次安装、调试一律先用测试环境（`ACME_STAGING=1`，8.1），通了再换正式证书（8.2）。

## 8. 安装平台，签证书

前提：第 15 节第 1 步核对过这个包里的程序（安装脚本依赖它的 `db-check`、`init`）；第 5 节的防火墙已经写进开机配置。

### 8.0 先放服务器密钥

在**密码管理器**里生成一个 64 位、只含字母和数字的密码，存成"Arris 服务器密钥"，再抄一份纸质的。然后在**服务器**的私人终端里：

```bash
sudo install -d -m 700 -o root -g root /etc/arris
read -rs k && printf 'ARRIS_SECRET_KEY=%s\n' "$k" | sudo tee /etc/arris/arris.env >/dev/null; echo "退出码 $?"; unset k
sudo chmod 600 /etc/arris/arris.env
```

`read -rs` 处粘贴密钥、回车，屏幕上不显示。核对写进去的就是密码管理器里那一串（两边各算一次摘要，不显示密钥本身）：

```bash
sudo sed -n 's/^ARRIS_SECRET_KEY=//p' /etc/arris/arris.env | sha256sum          # 服务器
read -rs k && printf '%s\n' "$k" | sha256sum; unset k                           # 你的电脑：粘贴密码管理器里的密钥后回车
```

两边的摘要一样才往下。安装脚本保留已有的密钥；跳过这一步时它会自己生成一把，那样就要按 8.4 把它存出来。

### 8.1 先用测试证书

**服务器**：

```bash
sudo ACME_STAGING=1 bash 包/deploy/install.sh direct arris.example.com
echo "退出码 $?"
```

签给 IP 的写 IP：`… direct 203.0.113.10`。HTTPS 端口不是 443 时最后加上端口：`… direct arris.example.com 8443`。

它依次：检查（包、Caddy、防火墙、域名解析、端口、生成的 Caddyfile）→ 判断这台机器装没装过 → 把程序装到
`/opt/arris/releases/版本/` → 用新程序检查数据库 → 写文件 → 第一次安装时在数据目录里的临时目录建库、检查好再放上去 →
启动平台并检查 → 配置、重启 Caddy，核对 80 端口的跳转 → 启用每日备份和健康检查 → 从这台服务器经公网地址访问验收。成功时最后是：

```text
==> 公网验收：https://arris.example.com/api/health（从这台服务器经公网地址访问）
==> 20261208-0123456789ab 在运行，经公网访问 https://arris.example.com 正常（HTTP 200）；证书是测试环境签的，没有校验。
    还不能发给成员：去掉 ACME_STAGING 重新运行安装那条命令（direct，手册 8.2）。
退出码 4
```

浏览器打开 `https://arris.example.com/`：提示证书不受信任，证书详情的签发者带 `STAGING`。

【注意】公网验收是从这台服务器访问自己的公网地址。有的云服务商不让机器从内部访问自己的公网 IP：这时这一步报 3（平台和 Caddy
已经按新配置运行），从你的电脑打开 `https://arris.example.com/` 能用，就是这个原因；打不开再按第 14 节查。

### 8.2 换正式证书

```bash
sudo bash 包/deploy/install.sh direct arris.example.com
echo "退出码 $?"
```

（和 8.1 同样的参数，只是去掉 `ACME_STAGING=1`。）成功时：

```text
==> 已部署 20261208-0123456789ab：https://arris.example.com（公网 HTTPS：HTTP 200，正式证书，证书链和主机名校验通过）
退出码 0
```

（签给 IP 的是"证书链和 IP 校验通过"。）然后在**你的电脑**上核对，不加 `-k`：

```bash
curl -sS https://arris.example.com/api/health
echo | openssl s_client -connect arris.example.com:443 2>/dev/null | openssl x509 -noout -issuer -serial -enddate -ext subjectAltName
```

要看到 `{"ok":true}`；签发者是 Let's Encrypt、不带 `STAGING`；`DNS:arris.example.com`（签给 IP 的是 `IP Address:203.0.113.10`）。
序列号和到期时间记下来（第 15 节第 7 步对照）。

### 8.3 退出码和失败时看到什么

| 退出码 | 意思 | 下一步 |
|---|---|---|
| 0 | 完成，公网 HTTPS 用正式证书验收通过 | — |
| 4 | 平台和 Caddy 已按新配置运行，测试证书下经公网访问正常 | 8.2 |
| 3 | 平台和 Caddy 已按新配置运行，公网 HTTPS 没验收通过（`错误：公网 HTTPS 没有验收通过（最后一次：……）`） | 8.1 最后的【注意】；第 14 节从外往里查；修好后 `sudo bash /opt/arris/current/deploy/install.sh verify` |
| 1 | 失败。最后几行写了现在的状态 | 见下 |
| 5 | 停在需要人工处理的状态，服务停着 | 照输出里的命令逐条做（11.2） |
| 2 | 用法不对 | 照打印出来的用法改命令 |

退出码 1 时最后几行常见的：

| 看到 | 状态和下一步 |
|---|---|
| `……什么都没有改。` | 新版本没换上，按这一行的提示处理（脚本可能已经建了用户、目录，复制了版本、生成了密钥：这些不影响原来的服务） |
| `这个脚本支持 Debian 12、Debian 13、Ubuntu 24.04（x86-64，systemd），这台机器是 …` | 换成支持的系统 |
| `没找到这台服务器的防火墙` / `不是默认拒绝` / `没有放行 TCP 80 的规则`（或 HTTPS 端口） / `nftables 没有设成开机加载` | 第 5 节 |
| `Caddy … 太旧，至少要 2.11.1` | 4.2 |
| `端口 80 已经被 X 占用`（或 HTTPS 端口） | 停掉 X 的服务（`sudo systemctl disable --now 它的服务`）再运行 |
| `「…」不是域名或 IPv4 地址` / `是本机、内网或者保留的域名` / `是文档里的示例域名` | 换成真实的公网域名或 IP |
| `数据库正被别的命令使用` | 每日备份或 arris-cli 正在运行：等它结束再运行 |
| `维护门禁 /etc/arris/db-maintenance 在` | 数据库恢复没做完：12.1 |
| `……记着这台机器装过……current 却不见了` / `数据库……已经存在，这台机器却没有安装记录` | 不当成新机，什么都没改：先查明（第 14 节） |
| `首次安装没有成功，服务已停用。留着的：服务器密钥……、数据库……` | 修好上面的问题，重跑同一条命令（密钥、建好的库都沿用；没建好的半成品不会留在数据目录里） |
| `新版本 X 没有装上，已回到旧版本 Y，服务正常` | 把整段输出发给维护这个平台的人 |
| `Caddy 的配置已放回原样……平台已经是 X 并在运行` | 看上面 Caddy 的日志，修好后 `sudo bash /opt/arris/current/deploy/install.sh upgrade` |
| `平台 X 已经在运行，但写不了 /etc/arris/install.conf` | 查磁盘、文件系统（`df -h /etc`），修好后照提示的安装命令重跑 |
| `写不了 /etc/arris/install.conf（公网验收的结果：……）` | 同上，修好后 `… install.sh verify` |
| `没能启用每日备份、健康检查的定时任务` | 照提示的命令手动启用 |

域名解析不出地址时脚本只提醒（`域名 … 现在解析不出地址：在 DNS 里给它加一条指向这台服务器公网 IP 的 A 记录，证书才签得下来。`），
照常往下做，公网验收会不通过。

`/etc/arris/install.conf` 记着这次的接法（`MODE=direct`）和参数，`upgrade`、`verify` 照它走；`STATE` 记着最近一次的结果：
`platform-switched`（平台已换、还没做公网验收）、`public-verified`、`public-staging`、`public-unverified`。`verify` 先核对实际在跑的进程
就是 `current` 指的版本、`/etc/caddy/Caddyfile` 是按 `install.conf` 的参数生成的那份，不对就报出来、不做公网验收。
用新的参数（换域名、换端口、从 IP 换成域名）重新运行 `direct` 那条命令就是按新参数重新安装。

### 8.4 跳过了 8.0 时：把脚本生成的密钥存出来

【注意】只在私人终端里做；复制进密码管理器后清空剪贴板（密码管理器一般能自动清空），然后关掉这个终端窗口。不要用 `grep`、`cat`
显示密钥（会留在终端的滚动记录里）。

**服务器**：

```bash
sudo less /etc/arris/arris.env
```

把 `ARRIS_SECRET_KEY=` 后面那一串存进密码管理器，再抄一份纸质的；按 `q` 退出。然后照 8.0 最后的两条命令核对存下的那一份。
密钥**不要**和数据库备份放在一起（1.2）。

## 9. 第一个管理员，首次设置

### 9.1 建管理员

在密码管理器里给自己生成一个密码（至少 12 位），然后在**服务器**的私人终端里：

```bash
read -rs p && printf '%s\n' "$p" | sudo arris-cli user create 用户名 --role admin --password-stdin; echo "退出码 $?"; unset p
```

`read -rs` 处粘贴密码、回车，屏幕上不显示；`退出码 0` 就建好了。

用浏览器打开 `https://arris.example.com/` 登录，依次做完才进得去：

1. **设置双因素身份认证**（管理员必须设置）：用身份验证器应用扫码，保存恢复码。
2. **团队信息**：团队名称（最多 20 个字）、图标（可选，PNG 或 JPEG，不超过 1 MiB）。侧栏、浏览器标签、飞书通知的标题、
   身份验证器应用里的发行方都用它；以后在「系统 → 团队信息」里改，那里还能挑界面的主色。健康告警的标题另在 `alert.env` 里设（10.1）。

其他人的账号在「系统 → 账号与角色」里建。

## 10. 告警和备份

### 10.1 飞书告警

服务器每 5 分钟检查一次：配置、告警渠道、维护门禁、平台、公网访问（从这台服务器经公网地址访问，DNS → Caddy → 平台）、
证书剩余时间、证书续期出错的次数、每日备份、磁盘。同一个故障只报一次，恢复时再报一次。检查本身出错、配置缺字段、读不到证书、
读不出磁盘使用率、健康检查回答跳转（3xx）都算故障。

1. 飞书群设置 → 群机器人 → 添加自定义机器人，复制 Webhook 地址。安全设置选"签名校验"（复制密钥），或者"自定义关键词"。
2. **服务器**：

   ```bash
   sudoedit /etc/arris/alert.env           # 填 FEISHU_WEBHOOK=…，开了签名校验的再填 FEISHU_SECRET=…，ALERT_TITLE=团队名称
   sudo chmod 600 /etc/arris/alert.env
   sudo /opt/arris/current/deploy/vm/arris-health.sh --test
   ```

   告警的标题是「ALERT_TITLE｜事由」：`ALERT_TITLE` 填团队名称（最多 40 个字），不填就是 `Arris`。机器人用"自定义关键词"的，
   `ALERT_TITLE` 要包含那个关键词（没填时关键词设成 `Arris`），否则飞书不收。`ALERT_TITLE` 写得不合规（有控制字符、超过 40 个字）时
   告警照样按 `Arris` 发，"告警渠道"这一项报配置错误。

   看到 `已发出，去群里看看。`，群里收到「团队名称｜【测试】健康检查的告警」（没填 `ALERT_TITLE` 的是「Arris｜【测试】健康检查的告警」）。

3. 跑一次完整检查：

   ```bash
   sudo systemctl start arris-health.service && sudo journalctl -u arris-health -n 20 --no-pager
   ```

   最后一行是 `全部正常`。`systemctl start` 失败（有项目没通过）时第二条不会运行：单独运行
   `sudo journalctl -u arris-health -n 30 --no-pager` 看是哪几项。没配 Webhook 时"告警渠道"这一项一直是故障。

证书剩余时间的告警阈值是 `alert.env` 的 `CERT_MIN_HOURS`。不填时按证书的总有效期定：签给 IP 的 160 小时证书剩 36 小时时报；
签给域名的 90 天证书剩 240 小时（10 天）时报（Caddy 在剩约 30 天时续期）。填了就照填的；续期出错另有"证书续期"一项提前报。

平台网页上的通知设置（结算、网易账号失效之类的业务提醒，「系统 → 通知设置」）是另一套，分开配置。

### 10.2 外部拨测

服务器宕机、断网、健康检查自己停了时，它报不出来。用云服务商的"站点监控 / 拨测"之类的服务，每几分钟访问一次
`https://arris.example.com/api/health`（HTTPS 端口不是 443 时带上端口），要求回答 200，失败时发短信或推送。
它要独立于这台服务器和飞书群。签给 IP 的：拨测服务的证书提醒只能按"天"设时，对 160 小时的证书没用，证书交给 10.1 的检查。

### 10.3 每日备份

每天北京时间 03:30：`arris-cli backup` 写到临时名 → `arris-cli db-check` 检查 → 通过才改成
`/var/lib/arris/backups/arris-年月日-时分秒.db`（没通过的删掉，不算一份备份）。正式名的就是做完、检查过的。
清理：最新的 14 份一定留，更旧的、超过 14 天的才删（`/etc/arris/backup.env` 的 `KEEP_COUNT`、`KEEP_DAYS`）；最后一份不会被删。
备份只含数据库。`/var/lib/arris/uploads/`（成员上传、等待审批的组件文件，服务自己建）是过程材料，源头在成员手里，不进备份；
从备份恢复后服务启动时按恢复的库收拾它：库里没有的文件删掉，库里有、文件已经不在的记成已清掉（要重新上传）。
它和安装、升级、恢复共用一把锁：那些在进行时，备份最多等 30 分钟；数据库恢复没做完（维护门禁在）时不做，记为失败。

```bash
systemctl list-timers 'arris-*'
sudo systemctl start arris-backup.service && sudo journalctl -u arris-backup -n 20 --no-pager
sudo find /var/lib/arris/backups -maxdepth 1 -name '*.db' -printf '%TY-%Tm-%Td %TH:%TM  %s  %f\n' | sort
```

日志里有 `本地备份：/var/lib/arris/backups/arris-….db（ok schema=… app_schema=… key=match）`。`systemctl start` 失败时单独看
`sudo journalctl -u arris-backup -n 50 --no-pager`。

推广位的宣传图存在库里，随每份备份一起：同样的图只存一份；每次换图存一张裁剪用的源图（上传的原图缩到取景框 1880 像素宽，
通常几 MB，最大 10 MiB）和一张 940×450 的成图（几百 KB）。原图不留。被新版本取代满 30 天的旧版本的源图、没有任何版本引用的图，
服务每天的定期清理会删掉；成图一直留着（素材历史和申请记录要用）。预留备份空间时按"换图的次数 × 几 MB × 留的份数"估。

不会被自动删的：`pre-migrate-*.db`（改库结构的升级之前的备份，11.3 的退路）、手工改名的文件。恢复演练（12.3）通过的那一份，
改名留着，作为"验证过的还原点"：

```bash
sudo runuser -u arris -- cp -p /var/lib/arris/backups/arris-年月日-时分秒.db /var/lib/arris/backups/verified-年月日.db
```

### 10.4 异地备份

没配钩子时**没有异地备份**：每日备份和服务器在同一块盘上。加密方式和目的地定下来以后：

```bash
sudo install -m 700 -o root -g root /opt/arris/current/deploy/vm/backup-hook.example /etc/arris/backup-hook
sudoedit /etc/arris/backup-hook               # 按文件开头的说明改
echo 'HOOK=/etc/arris/backup-hook' | sudo tee -a /etc/arris/backup.env
sudo systemctl start arris-backup.service && sudo journalctl -u arris-backup -n 30 --no-pager
```

日志最后是 `备份钩子完成。`。钩子拿到的是备份在 root 私有临时目录里的副本和它的 SHA-256：脚本已经核对过这份副本和通过检查的那份是同一份字节，
钩子交付前再核对一次。要求：服务器上只放加密用的**公钥**；上传用只能写、不能删的凭据，存储端开版本保留；
不要把 `arris.env` 一起传。上传成功不等于能恢复：第 15 节第 10 步用异地取回的备份做一次完整恢复，才算异地备份验收过。

**整台服务器**：云服务商的快照可以每天自动做。它里面有什么、谁能读，见 1.2；它不代替异地备份。

## 11. 升级和回到旧版本

### 11.1 升级

取得新版本的包、传包、核对、解开（第 3 节），然后**服务器**：

```bash
sudo bash 包/deploy/install.sh upgrade
echo "退出码 $?"
```

`upgrade` 沿用上次的接法和参数（包括 `ACME_STAGING`）。它依次：拿锁 → 用新版本的程序检查正在用的库（新版本接不了手就停，
新版本没换上）→ 停服务、等到没有进程开着库 → 备份数据库（检查通过才算；要改库结构的叫 `pre-migrate-…`，不自动删；
不改结构的叫 `pre-upgrade-…`，留最近 5 份）→ 换文件 → 启动并检查 → Caddy → 公网验收。服务中断十几秒。成功时 `退出码 0`（测试证书时 4）。

启用了自动更新（11.4）的，平时不用手工做这一步；要手工升级时先暂停它，做完再恢复。

推广位：升级前在「发布 → 推广位」里看一眼有没有正在上传、提交、回查的申请，有的话等它结束再升级。重启会让还没提交的核对单失效
（重新核对就行）；正在提交或回查的转为待核实，服务不会自动重发，回来后在页面上按提示核实。每周自动申请新装和升级都默认关闭；
有通配权限（`*`）的角色会自动有申请推广位（`promotions.apply`）和每周排期（`promotions.schedule`）两个权限，升级前核对哪些账号
有通配权限、是否都开了双因素身份认证。定时申请在 Arris 服务里运行，不用另装 cron，但服务器时钟要准。

升到带迁移 0015（上传与审批）的版本后，已有的「成员」角色（用它的所有账号）会自动得到"准备和提交上传""查看自己的提交"
两个权限；不想放开的话，升级后在角色页里把这两项去掉。

### 11.2 升级失败时

自动回滚只放回文件、链接和配置，**从不动数据库**。

| 看到 | 状态 | 下一步 |
|---|---|---|
| `数据库的结构版本比 X 新……什么都没有改` | 原版本照常运行 | 你在往回装旧版本：见 11.3 |
| `服务器密钥和数据库对不上……什么都没有改` | 原版本照常运行 | 第 14 节"平台起不来" |
| `新版本 X 没有装上，已回到旧版本 Y，服务正常……脚本没有换过数据库`（退出码 1） | 旧版本在运行 | 把整段输出发给维护这个平台的人 |
| `旧版本 Y 也没起来，服务现在停着`（退出码 5） | 服务停着 | 照输出逐条做：先 `sudo arris-cli db-check; echo "退出码 $?"`。`退出码 4`：新版本已经升级过库的结构，用输出里那条 `restore-db` 命令换回升级前的备份（它自己拿锁、每一步检查，用 `arris.env` 里现在的密钥——这份备份就是在这把密钥下做的）；升级时服务是停着的，只有新版本起来过才会有升级后写入的数据，这些会丢。`退出码 5`：`arris.env` 里的密钥被改过，换回原来那把。别的退出码：按 `journalctl` 查原因 |
| `停不下新版本，或者还有进程开着数据库`（退出码 5） | 文件还是新版本的 | 照输出：查明、停掉那些进程，再运行它给的放回命令（拿着维护锁、一条失败就停） |
| `Caddy 的配置已放回原样……平台已经是 X 并在运行` | 新版本在运行 | 修好后 `sudo bash /opt/arris/current/deploy/install.sh upgrade` |
| 退出码 3 | 新版本在运行，公网没验收通过 | 第 14 节，然后 `… install.sh verify` |

### 11.3 回到旧版本

最近的几个版本在 `/opt/arris/releases/` 下：

```bash
ls /opt/arris/releases/
sudo bash /opt/arris/releases/旧版本/deploy/install.sh upgrade
echo "退出码 $?"
```

停在 `数据库的结构版本比 旧版本 新……` 时：新版本升级过数据库结构，旧版本读不了。要回去只能连数据库一起回到升级前的备份，
**升级之后写入的数据会丢**。【注意】两个版本都要认识维护门禁（`grep -c db-maintenance /opt/arris/releases/旧版本/deploy/install.sh`
大于 0）；不认识的，不要照下面做。确定要回去时：

```bash
sudo find /var/lib/arris/backups -maxdepth 1 -name 'pre-migrate-*.db' -printf '%TY-%Tm-%Td %TH:%TM  %f\n' | sort
sudo bash /opt/arris/current/deploy/install.sh restore-db --no-start /var/lib/arris/backups/pre-migrate-…-from-旧版本-to-新版本.db
echo "退出码 $?"
sudo bash /opt/arris/releases/旧版本/deploy/install.sh upgrade
echo "退出码 $?"
```

第一条找 `from-旧版本-to-新版本` 那一份。`restore-db --no-start` 换好库、检查过之后**留着维护门禁**：服务停着，重启也不会起来，
`arris-cli` 只能运行 `db-check`、`version`——新版本的程序碰不到这个旧结构的库。最后那条 `upgrade` 用旧版本的程序检查这个库、
去掉门禁、启动旧版本；它失败时门禁会放回去。回去之后确认不再需要时，手工删掉那份 `pre-migrate-*.db`。

启用了自动更新的，回旧版本之前先暂停它（11.4）：不然几分钟后它又会把最新的发布装回来。

### 11.4 自动更新

服务器上的 `arris-update.timer` 每 5 分钟左右查一次 GitHub 上最新的正式发布，比自己新就下载、核对、`install.sh upgrade`。
发布可以直接用公开仓库 `lovelyXiaoQi/addon-revenue-manager` 的，也可以用自己 fork 出来的仓库（下面是自己发版本的做法）。不管哪种都要一个 `github_pat_`
开头的细粒度令牌。启用、暂停、失败时怎么办、状态文件的格式见 [AUTO-UPDATE.md](AUTO-UPDATE.md)。

发一个版本（仓库里的 `.github/workflows/` 已经带着检查和出包的流水线，GitHub 上要允许 Actions 运行）：

1. 确认 `main` 上要发的那个提交没问题。
2. **你的电脑**：把 `main` 推上去，在这个提交上打 `v` 加数字开头的标签（如 `v1.0.0`），再推标签：

   ```bash
   git switch main
   git status                  # 应该没有没提交的改动
   git push origin main        # 要发的提交先推上去
   git tag v1.0.0              # 打在当前提交上；一个提交只打一个标签
   git push origin v1.0.0
   ```

3. GitHub 上的「出包」流水线：核对标签指向的提交在 `main` 的历史里 → 跑全部检查（含链路测试）→ 出包、核对 →
   先建草稿挂上 6 个文件（服务器的包、Windows 和 macOS 本机运行用的包，各带 `.sha256`）、核对 → 改成正式发布。
   哪一步不通过都不会有正式发布，到 GitHub 的 Actions 页面看原因。
4. 服务器在发布后 5 分钟左右自己升级。看结果：

   ```bash
   sudo /opt/arris/current/deploy/vm/arris-update.sh status
   sudo journalctl -u arris-update -n 50 --no-pager
   ```

   `"result": "upgraded"` 就是装好了；失败时的处理见 AUTO-UPDATE.md 第 8 节。

它只往前装（不装比现在旧的），失败过的版本不自动重试，服务可能停着时自动暂停。手工升级（11.1）、回到旧版本（11.3）照旧可用，
动手之前先暂停：

```bash
sudo /opt/arris/current/deploy/vm/arris-update.sh hold 原因      # 暂停
sudo /opt/arris/current/deploy/vm/arris-update.sh unhold          # 恢复
```

### 11.5 命令行工具（arrisctl）

成员让 AI 按本地素材准备资料、传文件、提交审批、查流水用的 `arrisctl`，由平台提供下载，成员不用去 GitHub 拿。

- **从哪来**：每个发布包都带着（`clients/`）：`arrisctl-windows-amd64.exe`、`arrisctl-darwin-arm64`（M 系列芯片的 Mac）、
  `arrisctl-darwin-amd64`（Intel 的 Mac）、`arrisctl-linux-amd64`，加 `SHA256SUMS` 和 `VERSION`。和平台同一个提交、同一个版本号编出来，
  `arrisctl version` 打印的就是平台的版本。
- **装在哪**：安装、升级、自动更新时跟着版本目录走：`/opt/arris/releases/版本/clients/`（root、644），装完核对 `SHA256SUMS`，
  对不上就停下（这时正在运行的平台还没动）。回到旧版本时跟着回去；旧版本的包没有 `clients/`，平台会说"这一版没有带命令行工具"。
  服务器上看：

  ```bash
  ls -l /opt/arris/current/clients/
  cd /opt/arris/current/clients && sha256sum -c SHA256SUMS
  ```

- **成员从哪下载**：登录平台 → 设置 · 工具 → 命令行工具（访问令牌下面）。那里有当前版本、四个文件的大小和 SHA-256、
  登录和配置 AI 工具的命令。
- **核对 SHA-256**：下载后算一次，和页面上的逐字对照：

  ```text
  Windows（PowerShell）：  Get-FileHash .\arrisctl-windows-amd64.exe -Algorithm SHA256
  macOS：                  shasum -a 256 arrisctl-darwin-arm64
  Linux：                  sha256sum arrisctl-linux-amd64
  ```

- **没有代码签名**，系统会拦：
  - Windows：双击时 SmartScreen 说"Windows 已保护你的电脑"→ 点「更多信息」→「仍要运行」；或者先放行这个文件：
    右键 → 属性 → 勾「解除锁定」，或 PowerShell `Unblock-File .\arrisctl-windows-amd64.exe`。开着「智能应用控制」（Windows 11）的电脑，
    未签名的程序会被直接拦下、不能单独放行：只能在「Windows 安全中心 → 应用和浏览器控制」里关掉它，或者等以后做代码签名。
  - macOS：`chmod +x arrisctl-darwin-arm64 && xattr -d com.apple.quarantine arrisctl-darwin-arm64`，否则会说"无法验证开发者"。
  - Linux：`chmod +x arrisctl-linux-amd64`。
- arrisctl 只连 `https://` 的平台地址（本机的 `http://127.0.0.1` 之类除外）：在局域网里用 `http://` 访问的平台它连不上。

## 12. 从备份恢复，恢复演练

推广位每周自动申请的授权和排好的时段在库里：恢复出来的库照样会按授权自动向网易申请。恢复、换机之前先在「发布 → 推广位 →
排期与申请」里看有没有开着的授权和正在发送的申请，不要让两台机器同时跑同一份生产库；恢复演练在隔离的环境里做，并阻断对外的写请求。
服务启动时核对占位、错过的时段记为错过，结果不明的申请绝不自动重发。恢复的是较旧的备份时，先到网易官网核对备份之后到现在的申请记录，
再手动发起新的申请。

### 12.1 恢复到这台服务器

数据库坏了、误操作要回到某一天：

```bash
sudo find /var/lib/arris/backups -maxdepth 1 -name '*.db' -printf '%TY-%Tm-%Td %TH:%TM  %f\n' | sort
sudo bash /opt/arris/current/deploy/install.sh restore-db /var/lib/arris/backups/arris-年月日-时分秒.db
echo "退出码 $?"
```

它依次（数据目录取 `arris.env` 里的 `ARRIS_DATA_DIR`）：

1. 把备份复制进数据目录里的临时目录（备份只打开一次）、落盘、`db-check`。这时服务照常运行，什么都没改。
2. 写**维护门禁** `/etc/arris/db-maintenance`（落盘）。从这里起服务起不来，重启也起不来；`arris-cli` 只能运行 `db-check`、`version`，
   每日备份不做，安装和升级拒绝运行。
3. 停服务，等到没有以 arris 运行的进程、也没有任何进程开着库文件。
4. 建留底目录 `replaced-时间/`，把原来的库文件组（`arris.db`、`-wal`、`-shm`、`-journal`）挪进去。
5. 把检查过的副本改名成 `arris.db`。
6. 对换上去的这个文件再 `db-check`。
7. 去掉门禁、启动、检查。

中途断电、被杀、出错：门禁还在，服务起不来；**重跑同一条命令**（同一个备份文件）就从停下的地方接着做。

| 看到 | 状态和下一步 |
|---|---|
| `已恢复，服务正常。原来的库在 …/replaced-时间/`（退出码 0） | 核对数据后照提示删留底目录 |
| `……什么都没有改。`（退出码 1） | 门禁没写，服务照常运行。`服务器密钥和这份备份对不上`：把这份备份那时候的密钥写回 `arris.env`（1.2 最后一条），再运行；`结构版本比现在的程序新`：先装能读它的版本 |
| `旁边有 -wal 或 -journal：不是独立的快照` | 只用 `arris backup` 做出来的备份（每日备份、升级前备份都是） |
| `备份要放在 root 私有的目录里……或者数据目录里` | 见下面"异地的备份" |
| `上一次恢复（… 开始，备份 …）没做完` | 门禁在：用那一次的备份文件重跑接着做，或者放弃（见下） |
| 退出码 5，`维护门禁 … 在：服务起不来` | 输出里有"接着做"和"放弃"两套命令；查明原因后二选一 |

`db-check` 的 `key=match`：库里有加密数据，抽查的密文里至少有一条用现在的密钥解得开；`key=none`：库里没有加密数据，
这次核对不了密钥（换上之后加密的东西都要用现在这把）。

**放弃一次没做完的恢复**（门禁在、你决定回到原来的库）：退出码 5 的输出里有按当时状态生成的命令，照着逐条运行。断电、被杀之后没有输出时，
先看门禁里记的路径：

```bash
sudo cat /etc/arris/db-maintenance        # DATA=数据目录 STAGE=复制好的副本所在目录 ASIDE=留底目录
```

然后拿着维护锁、一条失败就停：

```bash
sudo flock -n -x /run/arris-db.lock sh -ec '
  systemctl stop arris
  D=DATA 的值; S=STAGE 的值; A=ASIDE 的值; H=$D/from-backup-$(date +%Y%m%d-%H%M%S)
  if [ ! -e "$S/arris.db" ]; then
    runuser -u arris -- mkdir "$H"
    for f in arris.db arris.db-wal arris.db-shm arris.db-journal; do
      if [ -e "$D/$f" ]; then runuser -u arris -- mv -T "$D/$f" "$H/$f"; fi
    done
  fi
  for f in arris.db arris.db-wal arris.db-shm arris.db-journal; do
    if [ -e "$A/$f" ]; then runuser -u arris -- mv -T "$A/$f" "$D/$f"; fi
  done
  runuser -u arris -- rm -rf "$S"
'; echo "退出码 $?"
sudo arris-cli db-check; echo "退出码 $?"
sudo rm /etc/arris/db-maintenance && sudo systemctl start arris
```

（第一段：副本已经换上去了，就先把换上去的那组挪开，再把留底的原组挪回来。）`db-check` 要 `退出码 0` 才运行最后一条；
`5`：恢复前改过 `arris.env` 的密钥，换回原来那把再查。

**异地的备份**：在你的电脑上解密、核对摘要（钩子上传的 `.sha256`），按 3.3 的办法放进服务器上新建的 root 私有目录
（`sudo mktemp -d /root/restore.XXXXXX`），再用这个路径运行 `restore-db`。

### 12.2 换一台服务器恢复（原来那台坏了、要搬家）

1. 新服务器按第 2–7 节准备（系统、防火墙、SSH）。签给域名的，把 A 记录改到新服务器的 IP；签给 IP 的，网址会变成新的 IP。
2. 按 8.0 放回原来的服务器密钥（离线保存、和这份备份配对的那一把）。
3. 第 8 节安装（会建一个空库）。
4. 备份放进 root 私有目录（12.1"异地的备份"），按 12.1 运行 `restore-db`。
5. `sudo arris-cli user list`，用浏览器登录核对。

【注意】不要把旧服务器的快照恢复到一台联网的新机器上、两台同时开着：两台会用同样的凭据去拉网易、发通知。

### 12.3 恢复演练（每季度；上线前做一次）

在一台**断开网络**的临时机器上做（自己电脑上的虚拟机就行，装 Debian 12、Debian 13 或 Ubuntu 24.04；不用 Caddy），不装平台服务：
演练机上有真实的凭据，连着网的话后台任务会用它们访问网易、发通知。

1. 联网时拷进去：发布包、一份备份（异地的在你的电脑上先解密、核对摘要）。拷完断开网络（虚拟机软件里断开网卡，或者拔掉网线），之后只在它自己的控制台里操作。
2. 按 3.3 把包放进新的 root 私有目录、核对、解开。
3. 放好备份：

   ```bash
   sudo install -d -m 700 -o root -g root /root/drill /root/drill/data
   sudo install -m 600 -o root -g root ~/备份文件.db /root/drill/data/arris.db && rm ~/备份文件.db
   ```

4. 检查（密钥用隐藏输入交给程序，不写文件、不上屏、不进命令行）：

   ```bash
   sudo bash -c 'read -rs k && export ARRIS_SECRET_KEY="$k" ARRIS_DATA_DIR=/root/drill/data && exec 包/arris db-check'
   echo "退出码 $?"
   sudo env -i ARRIS_DATA_DIR=/root/drill/data 包/arris user list
   ```

   第一条在 `read -rs` 处粘贴离线保存的密钥、回车。通过：`ok schema=… app_schema=… key=match`、`退出码 0`；
   账号列表和生产上 `sudo arris-cli user list` 的一样。`key=none`：这份备份里没有加密数据，演练核对不了密钥，换一份有数据的备份。
   `退出码 5`：离线保存的密钥和这份备份不配对，演练**不通过**，先找到配对的密钥。`退出码 3`：这份备份坏了或者不是这个平台的库，
   换一份再试，并查每日备份为什么没发现。
5. 记下日期、用的哪份备份、结果；通过的那一份在生产上按 10.3 改名留着。删掉临时机器的磁盘（或整台虚拟机）：它的盘上有备份。

## 13. 日常要看什么

- **飞书群里的告警**：【故障】/【恢复】。收到就按第 14 节查。
- **每周**（服务器）：

  ```bash
  systemctl list-timers 'arris-*'                              # 备份、健康检查都按时在跑
  sudo journalctl -u arris-health -n 20 --no-pager            # 最后一次是"全部正常"
  sudo journalctl -u arris-backup -n 5 --no-pager             # 最后一次有"本地备份："
  ```

  你的电脑：

  ```bash
  echo | openssl s_client -connect arris.example.com:443 2>/dev/null | openssl x509 -noout -issuer -serial -enddate
  ```

  签给 IP 的证书大约每 4.4 天换一次：序列号变了、`notAfter` 总在 2 天以后。签给域名的 90 天证书在剩约 30 天时换。
  Let's Encrypt 不发到期提醒邮件。
- **每月**：
  - 服务器 `sudo apt update && apt list --upgradable`。Caddy 来自官方源，不在自动更新范围内：有新版本时
    `sudo apt install --only-upgrade caddy`，然后 `caddy version`（正式版、≥ 2.11.1）、`sudo bash /opt/arris/current/deploy/install.sh verify`。
  - `ls /run/reboot-required` 存在就找时间重启（网站断一两分钟）。
- **每季度**：恢复演练（12.3）；异地备份能取回、摘要对得上。
- 在 crt.sh 上搜自己的域名（或 IP）：只应该有自己申请的证书。

## 14. 出了问题怎么查

**网站打不开**：从外往里一段一段看。

| 查哪 | 在哪台上 | 命令 | 正常的样子 |
|---|---|---|---|
| 云安全组 | 云控制台 | 入站规则 | TCP 80、HTTPS 端口对所有来源放行 |
| 域名解析（用域名时） | 你的电脑 | `nslookup arris.example.com` | 解析到服务器的公网 IP；中国内地的服务器还要已备案（第 7 节） |
| 防火墙 | 服务器 | `sudo nft list table inet arris` | 有这张表，放行 80 和 HTTPS 端口 |
| Caddy | 服务器 | `sudo systemctl status caddy`；`sudo journalctl -u caddy -n 100 --no-pager` | active；没有反复报错 |
| 平台 | 服务器 | `sudo systemctl status arris`；`sudo journalctl -u arris -n 100 --no-pager`；`curl -sS http://127.0.0.1:8000/api/health` | active；回答 `{"ok":true}` |
| 维护门禁 | 服务器 | `ls -l /etc/arris/db-maintenance` | 不存在（存在时服务起不来：12.1） |
| 公网验收 | 服务器 | `sudo bash /opt/arris/current/deploy/install.sh verify` | `退出码 0`（云服务商不让机器访问自己的公网 IP 时是 3，见 8.1） |

**收到证书告警**（`【故障】证书 …只剩约 N 小时` 或 `【故障】证书续期 …出错 N 次`）

1. 从你的电脑看当前送出去的证书，记下签发者、序列号、到期时间（UTC）：

   ```bash
   echo | openssl s_client -connect arris.example.com:443 2>/dev/null | openssl x509 -noout -issuer -serial -enddate -ext subjectAltName
   ```

   `notAfter` 减去现在，就是剩下的处理时间。
2. 服务器上看 Caddy 为什么续不上：

   ```bash
   sudo journalctl -u caddy --since -24h --no-pager | grep -E 'tls\.(renew|obtain)'
   ```

3. 依次核对：`timedatectl`（时间准）；`sudo systemctl status caddy`；`df -h /var/lib/caddy`；服务器能连 Let's Encrypt：
   `curl -sS -o /dev/null -w '%{http_code}\n' https://acme-v02.api.letsencrypt.org/directory`（200）；然后沿进来的路查：
   云安全组的 TCP 80 和 HTTPS 端口 → 服务器防火墙 → Caddy；用域名的还有域名解析和备案。HTTPS 端口不是 443 时只能走 80 端口验证，重点查 80。
4. 修好以后不要反复重启 Caddy、不要删 `/var/lib/caddy`（里面是证书和 ACME 账户），不要重装来"强制"换证书：同一组标识七天
   最多签 5 张新证书，用完要等。Caddy 会按 Let's Encrypt 给的重试时间自己再试：`sudo journalctl -u caddy -f` 等 `certificate obtained successfully`。
5. 修好的标准：第 1 步的命令看到新的序列号、新的 `notAfter`，签发者是正式的 Let's Encrypt；`curl -sS https://arris.example.com/api/health`
   （不加 `-k`）回答 `{"ok":true}`；群里收到【恢复】。
6. 签给 IP 的证书剩下不到 12 小时还没修好：经平台以外的渠道通知成员：证书过期后网站会报错，不要点"继续访问"，等恢复的通知。

**常见情况**

- **浏览器提示证书不受信任**：签发者带 `STAGING` 是还没换正式证书（8.2）；已经过期见上面"收到证书告警"。
- **平台起不来，日志说"服务器密钥……不是加密库里数据的那一把"或"没有找到服务器密钥"**：`/etc/arris/arris.env` 里的密钥
  被改了或丢了。从离线保管处把原来的那一串放回去（`sudoedit`，私人终端），`sudo arris-cli db-check; echo "退出码 $?"` 看到 0 后
  `sudo systemctl start arris`。`db-check` 回 1、说读不到密钥文件：查文件权限，不是密钥不对。真的找不回来时，见日志里的说明
  （`arris-cli reset-encrypted` 会清掉所有用它加密的数据：所有人重新设置双因素身份认证，网易账号重新登录，通知渠道和模型服务的密钥重新填）。
- **平台起不来，`systemctl status arris` 显示 `Assertion failed`**：维护门禁在，数据库恢复没做完（12.1）。
- **平台起不来，日志说"数据库不存在"或"结构版本是 0"**：不会自动新建。从备份恢复（12.1）。
- **安装脚本说"current 却不见了"或"这台机器却没有安装记录"**：不当成新机，什么都没改。`/opt/arris/current` 被删了的，
  `sudo ln -sfn /opt/arris/releases/版本 /opt/arris/current`（`install.conf` 的 `VERSION`）后再运行；库是从别处拷来的，按 12.2 先装好再 `restore-db`。
- **arris-cli 说"安装、升级、数据库恢复……正在进行"**：等它结束。没有在进行却一直这样：
  `sudo find /proc/[0-9]*/fd -lname /run/arris-db.lock 2>/dev/null` 列出拿着锁的进程号（`/proc/进程号/fd/…`），`ps -fp 进程号` 看是什么。
  不要删锁文件：锁跟着打开它的进程走，删文件解不了锁。
- **arris-cli 说"数据库正在维护"**：维护门禁在（12.1）。
- **所有人的来访 IP 都一样、一个人输错密码别人也登不上**：平台日志里会有"受信代理转来的请求没有带来访地址"。
  查 `/etc/caddy/Caddyfile` 是不是安装脚本生成的那份（`… install.sh verify` 会核对）。
- **告警发不出去**：`sudo journalctl -u arris-health -n 50 --no-pager`，里面有飞书的回答（签名不对、关键词不对……）。关键词不对：
  `ALERT_TITLE` 要包含机器人的关键词（10.1）。
- **升级失败**：11.2。
- **备份失败**：`sudo journalctl -u arris-backup -n 50 --no-pager`。`备份没通过检查（db-check 退出码 …）` 时这份备份已经删掉，
  按退出码查（3：库的完整性，立即做一次 `sudo arris-cli db-check`；5：密钥）。

## 15. 上线前的验证清单

按顺序做。

| # | 做什么 | 看到什么算通过 |
|---|---|---|
| 1 | **平台命令的前提**：这个包里的程序实现了部署脚本依赖的约定（命令见表格下面） | `db-check` 对不存在的库退出码 2 且没有新建文件；`serve` 在没有库时拒绝启动、说"数据库不存在"；`init` 退出码 0；之后 `db-check` 退出码 0、输出以 `ok` 开头；一个不是这个平台的 SQLite 文件 `db-check` 退出码 3 |
| 2 | **防火墙和 SSH**（第 5、6 节）；然后约好时间、开着云控制台，重启服务器（`sudo systemctl reboot`） | 每一步都从新连接验证过；重启后从你的电脑经公网新开 SSH 能登进去并 `sudo`，`sudo nft list table inet arris` 和 `$b/candidate.nft` 一致（模板里的协议号 `1, 58` 会显示成 `icmp, ipv6-icmp`），`sudo sshd -T` 的那几项和改完时一样；之后才删第 5 节的留底目录 |
| 3 | **测试证书**（8.1）。服务器上：`sudo caddy adapt --config /etc/caddy/Caddyfile --pretty`。你的电脑上测防火墙挡没挡住别的端口（命令见表格下面） | 退出码 4；adapt 的输出里正好两个服务器，`listen` 分别是 `[":443"]`（或你的 HTTPS 端口）和 `[":80"]`，`listener_wrappers` 里都没有 `proxy_protocol`（不收 PROXY 头）；那条 curl 超时（退出码 28），服务器上 `policy-drop` 的计数跟着涨 |
| 4 | **正式证书**（8.2）；然后用 Windows 的 Chrome / Edge、macOS 和 iOS 的 Safari、安卓 Chrome、鸿蒙自带浏览器、微信和 QQ 里的浏览器各打开一次 | 退出码 0；8.2 最后的两条核对通过；都没有证书警告，能登录 |
| 5 | **真实 IP**（命令见表格下面）：从两个不同的网络（宽带、手机流量）各登录一次；从你的电脑发一个带伪造头的错误登录；在 A 网络里，15 分钟内没有别的失败登录之后，连续 21 次用不存在的用户名登录；然后在 B 网络正常登录 | 「系统 → 审计日志」里每一次请求各新增一条，IP 是各自网络的出口 IP；伪造的那次记的是你的真实 IP，不是 `198.51.100.77`；A 网络前 20 次都不是 429，第 21 次是 429；B 网络照常能登录 |
| 6 | **加固回归**：拉取流水、计算分成、导出各做一次；然后在服务器上查权限类的报错（命令见表格下面） | 功能都正常；那条命令没有输出 |
| 7 | **自然续期**：签给 IP 的，从第一次正式签发起连续观察，直到 Caddy 自己续期一次（约 4.4 天后）；签给域名的，先确认续期记录里没有出错，两个月左右后再看一次；在 crt.sh 上搜自己的域名或 IP | 第 13 节那条 openssl 命令看到和 8.2 记下的不同的序列号和新的 `notAfter`；续期记录（命令见表格下面）里有成功的那次，记下时间；crt.sh 只有自己的证书 |
| 8 | **告警演练**（先约好时间：停 Caddy 期间所有人都打不开）：服务器上 `sudo systemctl stop caddy`，等到群里收到"公网访问""证书"的【故障】（两次检查之后，最多约 15 分钟），再 `sudo systemctl start caddy`，等到【恢复】；然后把 `/etc/arris/alert.env` 的 `CERT_MIN_HOURS` 临时改成比证书剩下的小时数大的值（IP 证书 `200`，域名证书 `3000`），等到证书的【故障】，改回原来的值，等到【恢复】 | 每一项各一条【故障】、一条【恢复】，外部拨测也报一次；`sudo journalctl -u arris-health` 里看得到连续两次失败后才发 |
| 9 | **升级和恢复演练**：用同一个包再运行一次 `upgrade`；`restore-db` 用一份每日备份做一次，中途（看到"原来的库文件组挪进"之后）在云控制台强制关机（断电），开机后确认服务没起来（`systemctl status arris` 显示门禁），再重跑同一条命令 | `upgrade` 退出码 0、多了检查过的升级前备份；开机后服务被门禁挡住，重跑之后 `已恢复，服务正常` |
| 10 | **恢复演练**（12.3）：用**异地取回**的备份加离线保存的密钥 | `db-check` 退出码 0、`key=match`，账号对得上 |
| 11 | **重启**：约好时间，服务器上 `sudo systemctl reboot` | 服务器起来后网站能打开；`systemctl is-active arris caddy nftables` 三行都是 `active`；`systemctl list-timers 'arris-*'` 里备份、健康检查都在；记下总用时 |

第 1 步（服务器，包已按 3.3 解开；每次用一个新的随机目录）：

```bash
t=$(sudo mktemp -d /root/arris-precheck.XXXXXX) && echo "$t"
sudo env -i ARRIS_DATA_DIR="$t" 包/arris db-check; echo "退出码 $?"                                   # 2
sudo env -i ARRIS_DATA_DIR="$t" ARRIS_LISTEN=127.0.0.1:18000 包/arris serve; echo "退出码 $?"          # 不是 0，说"数据库不存在"
sudo ls -A "$t"                                                                                         # 没有输出
sudo env -i ARRIS_DATA_DIR="$t" 包/arris init; echo "退出码 $?"                                        # 0
sudo env -i ARRIS_DATA_DIR="$t" 包/arris db-check; echo "退出码 $?"                                    # 0，输出以 ok 开头
sudo python3 -c "import sqlite3,sys; c=sqlite3.connect(sys.argv[1]); c.execute('create table t(x)'); c.execute('pragma user_version=1'); c.commit()" "$t/other.db"
sudo env -i ARRIS_DATA_DIR="$t" 包/arris db-check --db "$t/other.db"; echo "退出码 $?"                 # 3
sudo rm -r "$t"
```

`serve` 那一条没有退出、开始监听：这个包的程序还没实现约定，按 Ctrl-C，不要用这个包。没有 `python3` 的，倒数第三、二条跳过。

第 3 步（你的电脑；平台只听本机，8000 端口从外面本来就连不上，防火墙在时连接会一直等到超时，没有防火墙时马上被拒绝）：

```bash
curl -s --max-time 5 -o /dev/null http://203.0.113.10:8000/; echo "退出码 $?"
```

测之前、之后各在服务器上看一次被默认拒绝的包数（模板的 input 链最后一条是 `counter comment "policy-drop"`）：

```bash
sudo nft list chain inet arris input | grep policy-drop
```

`退出码 28` 且后一次的 `packets` 比前一次多，说明包到了服务器、被这张表挡住。`退出码 7`（马上被拒绝）：防火墙没在挡，回第 5 节；
没变而 curl 也超时，说明包在云安全组那一层就被挡了，这次不算数（安全组临时放开 8000 再测，测完关上）。

第 5 步的命令（你的电脑的 Git Bash 或终端；第二条在 A 网络上运行）：

```bash
curl -sS -o /dev/null -w '%{http_code}\n' -X POST https://arris.example.com/api/auth/login \
  -H 'Content-Type: application/json' -H 'X-Forwarded-For: 198.51.100.77' \
  -d '{"username":"probe","password":"wrong-password-123"}'

for i in $(seq 1 21); do
  curl -sS -o /dev/null -w '%{http_code} ' -X POST https://arris.example.com/api/auth/login \
    -H 'Content-Type: application/json' -d "{\"username\":\"probe$i\",\"password\":\"wrong-password-123\"}"
done; echo
```

（同一个来访地址 15 分钟内失败 20 次之后，下一次请求才回答 429。）

第 6、7 步的命令（服务器）：

```bash
sudo journalctl -u arris -u caddy --since today --no-pager | grep -iE 'denied|not permitted'
sudo journalctl -u caddy --since "6 days ago" --no-pager | grep -iE 'renew|obtained'
```

## 16. 文件都在哪

**服务器**

| 路径 | 内容 |
|---|---|
| `/root/arris-pkg.*/` | 每次解开的发布包（root 私有） |
| `/opt/arris/releases/版本/` | 各个版本的程序和部署文件（归 root）；`/opt/arris/current` 指向正在用的那个 |
| `/opt/arris/releases/版本/clients/` | 成员下载的命令行工具 `arrisctl`（四个系统）和 `SHA256SUMS`、`VERSION`（root、644，11.5）；旧版本没有 |
| `/etc/arris/arris.env` | 平台的设置和**服务器密钥**（600）。写法：一行一个「名字=值」，值不加引号 |
| `/etc/arris/install.conf` | 上次安装的接法（`MODE`）、参数和结果（`upgrade`、`verify` 用；`STATE` 见 8.3） |
| `/etc/arris/db-maintenance` | 维护门禁：`restore-db` 换库没做完（或者 `--no-start` 在等下一步）。在的时候服务起不来 |
| `/etc/arris/first-install` | 首次安装进行中的记录（装好后删掉） |
| `/etc/arris/.caddy-loaded` | Caddy 上一次按哪份配置启动成功（摘要） |
| `/etc/arris/health.conf`、`alert.env`、`backup.env` | 健康检查的设置（安装脚本生成）、告警地址、标题前缀和阈值（600）、备份设置 |
| `/etc/arris/update.env` | 自动更新的设置和读仓库的**令牌**（600，11.4） |
| `/etc/arris/update-hold` | 自动更新的暂停标记：在的时候不升级 |
| `/var/lib/arris-update/` | 自动更新：`status.json` 上一次的结果（别人可读）、失败名单、`downloads/` 下载解开的包（root 私有，留最近 3 个） |
| `/var/lib/arris/arris.db` | 数据库；`backups/` 每日备份（`arris-*`）、升级前备份（`pre-upgrade-*`、`pre-migrate-*`）、`.partial-*` 没做完或没通过检查的残片（一天后删）；`replaced-时间/` 恢复时换下来的库；`restore-incoming.*/` 恢复时复制进来的备份 |
| `/var/lib/arris/uploads/` | 成员上传、等待审批的组件文件（不进备份，10.3） |
| `/run/arris-db.lock` | 安装、升级、恢复、每日备份、arris-cli 共用的锁 |
| `/usr/local/bin/arris-cli` | 维护命令：以平台的身份、带着 `arris.env` 运行 `arris`（`sudo arris-cli user list`） |
| `/etc/caddy/Caddyfile` | Caddy 配置（安装脚本生成，重新安装会覆盖）；证书和 ACME 账户在 `/var/lib/caddy/` |
| `/etc/systemd/system/caddy.service.d/` | Caddy 的加固设置（叠加在官方包的单元上） |
| `/etc/nftables.d/arris.nft` | 防火墙（`/etc/nftables.conf` 里 include 它） |
| `/root/nft-before.*/` | 改防火墙前的留底和撤销文件（第 5 节） |
| `/etc/ssh/sshd_config.d/00-arris-hardening.conf` | SSH 加固（第 6 节，人工维护） |
| systemd 单元 | `arris.service`、`arris-backup.timer`、`arris-health.timer`、`caddy.service`、`nftables.service`；启用了自动更新的还有 `arris-update.service`、`arris-update.timer`（`setup-update.sh` 装，安装脚本不管） |

中转接法另外有的文件（中转上的、平台机器上隧道和 BBR 的）见 [RELAY.md](RELAY.md)。
