# Arris 组件管理平台

给网易我的世界（基岩版）开发团队用的组件管理和收益分成平台，自己部署。填上团队名称和图标，就是你们自己的平台。

一个程序（Go 编译，前端也在里面）加一个 SQLite 数据库文件：装在一台服务器上给整个团队用，或者在自己的电脑上运行。

- [能做什么](#能做什么)
- [本机运行](#本机运行)（试用，或者只在局域网里用）
- [服务器部署](#服务器部署)（团队正式用，推荐）
- [开始用](#开始用)
- [升级](#升级)
- [备份与恢复](#备份与恢复)
- [从源码构建](#从源码构建)
- [声明](#声明)
- [许可证](#许可证)

## 能做什么

| 模块 | 内容 |
|---|---|
| 网易账号 | 托管多个网易开发者账号：导入 Cookie，或者邮箱 + 密码登录（保存了密码的，登录失效时自动重新登录）；登录失效、检查出错时提醒 |
| 组件和流水 | 账号下的作品自动成为组件，带手机版、电脑版的上架状态；定时拉取每天的订单和钻石，拉取计划按组件调；检查缺失和有争议的流水 |
| 结算 | 结算期；带生效日期的分成比例；扣除项（税费、共有成本、组件成本）；计算并定格每人应得；读网易结算单；收益预估 |
| 打款 | 打款记录、结余、年终结算 |
| 上传和作品操作 | 成员上传组件（新作品，或更新已有的作品），管理员审批，发往网易；提审、撤回、上架、预约上架、自测、改价、删除、挂到主包 |
| 通知 | 飞书群机器人；QQ 官方机器人：群里 @机器人 查流水、排行、作品状态、待处理事项，指令面板，模糊指令识别（接 OpenAI 兼容的模型服务，例如 DeepSeek）；安静时段、每日汇总；通知内容包括账号失效、审核结果、新的结算单、待审批的提交、网易站内消息 |
| 账号和安全 | 权限节点和角色；双因素身份认证（身份验证器应用、恢复码）；敏感操作前的身份确认；审计日志 |
| 成员工具 | 命令行 `arrisctl`：准备资料、传文件、提交审批、查流水；带 MCP 服务，给 AI 工具（Claude、Codex、Gemini、VS Code）用 |

## 本机运行

适合先试一试，或者只在局域网里用。从公开仓库 [lovelyXiaoQi/addon-revenue-manager](https://github.com/lovelyXiaoQi/addon-revenue-manager/releases) 的 Releases 页面下载
（用自己 fork 的仓库的，从那个仓库的 Releases 下载）：

| 系统 | 下载 | 运行 |
|---|---|---|
| Windows（x64） | `arris-版本-windows-amd64.zip` | 解压，双击里面的 `启动.bat` |
| macOS（Apple 芯片） | `arris-版本-darwin-arm64.tar.gz` | 终端里运行 `./arris local`（见下） |
| Linux（x86-64） | `arris-版本-linux-amd64.tar.gz`（服务器用的那个包） | 终端里运行 `./arris local`（见下） |

Intel 芯片的 Mac 没有本机运行用的包。程序都没有代码签名，第一次运行会被系统拦下：

- **Windows**：解压之前右键 zip → 属性 → 勾「解除锁定」，解出来的文件就不带"来自网络"的标记。还是被 SmartScreen 拦下
  （"Windows 已保护你的电脑"）：点「更多信息」→「仍要运行」。开着「智能应用控制」（Windows 11）的电脑会直接拦下未签名的程序，
  不能单独放行。
- **macOS**：在终端里去掉隔离标记再运行（Safari 可能已经把包自动解开成文件夹，那样跳过 `tar` 那一行）：

  ```bash
  cd ~/Downloads
  tar -xzf arris-版本-darwin-arm64.tar.gz
  cd arris-版本-darwin-arm64
  xattr -d com.apple.quarantine arris
  ./arris local
  ```

  没去掉标记时系统会说无法验证开发者，或者无法验证它是否包含恶意软件：也可以在「系统设置 → 隐私与安全性」最下面点「仍要打开」。
- **Linux**：

  ```bash
  tar -xzf arris-版本-linux-amd64.tar.gz
  ./arris-版本/arris local --dir ~/arris-data
  ```

  包的目录名带着版本号，所以数据目录用 `--dir` 放到固定的位置，换版本时接着用。

**第一次运行**：建数据目录、服务器密钥、数据库和管理员 `admin`，控制台打印：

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

浏览器打开 `http://127.0.0.1:8000`，用 `admin` 和临时密码登录，依次：设置新密码 → 设置双因素身份认证（用身份验证器应用扫码，保存恢复码）→
团队信息（团队名称最多 20 个字；图标可选，PNG 或 JPEG，不超过 1 MiB；以后在「系统 → 团队信息」里改，那里还能挑界面的主色）。
之后每次运行都用同一个数据目录，不再建管理员。按 Ctrl+C 停止。

**数据目录**：默认是程序旁边的 `arris-data`（`--dir` 可以换），里面有数据库 `arris.db`、服务器密钥 `secret.key` 和成员上传的文件。
备份：先按 Ctrl+C 停掉，把整个目录复制到别处。密钥文件和库要一起备份；这份备份拿到手就能解开全部凭据，像密码一样保管。
同一个数据目录同时只能开一个 `arris local`：再开一个会说「这个数据目录已经有一个 arris local 在用」，然后退出。
Windows 上第一次运行建数据目录时，目录和里面的文件只给当前用户和 SYSTEM 访问；`--dir` 指到已有的目录时，目录的访问权限照原样
（`secret.key` 照样收紧），这时把它放在自己的用户目录下。

**丢了临时密码、换了手机、输错密码被锁住**：先按 Ctrl+C 停掉，在程序所在的目录里运行下面的命令（Windows 写 `.\arris.exe`，
macOS、Linux 写 `./arris`；数据目录不在默认位置的加 `--dir 数据目录`）：

```text
arris local user reset-password admin    生成新的临时密码（只显示一次），原来的登录全部失效
arris local user reset-totp admin        清掉双因素身份认证，下次登录重新设置
arris local user unlock admin            解除登录锁定和登录限速
```

**选项**：

```text
arris local [--dir 数据目录] [--listen 地址:端口] [--lan]
```

- 默认只听 `127.0.0.1:8000`，只有这台电脑能打开。端口被占用时换一个：`--listen 127.0.0.1:9000`。
- `--lan`：听 `0.0.0.0:8000`，局域网里的其他电脑用控制台打印的 `http://局域网IP:8000` 打开（Windows 在解压出来的目录里打开终端运行
  `.\arris.exe local --lan`）。**明文 HTTP**：同一网络里的人看得到登录密码和会话，只在信得过的网络里用。
  成员的 `arrisctl` 连不了局域网的 `http://` 地址（它只接受 `https://`，和本机的 `http://127.0.0.1`）。
- 只认本机的地址：用 IP、`localhost` 或这台电脑的主机名（也可以加 `.local`）打开；别的域名指过来的请求回 421。
- 不加 `--lan` 时 `--listen` 只能是本机地址（`127.x.x.x`、`::1`、`localhost`）。

**本机运行没有的**：自动备份、自动更新、健康检查告警。程序关着时不拉取流水、不发通知。通知里不带平台的链接。

## 服务器部署

一台有公网 IP 的 Linux 服务器，平台和 Caddy（自动签证书、解开 HTTPS）都装在上面，成员用浏览器直接访问。下面是主要步骤；
每一步的检查、失败时怎么办、上线前的验证清单在[部署手册](deploy/README.md)。平台所在的机器没有公网 IP、要经一台公网中转转发的，
见 [deploy/RELAY.md](deploy/RELAY.md)。

**要准备**：

- 服务器：Debian 12、Debian 13 或 Ubuntu 24.04，x86-64；固定的公网 IPv4；1–2 GB 内存、20 GB 以上磁盘；一个不是 root、能 sudo 的账号。
- 云服务器的安全组入站放行 TCP 80 和 443；SSH 只放行你自己的 IP。
- 域名可选：不用域名，证书直接签给公网 IP（160 小时，自动续期）。用域名的，DNS 里加一条 A 记录指向服务器。
  服务器在中国内地的：用域名要先给域名做 ICP 备案，没备案的域名会被云服务商拦截，证书也签不下来；签给公网 IP 的不会被这种按域名的
  检测拦下，但只用 IP 对外提供网站服务要不要备案，各服务商的说法不一样（手册第 7 节），以服务商和当地通信管理局的要求为准。
  服务器在中国内地以外（含中国香港）不需要备案。
- 一个飞书群机器人（健康告警用）、一个密码管理器。

**1. 装基础软件和 Caddy**（服务器；系统源里的 caddy 太旧，用 Caddy 官方的源，要 2.11.1 或更新）：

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

**2. 下载发布包、核对、解开**：从 Releases 下载 `arris-版本-linux-amd64.tar.gz` 和 `arris-版本-linux-amd64.tar.gz.sha256`，把包传到服务器（你的电脑）：

```bash
scp -P 22 arris-版本-linux-amd64.tar.gz 用户名@203.0.113.10:
```

服务器上解进一个新的 root 私有目录（部署脚本只认路径上每一级都归 root 的包）：

```bash
d=$(sudo mktemp -d /root/arris-pkg.XXXXXX) && echo "$d"
sudo install -m 600 -o root -g root ~/arris-版本-linux-amd64.tar.gz "$d"/ && rm ~/arris-版本-linux-amd64.tar.gz
sudo sha256sum "$d"/arris-版本-linux-amd64.tar.gz
```

输出的 64 个字符和发布说明里 `SHA-256` 那一行、`.sha256` 文件里的那一串都一字不差才继续，然后：

```bash
sudo tar -xzf "$d"/arris-版本-linux-amd64.tar.gz -C "$d" --no-same-owner; echo "退出码 $?"
```

`退出码 0` 后，`"$d"/arris-版本` 就是下面的`包`。

**3. 防火墙**：模板 `包/deploy/direct/nftables.conf` 只放行 SSH、TCP 80 和 HTTPS 端口，其余默认拒绝；没有这张表安装脚本拒绝安装。
先只在运行中加载，从一条新的 SSH 连接验证能登进去，才写进开机配置。服务器上原来就有防火墙规则的，照手册第 5 节带留底、撤销的完整步骤做。

```bash
b=$(sudo mktemp -d /root/nft-before.XXXXXX) && echo "$b"
sudo install -m 600 包/deploy/direct/nftables.conf "$b/candidate.nft"
sudoedit "$b/candidate.nft"                            # 改开头三行 define：SSH 端口、允许连 SSH 的来源、HTTPS 端口
sudo nft -c -f "$b/candidate.nft"; echo "退出码 $?"
sudo nft -f "$b/candidate.nft"; echo "退出码 $?"
```

原来的窗口不关，从你的电脑新开一个终端 `ssh -p 22 用户名@203.0.113.10`，登进去 `sudo true` 成功（登不上：回原来的窗口
`sudo nft delete table inet arris`）。然后写进开机配置（启用前 `sudo less /etc/nftables.conf` 读一遍，确认没有挡 SSH 的规则）：

```bash
sudo install -d -m 755 /etc/nftables.d
sudo install -m 644 "$b/candidate.nft" /etc/nftables.d/arris.nft
grep -qxF 'include "/etc/nftables.d/arris.nft"' /etc/nftables.conf || echo 'include "/etc/nftables.d/arris.nft"' | sudo tee -a /etc/nftables.conf
sudo nft -c -f /etc/nftables.conf; echo "退出码 $?"
sudo systemctl enable nftables; echo "退出码 $?"
```

**4. 安装**：先用 Let's Encrypt 的测试环境（正式环境同一个域名或 IP 七天最多签 5 张），通了再换正式证书。签给 IP 的把域名换成 IP；
HTTPS 端口不是 443 的在最后加上端口。

```bash
sudo ACME_STAGING=1 bash 包/deploy/install.sh direct arris.example.com; echo "退出码 $?"     # 测试证书：退出码 4
sudo bash 包/deploy/install.sh direct arris.example.com; echo "退出码 $?"                    # 正式证书：退出码 0
```

服务器密钥：没有事先放的，安装脚本自己生成一把，装完照手册 8.4 存进密码管理器，**不要**和数据库备份放在一起。

**5. 第一个管理员**（私人终端；`read -rs` 处粘贴密码管理器里生成的密码，至少 12 位）：

```bash
read -rs p && printf '%s\n' "$p" | sudo arris-cli user create 用户名 --role admin --password-stdin; echo "退出码 $?"; unset p
```

浏览器打开 `https://arris.example.com/` 登录：设置双因素身份认证 → 团队信息。

**6. 健康告警**：在 `/etc/arris/alert.env` 里填飞书群机器人的 `FEISHU_WEBHOOK`（开了签名校验的再填 `FEISHU_SECRET`），
`ALERT_TITLE` 填团队名称（告警标题是「ALERT_TITLE｜事由」，机器人用自定义关键词的要包含那个关键词；不填就是 `Arris`），然后试一次：

```bash
sudoedit /etc/arris/alert.env
sudo chmod 600 /etc/arris/alert.env
sudo /opt/arris/current/deploy/vm/arris-health.sh --test
```

装好之后每天自动备份数据库、每 5 分钟健康检查一次（平台、公网访问、证书、备份、磁盘）。让成员用之前，照手册第 15 节过一遍验证清单。

## 开始用

| 做什么 | 在哪 | 怎么做 |
|---|---|---|
| 添加网易账号 | 系统 → 网易账号 →「新建账号」 | 在账号卡片上「导入 Cookie」或「邮箱密码登录」（网易要求时弹出安全验证）。登录后作品自动出现在「数据 → 组件」，开始定时拉取；拉取的时间在「系统 → 拉取计划」 |
| 成员和账号 | 账目 → 成员 →「新建成员」；系统 → 账号与角色 | 分成、打款按成员算。成员要登录的，在「账号与角色」里建账号、选「绑定的成员」和角色（临时密码只显示一次） |
| 分成比例 | 数据 → 组件 → 选一个组件 →「分成」 | 「设置分成比例」：每人的比例和生效日期。一期按结算日那天生效的那一套算 |
| 结算期 | 账目 → 结算期 →「新建结算期」 | 起止和结算日。到账、扣除项、计算分成在结算期里做；打款在「账目 → 打款记录」，年终在「账目 → 年终结算」 |
| 通知渠道 | 系统 → 通知设置 →「渠道」 | 「新建渠道」选飞书群机器人，填 Webhook 地址（和签名密钥）。QQ 机器人：先在下面的「QQ 机器人」里填 AppID、AppSecret，在目标群里 @机器人 发确认码，再新建 QQ 渠道。安静时段、每日汇总在「发送计划」 |
| 模糊指令识别 | 系统 → 通知设置 →「渠道」→ QQ 机器人下面的「模糊指令识别」 | 填服务地址（点「DeepSeek」直接填好）、API 密钥、模型 ID，测试连接后启用。群里的说法认不出是哪条指令时，交给模型识别；模型只认意图，它写的文字不进群 |
| 成员绑定 QQ | 设置 · 工具 →「QQ 绑定」 | 「生成绑定码」，5 分钟内在群里 @机器人 发 `绑定 码`。绑定后群里查询按这个人的权限回答，回复里不带金额 |
| 成员装 arrisctl | 设置 · 工具 →「命令行工具」 | 下载自己系统的那个文件，核对页面上的 SHA-256；在「访问令牌」里建令牌；`arrisctl login --url https://arris.example.com` 后粘贴令牌；`arrisctl mcp config claude`（或 `codex`、`gemini`、`vscode`）打印登记 MCP 的命令；`arrisctl skill install` 装给 AI 看的技能说明 |

## 升级

- **本机运行**：按 Ctrl+C 停掉，先把数据目录复制一份，再用新版本的程序覆盖旧的（`arris-data` 留在原处），或者用新程序加 `--dir`
  指到原来的数据目录。新版本第一次启动时自动升级库的结构；升过以后旧版本的程序打不开这个库。
- **服务器**：取得新版本的包、传包、核对、解开（同上面第 2 步），然后：

  ```bash
  sudo bash 包/deploy/install.sh upgrade; echo "退出码 $?"
  ```

  按上次的接法和参数换成新版本，先自动备份数据库，失败时自动回到旧版本（手册第 11 节）。
- **自动更新**：服务器每 5 分钟左右查一次 GitHub 上最新的正式发布，比现在的新就自己升级。可以直接用公开仓库
  `lovelyXiaoQi/addon-revenue-manager` 的发布（`REPO=lovelyXiaoQi/addon-revenue-manager`），也可以用自己 fork 出来的仓库：推 `v` 开头的标签时仓库自带的流水线出包、发布（手册 11.4）。
  更新程序要一个 `github_pat_` 开头的 GitHub 细粒度令牌，仓库公开也要：见 [deploy/AUTO-UPDATE.md](deploy/AUTO-UPDATE.md)。

## 备份与恢复

- 服务器：每日备份、异地备份的钩子见手册第 10 节；从备份恢复、换一台服务器恢复、恢复演练见手册第 12 节。
- 服务器密钥和数据库要成对保管，分开存放：手册 1.2。
- 本机运行：见上面[本机运行](#本机运行)的"数据目录"。

## 从源码构建

要：Go（`go.mod` 写的版本，现在是 1.27.4）、Node 24（带 npm）、git、GNU tar、gzip、sha256sum。在 Linux 或 Windows 的 Git Bash 里，
提交好改动以后，仓库根目录下：

```bash
bash scripts/release.sh
```

它从当前提交出包，放在 `release/arris-版本/` 下：服务器用的 `arris-版本-linux-amd64.tar.gz`（带成员用的四个系统的 `arrisctl`）、
本机运行用的 `arris-版本-windows-amd64.zip`、`arris-版本-darwin-arm64.tar.gz`，各带一份 `.sha256`；三个包里都有 `LICENSE`、`NOTICE`
和 `THIRD_PARTY_NOTICES.txt`（编进程序的第三方依赖的许可证，出包时离线生成）。版本号是"提交日期-提交号"，
提交上有标签时前面加上标签；同一个提交、同一套工具链出的包逐字节相同。Windows 上要把 Go 放在仓库的 `.tools/go` 下；
`scripts/env.sh` 默认用国内的 Go 模块代理，在别处构建可以先设好 `GOPROXY`。开发约定在 [CONTRIBUTING.md](CONTRIBUTING.md)。

推到 GitHub 后，`.github/workflows/ci.yml` 在推 `main`、提合并请求时跑检查；推 `v` 开头的标签时 `.github/workflows/release.yml` 出包并建正式发布。

## 声明

- 平台用的是网易我的世界开发者平台网页版的非官方协议，和网易没有任何关系，也没有得到网易的认可。
- 网易改版、改接口时，部分功能可能失效，要等平台跟着改。
- 托管网易账号、经平台登录和操作作品的风险由使用者自己承担。

## 许可证

按 [GNU Affero 通用公共许可证第 3 版（AGPL-3.0）](LICENSE) 发布，不提供任何担保。

- 可以自由地使用、修改、部署，包括在团队里用。
- 把程序发给别人（包括发布包）时，要附上这份许可证，并提供对应的完整源代码。
- 改过的版本经网络给别人用（包括给团队成员用），也要让这些用户拿得到改过以后的源代码。

参考实现的致谢和它们的许可证见 [NOTICE](NOTICE)。编进程序的第三方依赖（Go 模块、前端的 npm 包），许可证在每个发布包的
`THIRD_PARTY_NOTICES.txt` 里。
