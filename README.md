# 团队组件管理与收益分成平台

给网易我的世界（基岩版）开发团队用的后台：管理团队名下的组件，按约定的比例算出每个人该分多少。平台部署在你们自己的机器上，填好团队名称和图标，用起来就是你们自己的平台。

整个平台是一个程序加一个 SQLite 数据库文件。程序用 Go 写，前端也打包在里面，程序名叫 `arris`。可以装在服务器上给整个团队用，也可以先在自己电脑上跑起来试试。

- [能做什么](#能做什么)
- [本机运行](#本机运行)：先试一试，或者只在局域网里用
- [服务器部署](#服务器部署)：团队正式使用时推荐
- [开始用](#开始用)
- [升级](#升级)
- [备份与恢复](#备份与恢复)
- [从源码构建](#从源码构建)
- [声明](#声明)
- [许可证](#许可证)

## 能做什么

| 模块 | 内容 |
|---|---|
| 网易账号 | 托管多个网易开发者账号，可以导入 Cookie，也可以用邮箱和密码登录。保存了密码的账号，登录失效后会自动重新登录。登录失效或检查出错时会提醒。 |
| 组件和流水 | 账号下的作品自动变成组件，手机版、电脑版的上架状态都看得到。每天的订单和钻石定时拉取，拉取计划可以按组件调。缺失和有争议的流水会被检查出来。 |
| 结算 | 结算期、带生效日期的分成比例、扣除项（税费、共有成本、组件成本）。算出并定格每个人的应得，读取网易结算单，做收益预估。 |
| 打款 | 打款记录、结余、年终结算。 |
| 上传和作品操作 | 成员上传新作品或更新已有作品，管理员审批后发往网易。提审、撤回、上架、预约上架、自测、改价、删除、挂到主包，都能在平台上做。 |
| 通知 | 支持飞书群机器人和 QQ 官方机器人。在 QQ 群里 @机器人 可以查流水、排行、作品状态和待处理事项，也有指令面板；说法对不上指令时，可以交给 OpenAI 兼容的模型服务（比如 DeepSeek）识别。可以设安静时段和每日汇总。会发通知的事有：账号失效、审核结果、新的结算单、待审批的提交、网易站内消息。 |
| 账号和安全 | 权限节点和角色，双因素身份认证（身份验证器应用加恢复码），敏感操作前再确认一次身份，审计日志。 |
| 成员工具 | 命令行工具 `arrisctl`，用来准备资料、上传文件、提交审批、查流水。它自带 MCP 服务，Claude、Codex、Gemini、VS Code 这些 AI 工具可以直接用。 |

## 本机运行

想先试一试，或者只在局域网里用，可以在自己电脑上运行。安装包在公开仓库 [lovelyXiaoQi/addon-revenue-manager](https://github.com/lovelyXiaoQi/addon-revenue-manager/releases) 的 Releases 页面；用自己 fork 的仓库的，到那个仓库的 Releases 下载。

| 系统 | 下载 | 运行 |
|---|---|---|
| Windows（x64） | `arris-版本-windows-amd64.zip` | 解压后双击 `启动.bat` |
| macOS（Apple 芯片） | `arris-版本-darwin-arm64.tar.gz` | 在终端里运行 `./arris local`，见下文 |
| Linux（x86-64） | `arris-版本-linux-amd64.tar.gz`，和服务器用的是同一个包 | 在终端里运行 `./arris local`，见下文 |

Intel 芯片的 Mac 没有本机运行用的包。

程序都没有做代码签名，第一次运行时会被系统拦下：

- Windows：解压之前先在 zip 上点右键 → 属性，勾上「解除锁定」，解出来的文件就不会带"来自网络"的标记。要是还弹出 SmartScreen（"Windows 已保护你的电脑"），点「更多信息」→「仍要运行」。开着「智能应用控制」的 Windows 11 会直接拦下未签名的程序，没法单独放行。
- macOS：在终端里去掉隔离标记再运行。Safari 可能已经把包自动解开成了文件夹，那样就跳过 `tar` 那一行。

  ```bash
  cd ~/Downloads
  tar -xzf arris-版本-darwin-arm64.tar.gz
  cd arris-版本-darwin-arm64
  xattr -d com.apple.quarantine arris
  ./arris local
  ```

  没去掉标记的话，系统会提示无法验证开发者，或者无法验证它是否包含恶意软件。这时也可以到「系统设置 → 隐私与安全性」，在最下面点「仍要打开」。
- Linux：

  ```bash
  tar -xzf arris-版本-linux-amd64.tar.gz
  ./arris-版本/arris local --dir ~/arris-data
  ```

  解出来的目录名带着版本号，所以用 `--dir` 把数据目录放在固定的位置，以后换版本还能接着用。

### 第一次运行

第一次运行会建好数据目录、服务器密钥、数据库和管理员 `admin`，控制台上打印：

```text
已生成服务器密钥：…/arris-data/secret.key
已建库：…/arris-data/arris.db（结构版本 …）
已创建管理员 admin

账号 admin 的临时密码（只显示这一次，首次登录后必须修改）：

    ……

arris 版本 在运行（Ctrl+C 停止）

  访问地址    http://127.0.0.1:8000
  数据目录    …/arris-data
  服务器密钥  …/arris-data/secret.key

密钥和库要一起备份：密钥丢了，加密存的数据（网易登录、通知渠道的凭据）就解不开了。
```

用浏览器打开 `http://127.0.0.1:8000`，拿 `admin` 和临时密码登录，接着按顺序做三件事：设置新密码；设置双因素身份认证，用身份验证器应用扫码，并保存好恢复码；填写团队信息，团队名称最多 20 个字，图标可以不传，要传的话用 PNG 或 JPEG，不超过 1 MiB。团队信息以后在「系统 → 团队信息」里改，界面的主色也在那里挑。

之后每次运行都用同一个数据目录，不会再建管理员。要停下来就按 Ctrl+C。

### 数据目录

数据目录默认是程序旁边的 `arris-data`，可以用 `--dir` 换个地方。里面有数据库 `arris.db`、服务器密钥 `secret.key`，还有成员上传的文件。

备份时先按 Ctrl+C 停掉程序，再把整个目录复制到别处。密钥文件要和数据库一起备份。反过来，谁拿到这份备份就能解开里面所有的凭据，所以要像密码一样保管。

同一个数据目录同时只能开一个 `arris local`。再开一个的话，它会提示「这个数据目录已经有一个 arris local 在用」，然后退出。

在 Windows 上，第一次运行时新建的数据目录和里面的文件，只有当前用户和 SYSTEM 能访问。用 `--dir` 指向已有目录时，目录的访问权限保持原样（`secret.key` 照样会收紧），这种情况下最好把目录放在自己的用户目录下。

### 丢了临时密码、换了手机、被锁住

临时密码丢了、换了手机，或者密码输错太多次被锁住，都可以这样处理：先按 Ctrl+C 停掉程序，然后在程序所在的目录里运行下面的命令。Windows 上把 `arris` 写成 `.\arris.exe`，macOS 和 Linux 上写成 `./arris`；数据目录不在默认位置的，加上 `--dir 数据目录`。

```text
arris local user reset-password admin    生成新的临时密码（只显示一次），原来的登录全部失效
arris local user reset-totp admin        清掉双因素身份认证，下次登录重新设置
arris local user unlock admin            解除登录锁定和登录限速
```

### 选项

```text
arris local [--dir 数据目录] [--listen 地址:端口] [--lan]
```

- 默认只监听 `127.0.0.1:8000`，只有这台电脑能打开。端口被占用的话换一个，比如 `--listen 127.0.0.1:9000`。
- 加上 `--lan` 就监听 `0.0.0.0:8000`，局域网里的其他电脑用控制台打印的 `http://局域网IP:8000` 打开。Windows 上要在解压出来的目录里打开终端，运行 `.\arris.exe local --lan`。这是明文 HTTP，同一个网络里的人看得到登录密码和会话，只在信得过的网络里用。另外，成员的 `arrisctl` 连不了局域网的 `http://` 地址，它只接受 `https://` 和本机的 `http://127.0.0.1`。
- 只接受指向本机的地址：IP、`localhost`、这台电脑的主机名（可以加 `.local`）。用别的域名指过来的请求会收到 421。
- 不加 `--lan` 时，`--listen` 只能填本机地址（`127.x.x.x`、`::1`、`localhost`）。

本机运行没有自动备份、自动更新和健康检查告警。程序关着的时候不拉取流水，也不发通知；发出去的通知里不带平台的链接。

## 服务器部署

准备一台有公网 IP 的 Linux 服务器，平台和 Caddy 都装在上面。Caddy 负责自动签证书、处理 HTTPS，成员直接用浏览器访问。下面是主要步骤，每一步怎么检查、失败了怎么办、上线前要过的验证清单，都在[部署手册](deploy/README.md)里。平台所在的机器没有公网 IP、要借一台公网服务器中转的，看 [deploy/RELAY.md](deploy/RELAY.md)。

### 准备

- 服务器：Debian 12、Debian 13 或 Ubuntu 24.04，x86-64；固定的公网 IPv4；1–2 GB 内存，20 GB 以上磁盘；一个能用 sudo 的普通账号，不要用 root。
- 云服务器的安全组放行入站的 TCP 80 和 443；SSH 只对你自己的 IP 开放。
- 域名可有可无。不用域名，证书就直接签给公网 IP，有效期 160 小时，会自动续期。用域名的话，在 DNS 里加一条指向服务器的 A 记录。
- 服务器在中国内地的，要注意备案。用域名必须先给域名做 ICP 备案，没备案的域名会被云服务商拦截，证书也签不下来。证书签给公网 IP 不会被这种按域名的检测拦下，但只用 IP 对外提供网站服务要不要备案，各家服务商说法不一样（手册第 7 节），以服务商和当地通信管理局的要求为准。服务器在中国内地以外（包括中国香港）不需要备案。
- 一个飞书群机器人，用来收健康告警；一个密码管理器。

### 1. 安装基础软件和 Caddy

在服务器上运行。系统源里的 caddy 太旧，要用 Caddy 官方的源，版本至少 2.11.1：

```bash
sudo apt update
sudo apt install -y nftables curl openssl ca-certificates iproute2 unattended-upgrades perl
sudo apt install -y debian-keyring debian-archive-keyring apt-transport-https curl gnupg
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | sudo gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' | sudo tee /etc/apt/sources.list.d/caddy-stable.list
sudo chmod o+r /usr/share/keyrings/caddy-stable-archive-keyring.gpg
sudo chmod o+r /etc/apt/sources.list.d/caddy-stable.list
sudo apt update
sudo apt install -y caddy
sudo systemctl stop caddy
caddy version                                          # v2.11.1 或更新，不带 -beta、-rc
```

### 2. 下载发布包、核对、解开

从 Releases 下载 `arris-版本-linux-amd64.tar.gz` 和 `arris-版本-linux-amd64.tar.gz.sha256`，在你的电脑上把包传到服务器：

```bash
scp -P 22 arris-版本-linux-amd64.tar.gz 用户名@203.0.113.10:
```

到服务器上，把包放进一个新建的、只有 root 能访问的目录。部署脚本只认路径上每一级都归 root 的包。

```bash
d=$(sudo mktemp -d /root/arris-pkg.XXXXXX) && echo "$d"
sudo install -m 600 -o root -g root ~/arris-版本-linux-amd64.tar.gz "$d"/ && rm ~/arris-版本-linux-amd64.tar.gz
sudo sha256sum "$d"/arris-版本-linux-amd64.tar.gz
```

输出的 64 个字符，要和发布说明里 `SHA-256` 那一行、`.sha256` 文件里的那一串完全一样，才往下走：

```bash
sudo tar -xzf "$d"/arris-版本-linux-amd64.tar.gz -C "$d" --no-same-owner; echo "退出码 $?"
```

看到 `退出码 0` 就解开了。下面命令里的 `包`，指的就是 `"$d"/arris-版本` 这个目录。

### 3. 防火墙

模板 `包/deploy/direct/nftables.conf` 只放行 SSH、TCP 80 和 HTTPS 端口，其余一律拒绝。没有这张表，安装脚本不会往下装。先让规则在运行中生效，从一个新的 SSH 连接确认还能登进去，再写进开机配置。服务器上原本就有防火墙规则的，照手册第 5 节的完整步骤做，那里有留底和撤销的办法。

```bash
b=$(sudo mktemp -d /root/nft-before.XXXXXX) && echo "$b"
sudo install -m 600 包/deploy/direct/nftables.conf "$b/candidate.nft"
sudoedit "$b/candidate.nft"                            # 改开头三行 define：SSH 端口、允许连 SSH 的来源、HTTPS 端口
sudo nft -c -f "$b/candidate.nft"; echo "退出码 $?"
sudo nft -f "$b/candidate.nft"; echo "退出码 $?"
```

别关原来的窗口。在你的电脑上另开一个终端，运行 `ssh -p 22 用户名@203.0.113.10`，登进去以后 `sudo true` 能成功就没问题。登不上的话，回到原来的窗口运行 `sudo nft delete table inet arris` 撤掉。确认没问题后写进开机配置；启用之前先用 `sudo less /etc/nftables.conf` 看一遍，确认里面没有挡住 SSH 的规则：

```bash
sudo install -d -m 755 /etc/nftables.d
sudo install -m 644 "$b/candidate.nft" /etc/nftables.d/arris.nft
grep -qxF 'include "/etc/nftables.d/arris.nft"' /etc/nftables.conf || echo 'include "/etc/nftables.d/arris.nft"' | sudo tee -a /etc/nftables.conf
sudo nft -c -f /etc/nftables.conf; echo "退出码 $?"
sudo systemctl enable nftables; echo "退出码 $?"
```

### 4. 安装

Let's Encrypt 的正式环境对同一个域名或 IP 七天内最多签 5 张证书，所以先用测试环境跑通，再换正式证书。证书签给 IP 的，把命令里的域名换成 IP；HTTPS 端口不是 443 的，在命令最后加上端口。

```bash
sudo ACME_STAGING=1 bash 包/deploy/install.sh direct arris.example.com; echo "退出码 $?"     # 测试证书：退出码 4
sudo bash 包/deploy/install.sh direct arris.example.com; echo "退出码 $?"                    # 正式证书：退出码 0
```

没有事先准备服务器密钥的，安装脚本会自己生成一把。装好后照手册 8.4 节把它存进密码管理器，别和数据库备份放在一起。

### 5. 第一个管理员

在只有你自己看得到的终端里运行。`read -rs` 那里粘贴密码管理器生成的密码，至少 12 位：

```bash
read -rs p && printf '%s\n' "$p" | sudo arris-cli user create 用户名 --role admin --password-stdin; echo "退出码 $?"; unset p
```

然后用浏览器打开 `https://arris.example.com/` 登录，先设置双因素身份认证，再填团队信息。

### 6. 健康告警

编辑 `/etc/arris/alert.env`：`FEISHU_WEBHOOK` 填飞书群机器人的地址，机器人开了签名校验的再填 `FEISHU_SECRET`；`ALERT_TITLE` 填团队名称。告警标题的格式是「ALERT_TITLE｜事由」，所以机器人设了自定义关键词的话，`ALERT_TITLE` 里要包含这个关键词；不填就是 `Arris`。填好以后发一条测试告警：

```bash
sudoedit /etc/arris/alert.env
sudo chmod 600 /etc/arris/alert.env
sudo /opt/arris/current/deploy/vm/arris-health.sh --test
```

装好以后，数据库每天自动备份，健康检查每 5 分钟跑一次，查平台、公网访问、证书、备份和磁盘。让成员开始用之前，照手册第 15 节把验证清单过一遍。

## 开始用

| 做什么 | 在哪 | 怎么做 |
|---|---|---|
| 添加网易账号 | 系统 → 网易账号 →「新建账号」 | 在账号卡片上选「导入 Cookie」或「邮箱密码登录」，网易要求时会弹出安全验证。登录后，作品会自动出现在「数据 → 组件」里，开始定时拉取；拉取时间在「系统 → 拉取计划」里调。 |
| 成员和账号 | 账目 → 成员 →「新建成员」；系统 → 账号与角色 | 分成和打款都按成员算。成员要登录的，在「账号与角色」里建账号，选好「绑定的成员」和角色。临时密码只显示一次。 |
| 分成比例 | 数据 → 组件 → 选一个组件 →「分成」 | 点「设置分成比例」，填每个人的比例和生效日期。每一期按结算日当天生效的那一套比例来算。 |
| 结算期 | 账目 → 结算期 →「新建结算期」 | 填起止日期和结算日。到账、扣除项、计算分成都在结算期里做；打款在「账目 → 打款记录」，年终结算在「账目 → 年终结算」。 |
| 通知渠道 | 系统 → 通知设置 →「渠道」 | 「新建渠道」选飞书群机器人，填 Webhook 地址，机器人开了签名校验的再填签名密钥。QQ 机器人要先在下面的「QQ 机器人」里填 AppID、AppSecret，在目标群里 @机器人 发确认码，再新建 QQ 渠道。安静时段和每日汇总在「发送计划」里设。 |
| 模糊指令识别 | 系统 → 通知设置 →「渠道」→ QQ 机器人下面的「模糊指令识别」 | 填服务地址（点「DeepSeek」会自动填好）、API 密钥和模型 ID，测试连接通过后启用。群里的说法认不出是哪条指令时，交给模型判断。模型只管识别意图，它写的文字不会发到群里。 |
| 成员绑定 QQ | 设置 · 工具 →「QQ 绑定」 | 点「生成绑定码」，5 分钟内在群里 @机器人 发 `绑定 码`。绑定以后，群里的查询按这个人的权限回答，回复里不带金额。 |
| 成员装 arrisctl | 设置 · 工具 →「命令行工具」 | 下载自己系统的那个文件，核对页面上的 SHA-256，然后在「访问令牌」里建一个令牌。运行 `arrisctl login --url https://arris.example.com`，粘贴令牌。`arrisctl mcp config claude`（或 `codex`、`gemini`、`vscode`）会打印登记 MCP 的命令，`arrisctl skill install` 会装上给 AI 看的技能说明。 |

## 升级

- 本机运行：按 Ctrl+C 停掉，先把数据目录复制一份留底，再用新版本的程序覆盖旧的，`arris-data` 留在原处不动；也可以用新程序加 `--dir` 指到原来的数据目录。新版本第一次启动时会自动升级数据库结构，升级以后旧版本的程序就打不开这个库了。
- 服务器：照上面第 2 步取得新版本的包，传上去、核对、解开，然后运行：

  ```bash
  sudo bash 包/deploy/install.sh upgrade; echo "退出码 $?"
  ```

  它沿用上次的接法和参数换上新版本，升级前会自动备份数据库，失败时自动回到旧版本（手册第 11 节）。
- 自动更新：服务器大约每 5 分钟查一次 GitHub 上最新的正式发布，有新版本就自己升级。可以直接用公开仓库 `lovelyXiaoQi/addon-revenue-manager` 的发布（`REPO=lovelyXiaoQi/addon-revenue-manager`），也可以用你们自己 fork 的仓库：推 `v` 开头的标签时，仓库自带的流水线会出包、发布（手册 11.4 节）。更新程序要一个 `github_pat_` 开头的 GitHub 细粒度令牌，仓库公开也一样要，配法见 [deploy/AUTO-UPDATE.md](deploy/AUTO-UPDATE.md)。

## 备份与恢复

- 服务器：每日备份和异地备份的钩子见手册第 10 节；从备份恢复、换一台服务器恢复、恢复演练见手册第 12 节。
- 服务器密钥和数据库要成对保管，但分开存放，见手册 1.2 节。
- 本机运行：见上面的[数据目录](#数据目录)。

## 从源码构建

需要 Go（版本以 `go.mod` 为准，现在是 1.27.4）、Node 24（带 npm）、git、GNU tar、gzip 和 sha256sum。在 Linux 或 Windows 的 Git Bash 里，提交好改动以后，在仓库根目录运行：

```bash
bash scripts/release.sh
```

它从当前提交出包，放在 `release/arris-版本/` 下：服务器用的 `arris-版本-linux-amd64.tar.gz`，里面带着成员用的四个系统的 `arrisctl`；本机运行用的 `arris-版本-windows-amd64.zip` 和 `arris-版本-darwin-arm64.tar.gz`。每个包各附一份 `.sha256`。三个包里都有 `LICENSE`、`NOTICE` 和 `THIRD_PARTY_NOTICES.txt`，最后这个是编进程序的第三方依赖的许可证，出包时离线生成。

版本号是"提交日期-提交号"，提交上打了标签的，前面再加上标签。同一个提交、同一套工具链，出的包逐字节相同。

在 Windows 上要把 Go 放在仓库的 `.tools/go` 下。`scripts/env.sh` 默认用国内的 Go 模块代理，在别处构建可以先设好 `GOPROXY`。开发约定见 [CONTRIBUTING.md](CONTRIBUTING.md)。

推到 GitHub 以后，`.github/workflows/ci.yml` 会在推 `main` 和提合并请求时跑检查；推 `v` 开头的标签时，`.github/workflows/release.yml` 出包并建正式发布。

## 声明

- 平台用的是网易我的世界开发者平台网页版的非官方协议，和网易没有任何关系，也没有得到网易的认可。
- 网易改版或者改接口以后，部分功能可能会失效，要等平台跟着改。
- 托管网易账号、通过平台登录和操作作品，风险由使用者自己承担。

## 许可证

本项目按 [GNU Affero 通用公共许可证第 3 版（AGPL-3.0）](LICENSE) 发布，不提供任何担保。

- 可以自由使用、修改、部署，包括在团队内部用。
- 把程序发给别人（包括发布包）时，要附上这份许可证，并提供对应的完整源代码。
- 改过的版本通过网络给别人用（包括给团队成员用），也要让这些用户拿得到改过以后的源代码。

参考实现的致谢和它们的许可证见 [NOTICE](NOTICE)。编进程序的第三方依赖（Go 模块和前端的 npm 包），许可证在每个发布包的 `THIRD_PARTY_NOTICES.txt` 里。
