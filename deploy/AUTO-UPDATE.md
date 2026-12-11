# 自动更新

服务器上的 `arris-update.timer` 每 5 分钟左右到 GitHub 查一次一个仓库里最新的正式发布。比现在装的新、核对都通过，就照手册第 3、11 节的做法升级：
下载到 root 私有的目录 → 校验值和两个来源都对上 → 解开 → `install.sh upgrade`。手工升级的路一直可用（第 10 节）。
怎么发一个版本（打标签 → 流水线检查、出包、发布）见手册 11.4。

查哪个仓库，二选一：直接用公开仓库 `lovelyXiaoQi/addon-revenue-manager` 的正式发布；或者用自己 fork 出来的仓库，自己推标签发布（仓库自带的流水线出包）。

约定同[部署手册](README.md)：命令前写了在哪台机器上运行；`所有者/仓库名` 换成要用的仓库（公开仓库是 `lovelyXiaoQi/addon-revenue-manager`）；`echo "退出码 $?"` 和前一条命令一起运行。
下文的 `arris-update.sh` 指 `/opt/arris/current/deploy/vm/arris-update.sh`。

## 目录

1. [它怎么判断](#1-它怎么判断)
2. [前提](#2-前提)
3. [建令牌](#3-建令牌)
4. [放配置](#4-放配置)
5. [先试运行](#5-先试运行)
6. [启用](#6-启用)
7. [暂停、恢复](#7-暂停恢复)
8. [升级失败时](#8-升级失败时)
9. [换令牌](#9-换令牌)
10. [回到手工升级](#10-回到手工升级)
11. [状态文件](#11-状态文件)
12. [文件都在哪](#12-文件都在哪)

---

## 1. 它怎么判断

每次运行依次检查，哪一步不满足就停下、记下原因（第 11 节的结果代号），什么都不改：

| 步骤 | 不满足时 |
|---|---|
| root；拿到自己的锁（`/run/arris-update.lock`，和数据库锁不是一把）；`/etc/arris/update.env` 归 root、权限 600、带令牌 | `config_error`（另一个在运行时直接退出，不记） |
| 没有暂停（`/etc/arris/update-hold`） | `held` |
| 没有维护门禁（`/etc/arris/db-maintenance`） | `maintenance` |
| 平台装过（`/opt/arris/current/VERSION`） | `not_installed` |
| 查最新的正式发布。**每一次请求都带令牌**，没有令牌不运行 | 401、403：`auth_failed`；404 且看得到仓库：`no_release`，看不到：`auth_failed`；连不上、限流、5xx：`network_error`（连续 3 次起算问题） |
| 发布：不是草稿、预发布；标签是 `v` 加数字开头（如 `v1.0.0`）；资产里恰好一个 `arris-标签-日期-提交号-linux-amd64.tar.gz` 和它的 `.sha256`（本机运行用的 Windows、macOS 包不看）；包 1–100 MB；两个资产都有 GitHub 算的 `digest` | `release_invalid` |
| 版本和现在的不一样（同一个提交、只是版本号不同，也算一样） | `up_to_date` |
| 不在失败名单里 | `failed_before` |
| 只往前：标签指向的提交就是包名里的提交；GitHub 比较「现在的提交...新的提交」是 ahead | 落后、分叉：`not_ahead`；现在的提交在 GitHub 上找不到、版本号里没有提交号：`unknown_base` |
| 平台服务在运行（不把停着的服务升级、启动起来）；数据库锁空着（每日备份、arris-cli 没在用） | `service_inactive`、`db_busy`（下次再试） |
| 下载到 `/var/lib/arris-update/downloads/` 下新建的 root 私有目录；SHA-256 **同时**等于 GitHub 的 `digest` 和 `.sha256` 文件里的值 | `checksum_mismatch`（记进失败名单） |
| 包里只有 `arris-版本/` 下的普通文件和目录；解开（`--no-same-owner`）后 VERSION 对得上、有 `deploy/install.sh` | `package_invalid`（记进失败名单） |
| `bash 包/deploy/install.sh upgrade`（干净的环境：只带 PATH、LC_ALL） | 见第 8 节 |

**不做的**：往回装（落后的版本任何时候都不装）；自动重试失败过的版本；在暂停、维护门禁、服务停着时升级。

数字：每 5 分钟（再随机错开最多 1 分钟，开机 10 分钟后第一次）；连接 10 秒、每次接口请求 30 秒、每个资产下载 300 秒超时；
接口回答最多 20 MB；连续 3 次连不上算问题；交给过 install.sh 的下载目录留最近 3 个。

令牌只在 `/etc/arris/update.env` 和运行时 `/run` 下 root 私有的临时文件里：不在命令行参数、日志、状态文件里，不传给 install.sh 和平台。
资产下载时 GitHub 会跳转到存储的主机，令牌不会带过去。

## 2. 前提

- 平台已经是带自动更新的版本：`/opt/arris/current/deploy/vm/arris-update.sh` 在。不是的，先照手册 11.1 手工升级一次。
- 服务器能访问 GitHub（直连不通时第 4 步配代理）。
- perl 带 JSON::PP（解析 GitHub 的回答用）。云镜像常常只有 perl-base，没有这个模块，要装。**服务器**：

  ```bash
  sudo apt install -y perl
  perl -MJSON::PP -e 'print "ok\n"'
  ```

  看到 `ok`。手册 4.1 的软件清单里已经有 perl，照 4.1 装过的这一步只是核对。
- 发布由出包流水线建（推标签触发，手册 11.4），它保证了这几条：标签指向的提交在 `main` 上；在这个提交上运行 `scripts/release.sh`、
  拿得到标签，包名带上标签（`arris-v1.0.0-日期-提交号-linux-amd64.tar.gz`）；6 个文件（服务器的包和本机运行用的两个包，各带 `.sha256`）
  先挂在草稿上核对，再改成正式发布。
  标签要是 `v` 加数字开头（如 `v1.0.0`）：流水线对 `v` 开头的标签都会出包、发布，但别的写法（如 `vnext`）这里不装（`release_invalid`）。

## 3. 建令牌

**你的电脑的浏览器**：GitHub 右上角头像 → Settings → Developer settings → Personal access tokens → Fine-grained tokens → Generate new token。

| 项 | 选 |
|---|---|
| Token name | 例如 `arris-server-update` |
| Expiration | 能选不过期就选。只能设到期日的，选最长，把到期日记进日历，到期前按第 9 节换 |
| Resource owner | 用公开仓库 `lovelyXiaoQi/addon-revenue-manager` 的：你自己的账号。用自己 fork 的：那个仓库所在的账号或组织 |
| Repository access | 用公开仓库的：Public repositories（只读访问所有公开仓库，不用再选权限）。用自己 fork 的：Only select repositories，只选这一个仓库 |
| Repository permissions | 只选了一个仓库时：**Contents：Read-only**（Metadata：Read-only 会自动带上）。别的一律不给 |

更新程序的每一次请求都带令牌，`update.env` 里没有令牌就不运行（`config_error`），也只认 `github_pat_` 开头的细粒度令牌：仓库公开也一样要建一个。
自己 fork 的仓库属于组织的，组织可能要求审批细粒度令牌：批下来之前查不到（`auth_failed`）。

生成后令牌只显示一次（`github_pat_` 开头）：留在页面上，直接做第 4 步。要留底就存进密码管理器，不要存在别处。

## 4. 放配置

**服务器**（私人终端）：

```bash
sudo install -m 600 -o root -g root /opt/arris/current/deploy/vm/update.env.example /etc/arris/update.env
sudoedit /etc/arris/update.env
```

填 `REPO=所有者/仓库名`（用公开仓库的发布：`REPO=lovelyXiaoQi/addon-revenue-manager`）、`TOKEN=github_pat_…`（等号两边不加空格、值不加引号）。直连 GitHub 不通的，去掉 `#PROXY=` 前面的 `#`，填 `http://代理地址:端口`。

```bash
sudo stat -c '%U %a' /etc/arris/update.env
```

看到 `root 600`。不是 600 时更新程序拒绝运行。

## 5. 先试运行

**服务器**：

```bash
sudo /opt/arris/current/deploy/vm/arris-update.sh check; echo "退出码 $?"
```

`check` 只看不动：查 GitHub、说会不会升级、为什么。不下载、不改文件、不写状态文件。

| 最后一行 | 退出码 | 下一步 |
|---|---|---|
| `==> 已是最新：…（up_to_date）` | 0 | 第 6 步 |
| `==> 会升级：旧版本 → 新版本` | 0 | 启用后第一次运行就会升级（服务中断十几秒）。想看着它升：`sudo /opt/arris/current/deploy/vm/arris-update.sh run; echo "退出码 $?"`，`退出码 0` 后再第 6 步 |
| `==> 所有者/仓库名 还没有正式发布（no_release）` | 0 | 第 6 步 |
| `不会升级：现在的提交 … 在 GitHub 上找不到（没推上去？）…（unknown_base）` | 1 | 现在装的是本机出的、没推上去的提交。确认最新发布就是要装的：`sudo … arris-update.sh run --allow-unknown-base`，成功后再第 6 步 |
| `不会升级：… 比现在的 … 旧（not_ahead）` | 1 | 现在装的比最新发布还新：等出了更新的发布再启用，或者启用后先 `hold`（第 7 步） |
| `…GitHub 拒绝了令牌…（auth_failed）`、`令牌看不到…（auth_failed）` | 3 | 回第 3 步：令牌、仓库、Contents 只读 |
| `…连不上 GitHub（curl 退出码 …）（network_error）` | 3 | 查网络；直连不通就配 PROXY |
| `错误：…（config_error）` | 3 | 照提示改配置或者装缺的命令 |

`--allow-unknown-base` 只放行这一次的"找不到现在的提交""分叉"；落后的版本放行也不装。

## 6. 启用

**服务器**：

```bash
sudo bash /opt/arris/current/deploy/vm/setup-update.sh; echo "退出码 $?"
```

它检查工具和配置、再试查一次，把 `arris-update.service`、`arris-update.timer` 装到 `/etc/systemd/system/`，启用定时器。成功时最后是：

```text
==> 已启用：一两分钟内运行第一次，之后每 5 分钟左右一次。
（systemctl list-timers 的一行：arris-update.timer）
结果：sudo /opt/arris/current/deploy/vm/arris-update.sh status；日志：sudo journalctl -u arris-update -n 50 --no-pager
退出码 0
```

试查不通过（退出码 3 的那些）时不启用。过几分钟：

```bash
sudo /opt/arris/current/deploy/vm/arris-update.sh status
sudo journalctl -u arris-update -n 30 --no-pager
```

`"result"` 是 `up_to_date`（或者 `upgraded`），`"problem": false`。

以后每周看一眼（和手册第 13 节一起）：`systemctl list-timers 'arris-*'` 里有 `arris-update.timer`；`status` 的 `problem` 是 `false`。

这两个单元由 `setup-update.sh` 装，`install.sh` 升级时不管它们：定时运行的脚本跟着 `/opt/arris/current` 换成新版本的，单元文件不跟着换。
新版本改了单元文件时，升级之后再运行一次上面那条 `setup-update.sh`。核对（没有输出就是没变）：

```bash
for u in arris-update.service arris-update.timer; do cmp -s /opt/arris/current/deploy/vm/$u /etc/systemd/system/$u || echo "$u 变了"; done
```

## 7. 暂停、恢复

**服务器**：

```bash
sudo /opt/arris/current/deploy/vm/arris-update.sh hold 原因     # 暂停
sudo /opt/arris/current/deploy/vm/arris-update.sh unhold         # 恢复
```

暂停时定时器照跑，只记一条 `held`，不访问 GitHub、不升级。`sudo touch /etc/arris/update-hold` 也算暂停。
手工升级、恢复数据库、调试之前先 `hold`，做完再 `unhold`。

## 8. 升级失败时

看日志（install.sh 的完整输出在里面）：

```bash
sudo /opt/arris/current/deploy/vm/arris-update.sh status
sudo journalctl -u arris-update -n 200 --no-pager
```

| `result` | 现在 | 自动更新之后 | 下一步 |
|---|---|---|---|
| `upgraded_staging` | 新版本，测试证书（install.sh 退出码 4） | 照常 | 手册 8.2 |
| `upgraded_unverified` | 新版本在运行，公网 HTTPS 没验收通过（退出码 3） | 照常；这个版本已经装上，不重试 | 手册第 14 节；修好后 `sudo bash /opt/arris/current/deploy/install.sh verify` |
| `rolled_back` | install.sh 已回到旧版本，服务正常（退出码 1） | 这个版本记进失败名单，不再自动试；更新的发布照常试 | 把日志里 install.sh 的输出发给维护这个平台的人。要再试同一个版本：`sudo … arris-update.sh retry 版本` |
| `upgrade_stuck` | 服务可能停着：退出码 5、别的退出码，或者退出码和实际在跑的版本对不上 | **自动暂停**，什么都不做；这个版本记进失败名单 | 照日志里 install.sh 最后给的命令处理（手册 11.2）。处理好后 `unhold`；还要再试这个版本再 `retry 版本` |
| `held`，`hold_by` 是 `auto`，说明是"上一次升级 … 没有记下结果" | 升级中途断电、被杀 | 自动暂停 | 先看 `sudo systemctl status arris`、`cat /opt/arris/current/VERSION`、`sudo journalctl -u arris-update -b -1`，确认平台正常后 `unhold` |
| `checksum_mismatch`、`package_invalid` | 什么都没改 | 这个版本记进失败名单，不再下载 | 查明（包被改过？传坏了？）。重新出包、发一个新版本，或者 `retry 版本` |
| `release_invalid` | 什么都没改 | 每次照查 | 发布不符合第 2 节的约定：改发布 |
| `not_ahead`、`unknown_base` | 什么都没改 | 每次照查 | 第 5 步那张表 |

`retry 版本` 把这个版本从失败名单里拿掉，下次定时运行时照常试：

```bash
sudo /opt/arris/current/deploy/vm/arris-update.sh retry v1.2.0-20261208-0123456789ab
```

## 9. 换令牌

到期前（或者怀疑泄露时）：第 3 步建一个新的 → **服务器** `sudoedit /etc/arris/update.env` 换掉 `TOKEN=` 那一行 →
`sudo /opt/arris/current/deploy/vm/arris-update.sh check` 不是 `auth_failed` → 在 GitHub 上删掉旧令牌。

令牌失效时每次运行都是 `auth_failed`（`problem: true`），不会升级、不会动任何东西。

## 10. 回到手工升级

**服务器**：

```bash
sudo bash /opt/arris/current/deploy/vm/setup-update.sh --disable; echo "退出码 $?"
```

停用定时器；正在进行的那一次会做完（不打断升级）。之后照手册第 3、11 节手工升级。不再用了：`sudo rm /etc/arris/update.env`，
并在 GitHub 上删掉令牌。重新启用：第 6 步。

只是临时不想让它升级，用第 7 步的 `hold`。

## 11. 状态文件

`/var/lib/arris-update/status.json`：每次运行（`check` 除外）结束时写，先写临时文件再改名；root 写，别人可读。时刻都是 Unix 秒。
里面没有令牌、地址、接口的原文。

```json
{
  "schema": 1,
  "checked_at": 1796749659,
  "result": "upgrade_stuck",
  "problem": true,
  "message": "install.sh 退出码 5：服务可能停着，……",
  "current_version": "v1.0.0-20261201-aaaaaaaaaaaa",
  "latest_tag": "v1.1.0",
  "latest_version": "v1.1.0-20261205-bbbbbbbbbbbb",
  "attempt_version": "v1.1.0-20261205-bbbbbbbbbbbb",
  "attempt_started_at": 1796749658,
  "attempt_finished_at": 1796749659,
  "attempt_exit_code": 5,
  "attempt_result": "upgrade_stuck",
  "net_fail_count": 0,
  "held": true,
  "hold_by": "auto",
  "hold_at": 1796749659,
  "hold_reason": "升级到 v1.1.0-20261205-bbbbbbbbbbbb 没有完成（install.sh 退出码 5），等人处理",
  "failed_versions": ["v1.1.0-20261205-bbbbbbbbbbbb"]
}
```

| 字段 | 内容 |
|---|---|
| `schema` | 格式版本，现在是 1 |
| `checked_at` | 这次运行结束的时刻 |
| `result`、`problem`、`message` | 结果代号（下表）、要不要人来看、一句说明 |
| `current_version` | 现在装的版本（升级成功时是新版本）；读不出时为空 |
| `latest_tag`、`latest_version` | 最新发布的标签、版本；没查到或者没通过核对时为空 |
| `attempt_*` | 最近一次升级尝试（可能是以前某次运行的）：版本、开始和结束的时刻、install.sh 的退出码、结果代号。还在升级时结束时刻和退出码是 `null` |
| `net_fail_count` | 连续连不上 GitHub 的次数 |
| `held`、`hold_by`、`hold_at`、`hold_reason` | 是否暂停、`auto`（自动）或 `manual`（手工）、什么时候、原因 |
| `failed_versions` | 失败名单 |

| `result` | `problem` | 意思 |
|---|---|---|
| `up_to_date` | false | 已是最新 |
| `no_release` | false | 还没有正式发布 |
| `installing` | false | 正在运行 install.sh（这时读到的；断电后停在这里，下一次运行会自动暂停） |
| `upgraded` | false | 已升级 |
| `upgraded_staging` | false | 已升级，测试证书 |
| `upgraded_unverified` | true | 新版本在运行，公网 HTTPS 没验收通过 |
| `rolled_back` | true | 没装上，已回到旧版本；版本进了失败名单 |
| `upgrade_stuck` | true | 没做完、服务可能停着；已自动暂停 |
| `held` | 自动暂停 true，手工 false | 暂停中 |
| `maintenance` | false | 维护门禁在 |
| `service_inactive` | false | 平台服务没在运行，不升级 |
| `db_busy` | false | 数据库锁被占着，下次再试 |
| `network_error` | 连续 3 次起 true | 连不上 GitHub、限流、5xx |
| `auth_failed` | true | 令牌不对、过期、看不到仓库 |
| `config_error` | true | 配置不对、缺命令 |
| `not_installed` | true | 平台没装、VERSION 读不出 |
| `api_error` | true | GitHub 的回答不是预期的样子 |
| `release_invalid` | true | 发布不符合约定 |
| `failed_before` | true | 最新发布在失败名单里 |
| `not_ahead` | true | 最新发布落后于现在的、或者分叉了 |
| `unknown_base` | true | 现在的提交在 GitHub 上找不到 |
| `checksum_mismatch` | true | 校验值对不上；版本进了失败名单 |
| `package_invalid` | true | 包的内容不对；版本进了失败名单 |
| `no_space` | true | 磁盘空间不够下载、解开 |
| `interrupted` | true | 还没开始升级时被停止 |
| `internal_error` | true | 更新程序自己出错 |

`run` 的退出码：`problem` 为 true 时 1，否则 0（`systemctl --failed` 看得到）。`check` 的：0 已是最新、没有发布或者会升级；
1 不会升级；3 查不了（配置、令牌、网络、接口、没装）。

`sudo … arris-update.sh status` 打印这个文件和换算成本地时间的检查时刻。

## 12. 文件都在哪

**服务器**

| 路径 | 内容 |
|---|---|
| `/etc/arris/update.env` | 仓库、令牌、可选的代理（root，600） |
| `/etc/arris/update-hold` | 暂停标记：谁、什么时候、原因 |
| `/var/lib/arris-update/status.json` | 上一次的结果（第 11 节） |
| `/var/lib/arris-update/failed` | 失败名单：一行一个「版本、时刻、代号」 |
| `/var/lib/arris-update/last-attempt` | 最近一次升级尝试 |
| `/var/lib/arris-update/net-fails` | 连续连不上的次数 |
| `/var/lib/arris-update/downloads/arris-pkg.*/` | 下载、解开的包（root 私有），留最近 3 个 |
| `/run/arris-update.lock` | 更新程序自己的锁 |
| `/etc/systemd/system/arris-update.service`、`.timer` | `setup-update.sh` 装的单元；定时运行的是 `/opt/arris/current/deploy/vm/arris-update.sh` |

**仓库**：`deploy/vm/arris-update.sh`（更新程序）、`arris-update.service`、`arris-update.timer`、`update.env.example`、
`setup-update.sh`；自测 `deploy/test/update-test.sh`（你的电脑的 Git Bash 或 Linux：`bash deploy/test/update-test.sh`，不联网、不要 root；
检查流水线的「脚本」任务每次也跑它）。
更新程序的 `--test-root` 参数只给自测用。
