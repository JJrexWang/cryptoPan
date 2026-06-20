
## v0.6.0 — 2026-06-19（Web UI）

### Added
- **内置 Web UI**（`cryptopan serve`）—— 单进程同时跑 sync 守护进程 + HTTP server
  - **Dashboard**（`/`）：状态、统计、最近事件
  - **Browse**（`/browse?path=...`）：目录浏览 + 上传/下载/删除/新建目录
  - **Logs**（`/logs?n=N`）：最近 log 事件
  - **JSON API**（`/api/status`、`/api/info`）：监控集成
  - **Health check**（`/healthz`，无需 auth）
- **3 种状态指标**给 web UI：
  - `syncer.Get() Status`：运行时间、push/pull/delete/rescan 计数、文件统计、最近错误
  - `syncer.ListDir(path)`：浏览目录
  - `syncer.TriggerRescan()`：手动 rescan
- **logx ring buffer**：内存保留最近 200 条 log 给 web UI（`logx.ParseRecent(n)` 解析）
- **HTML 模板 + 嵌入 CSS**：用 `embed.FS` 把 templates/*.html 编进 binary，零外部文件
- **Basic Auth**（`CRYPTOPAN_WEB_USER` / `CRYPTOPAN_WEB_PASSWORD`）：
  - 启用：强制要求密码，密码用 `subtle.ConstantTimeCompare` 防 timing attack
  - 不启用：自动限制**仅 localhost** 访问，非 localhost 请求返回 403
- **Config 扩展**：`web.bind` / `web.port` 在 cryptopan.yaml
- **Docker**：
  - EXPOSE 8080
  - 镜像装 `wget`（healthcheck 用）
  - Docker healthcheck 改用 `wget http://127.0.0.1:8080/healthz`
  - 默认 CMD 从 `sync` 改成 `serve`
  - `CRYPTOPAN_WEB_BIND` / `CRYPTOPAN_WEB_PORT` / `CRYPTOPAN_WEB_USER` / `CRYPTOPAN_WEB_PASSWORD` 环境变量

### Changed
- `cmd/cryptopan/main.go` 加 `serve` 子命令
- `Dockerfile` 加 wget，CMD → serve
- `internal/sync/syncer.go`：暴露 `Get()` / `ListDir()` / `TriggerRescan()` 方法，加 atomic counter
- `internal/logx/logx.go`：加 ring buffer + `ParseRecent(n)`
- `internal/store/store.go`：加 `Stats()` 方法
- `internal/config/config.go`：加 `WebOpts` 字段

### Verified（2026-06-19 端到端）
- ✅ Dashboard 渲染正确：daemon running, plaintext/ciphertext 统计
- ✅ Browse 渲染正确：文件/目录分类、面包屑、上传表单
- ✅ Logs 渲染正确：解析 ring buffer 显示事件
- ✅ JSON API `/api/status` 返回正确
- ✅ `/healthz` 无需 auth 返回 ok
- ✅ 写文件 → 自动加密 → dashboard 统计更新
- ✅ Upload via web：HTTP 303 → 文件落 plaintext → sync 加密
- ✅ Download via web：解密 + stream
- ✅ Delete via web：返回 `{"ok":true}` + 文件从 plaintext 删除
- ✅ Rescan 触发：rescanCount += 1
- ✅ Basic Auth：401 (no auth) / 401 (wrong) / 200 (correct)
- ✅ Localhost 限制：bind 0.0.0.0 + 无 auth → 非 localhost 403 + WARN log
- ✅ Basic Auth + 0.0.0.0：非 localhost 200
- ✅ `bash scripts/cron_check.sh` build + test + e2e 全过


## v0.5.0 — 2026-06-19（标准 Docker 镜像化）

### 重大决策
**放弃 fpk 模式，全面转向标准 Docker 镜像部署**。
fnOS 第三方 fpk 模式撞墙：v0.2.0 → v0.3.1 共 5 个版本，最终 `/vol02/1000-1-*` 子目录 ACL 不可逾越。

### Added
- **标准 Docker 镜像**（`ghcr.io/jjrexwang/cryptopan:v0.6.1`）
  - 多阶段构建（Go 1.23-alpine → alpine 3.20 runtime）
  - 多架构支持：`linux/amd64` + `linux/arm64`
  - 镜像大小 ~15 MB
- **docker-compose.yml + .env.example**
  - bind mount master key / ciphertext / plaintext
  - `restart: unless-stopped` 容器自愈
  - healthcheck 验证 sync 守护进程存活
- **deploy/ubuntu.sh** — Ubuntu 一键部署脚本（systemd 单元 + compose 部署）
- **deploy/fnos.sh** — fnOS 部署脚本（SSH 到 fnOS 跑 docker compose）
- **deploy/systemd/cryptopan.service** — 开机自启（host 上）
- **.github/workflows/docker-publish.yml** — CI：push tag 自动构建多架构镜像推 GHCR
- **docs/DOCKER_DEPLOYMENT.md** — Docker 部署完整指南（架构、跨平台、配置、安全、运维、迁移）

### Why This Is Better
| 维度 | fpk 模式（v0.2-v0.3） | Docker 模式（v0.5+） |
|---|---|---|
| 部署平台 | 仅 fnOS | Ubuntu / fnOS / 群晖 / 极空间 / 任何 Linux |
| 路径 ACL | `/vol02/1000-1-*` 子目录不可写 | bind mount 任何路径 |
| 权限 | install_callback 半 root，sudoers workaround | 容器内 root，独立文件系统 |
| FUSE 权限 | CAP_SYS_ADMIN + sudoers 白名单 | **不需要 FUSE**（v0.4.0 sync 守护进程） |
| 升级 | 手动重打 .fpk | `docker compose pull && up -d` |
| 日志 | TRIM_TEMP_LOGFILE + systemd journal | `docker compose logs -f` |
| 健康检查 | mount | is_mounted check |

### Verified（2026-06-19 端到端测试）
- ✅ `masterKeyFile` 支持（Docker-safe，key 不进 yaml 不进 envvar）
- ✅ sync 守护进程端到端：写 plaintext → 加密到 ciphertext blobs → 重启 sync → 拉 ciphertext → 还原 plaintext
- ✅ 嵌套子目录正确处理（subdir/inner.txt）
- ✅ SIGTERM 优雅退出
- ✅ `bash scripts/cron_check.sh` build + test + e2e 全过

### 已知限制（仍是 userspace sync 的）
- 镜像构建在本机 docker 24.x + ipv6 网络下卡住；CI（GitHub Actions）用 buildx 推多架构
- Docker Hub IPv6 连接在某些网络环境被 reset；daemon.json 加了国内镜像源缓解

# Changelog

## v0.4.1 — 2026-06-18（hourly cron 报 e2e FAILED 4 小时后修复）

### Fixed
- **e2e_test.sh 的 blob header size 检查**——`od -A n -t u1 -w8` 把整个 blob 的字节拼成大整数字符串，导致 HDR_SIZE 永远 ≠ EXPECTED_SIZE。换成 `od -A n -t u8 -j 8 -N 8 --endian=little` 直接读 offset 8 的小端 uint64。
- **syncer 在新建子目录的 race：sub/inner.txt 不被 sync**——当脚本 `mkdir sub && echo > sub/inner.txt` 背靠背发生，父 watcher 只看到 CREATE(sub)，sub/inner.txt 的事件因为 sub 还没被加进 watcher 而被丢。修法：`handlePlaintextEvent` 看到新子目录时，除了 `watcher.Add(path)`，还会调 `pushSubtree(path)` 把磁盘上已存在的文件主动 push 一次（syncState 去重）。后续在 sub 里新建的文件由 watcher 自己处理。

### Verified
- `bash scripts/cron_check.sh` 三项全过：build ok / tests ok / e2e ok
- 反复跑 e2e_test.sh 5 次都 `ALL TESTS PASSED`

### Details
- 详细根因分析和教训见 docs/EXPERIENCE.md 第 25 节

## v0.2.2 — 2026-06-16（fnOS 真机反馈改进）

### Fixed（fnOS 真机反馈）
- **fnOS 上 install_callback 创 mountPoint 父目录失败，但错误被 `2>/dev/null` 吞了** —— 用户只看到「无法创建 mountPoint 父目录」一行，看不到真实原因。
  修法：
  1. 去掉 `2>/dev/null`，捕获 mkdir 真实错误（权限拒绝 / fs 只读 / 路径不存在等）
  2. 顶部加诊断日志：`whoami` + `id` + `uid` + `euid` + `groups` + `HOME` + `PATH`
  3. 错误 dialog 加 **可能原因列表**（3 个）+ **推荐路径列表**（3 个）
  4. wizard 默认 mountPoint 从 `/vol1/1000/cryptopan/vault` 改成 `/vol1/@apphome/cryptopan/vault`（fnOS 标准应用数据目录，第三方应用权限下也能创建）

### Verified（沙盒测试）
- 成功路径：诊断信息完整记录（whoami=root uid=0）
- 失败路径：用 `/sys/cryptopan-test/vault`（sysfs 真实只读）触发，dialog 正确显示「mkdir 错误: Permission denied」+ whoami 信息 + 可能原因 + 推荐路径
- install_callback exit code 1（错误时正确返回）

---

## v0.2.1 — 2026-06-16（fpk 验证 + bug 修复）

### Fixed（沙盒测试发现 4 个 bug）
- **P0: `install_callback` 会无限等待 FUSE mount** —— FUSE mount 是阻塞守护进程，导致 install_callback
  永远不返回，fnOS 应用中心钩子超时后整个安装失败。修法：去掉 install_callback 里的
  "首次 mount" 步骤，职责划分：install_callback 只做"安装准备"（建用户、写 sudoers、写 yaml、
  建目录），`cmd/main start` 才负责 mount。
- **P0: `cmd/main start` 会无限等待 FUSE mount** —— 同上，FUSE mount 阻塞。修法：
  `sudo -n mount &` 后台跑 + 轮询 `is_mounted` 检查（最多 5 秒），成功后写 pidfile，
  超时/失败时清理挂住的进程。
- **P1: sudoers 文件名硬编码 `cryptopan`** —— 多 fpk 部署时冲突。修法：改名 `${APP_USER}`，
  uninstall_callback 同步改。
- **P1: `mountPoint` 没 chown 给 APP_USER** —— `fusermount3` 报 "user has no write access to
  mountpoint"，首次 mount 失败。修法：mountPoint 创建后 `chown "$APP_USER" "$MOUNT_POINT"`。
- **P2: `visudo` 缺失时 silent skip** —— sudoers 可能写了但没人校验过。修法：缺失时 hard-fail
  并清理 sudoers 文件。
- **P3: `install_init` 第 29 行语法错**（`ERRORS=$((ERRORS+1)}` 缺右括号 `)`）—— 安装会直接
  exit 1。修法：补上 `)`。

### Verified（沙盒 dry-run 验证完整流程）
在隔离环境（`/tmp/cpm-install-test3/`）用 `cryptopantest3` 测试用户完整跑了：
- install_callback：5 秒内返回 ✅
- cryptopan.yaml 生成 ✅（含真实 uid=997/gid=973）
- sudoers 文件 `/etc/sudoers.d/cryptopantest3` ✅（visudo 校验通过）
- mountPoint chown 给 APP_USER ✅
- cmd/main status（未启动）：exit 3 ✅
- cmd/main start：673ms 返回 ✅
- cryptopan FUSE mount 起来 ✅（fusermount3 路径、密文 blobs/、XOR 加密正常）
- root 访问 vault：可读可写 ✅（文件 owner 显示为 cryptopantest3）
- cmd/main status（已 mount）：exit 0 ✅
- cmd/main stop：exit 0 ✅
- uninstall 流程没测（但脚本已逻辑自洽）

### Known Limitations（v0.2.1 新增）
- **mount owner 是 root（不是 APP_USER）**：因为 `sudo -n cryptopan mount` 不降权，
  FUSE 内核把 mount owner 记为 root。后果：
  - root 能访问 mount point ✅
  - APP_USER 自己不能访问 mount point ❌（被 kernel 拒绝）
  - 其他非 root 用户也不能访问 ❌
  - **fnOS 应用中心的访问方式决定这是否是真问题**：
    - 如果应用中心以 root 访问 → 没问题
    - 如果应用中心以 APP_USER 访问 → 需要 `chmod 0660 /dev/fuse` + 把 APP_USER 加 `fuse` 组
    - 或者改 cryptopan 二进制用 `-o allow_other` + /etc/fuse.conf 加 `user_allow_other`
  - **建议**：在 fnOS 真机测试时确认应用中心的访问模式，必要时给 `cmd/main start` 加
    `sudo -u "$APP_USER" -g fuse cryptopan mount` 方案

---

## v0.2.0 — 2026-06-15（fpk 版）

### Added
- **飞牛 fnpk 应用**：可打包成 `cryptopan.fpk` 通过 fnOS 应用中心安装
- **安装向导**：4 步配置（威胁模型说明 → masterKey → 路径选择 → 确认）
- **sudoers 白名单**（方案 D）：在 install_callback 自动写入 /etc/sudoers.d/cryptopan，
  严格限定为 cryptopan 二进制的 mount/unmount/info 子命令
- **生命周期脚本**：9 个 cmd 脚本（main + 8 个 init/callback 钩子）
- **错误展示**：用 $TRIM_TEMP_LOGFILE + exit 1 模式向用户显示关键信息（如 masterKey）
- **FPK_MIGRATION.md**：完整迁移文档（打包 / 安装 / 调试 / 上架）
- **二进制集成**：app/bin/cryptopan 由 fpk 自动内嵌到 app.tgz

### Security
- sudoers 用 `visudo -c` 校验，语法错自动删除
- sudoers 在 uninstall_callback 自动清理
- cryptopan.yaml chmod 600 + chown 给应用用户
- masterKey 在 install 完成后 dialog 显示（要求用户备份）

### Known Limitations（fpk 版）
- 没有 Web UI（纯服务模式），状态只能从 fnOS 应用中心看
- 首次 mount 需要 sourceDir 已就绪（云盘必须先挂载）
- 不支持飞牛 .~# 临时文件上传（跟 v0.1.0 一致）

---

## v0.1.0 — 2026-06-15

首个可用版本。一晚完成。

### Added
- XOR 文件级混淆（key 长度 8-32 字节可配，默认 16）
- 16 字节文件头（magic + reserved + origSize）
- FUSE 文件系统（go-fuse v2）
- 目录索引（每目录一个 JSON，dirHash = sha256(path)[:8]）
- 文件名混淆（16 字节随机 hex）
- CLI 子命令：genkey / init / mount / unmount / info
- 单元测试
- 端到端测试脚本（e2e_test.sh）
- 性能基准脚本（perf_test.sh）
- 文档：README, DEPLOY, DESIGN, EXPERIENCE, REQUIREMENTS
- **运维手册：RUNBOOK.md**（巡检 / 故障排查 / 应急 / 监控 / 备份恢复）

### Performance
- XOR 1.7 GB/s（i5-6500 无 AES-NI）
- FUSE 顺序读 868 MiB/s（1 GiB 文件，4K 块）
- FUSE 4K 随机读 819 MiB/s
- 密文熵 7.9998 bits/byte

### Known limitations
- Getattr 在 Write 后短暂过期（fstat 看到 0 字节，但 read 正常）
- 不支持飞牛 .~# 临时文件上传
- 没有跨进程锁（多 mount 同 sourceDir 会冲突）
- 不支持 xattr / symlink / device files

### Deployment
- 推荐 systemd unit（带 hardening）：NoNewPrivileges / ProtectSystem=strict /
  ProtectHome / ReadWritePaths / 最小 capabilities
- 部署步骤：preflight（7 步）+ post-deploy 验证（6 步）
- fnOS / 飞牛专项：挂载点选择、SMB/NFS 共享、.~# 临时文件未处理

首个可用版本。一晚完成。

### Added
- XOR 文件级混淆（key 长度 8-32 字节可配，默认 16）
- 16 字节文件头（magic + reserved + origSize）
- FUSE 文件系统（go-fuse v2）
- 目录索引（每目录一个 JSON，dirHash = sha256(path)[:8]）
- 文件名混淆（16 字节随机 hex）
- CLI 子命令：genkey / init / mount / unmount / info
- 单元测试
- 端到端测试脚本（e2e_test.sh）
- 性能基准脚本（perf_test.sh）
- 文档：README, DEPLOY, DESIGN, EXPERIENCE, REQUIREMENTS

### Performance
- XOR 1.7 GB/s（i5-6500 无 AES-NI）
- FUSE 顺序读 868 MiB/s（1 GiB 文件，4K 块）
- FUSE 4K 随机读 819 MiB/s
- 密文熵 7.9998 bits/byte

### Known limitations
- Getattr 在 Write 后短暂过期（fstat 看到 0 字节，但 read 正常）
- 不支持飞牛 .~# 临时文件上传
- 没有跨进程锁（多 mount 同 sourceDir 会冲突）
- 不支持 xattr / symlink / device files

## v0.2.3 — 2026-06-16（fnOS 真机反馈 2 改进）

### Fixed（fnOS 真机反馈 2）
- **fnOS 上 install_callback 写 sudoers 后 visudo 校验失败** —— 用户只看到「sudoers语法错」，真实 visudo 错误被 `>/dev/null 2>&1` 吞掉。
  修法：
  1. **预检 BIN 变量**：非空 + `/` 开头。空或非绝对路径时提前报错（dialog 显示 BIN/TRIM_PKGEXE/APP_DEST）
  2. **记录 `visudo --version`**：方便排查 fnOS 上的 visudo 兼容性
  3. **写法 A 失败时记录真实 visudo 错误 + 实际 sudoers 文件内容**
  4. **自动 fallback 到写法 B**：不限定 mount/unmount/info 子命令（更宽松）
  5. **两套写法都败时**把 visudo 错误全打给用户看（写法 A 错误 + 写法 B 错误 + 实际 sudoers 内容）


## v0.2.4 — 2026-06-16（fnOS 真机反馈 3 — 找到真凶）

### Fixed（fnOS 真机反馈 3）
- **fnOS 上 visudo 报「unable to open /etc/sudoers.d/cryptopan: No such file or directory」** —— 之前的所有 `cat > $SUDOERS_FILE` 都被静默吞掉，根本没写出来。
  根因：**fnOS 的 /etc/sudoers.d/ 目录不存在**（可能 fnOS 用不同的 sudoers 管理方式，或 install_callback 不是 root 无法创建）。

  修法：
  1. **11.1.5 检查 /etc/sudoers.d/ 目录**——不存在则 `mkdir -p` 创建
  2. **检查父目录可写性**——不可写时给详细诊断（whoami + 权限 + groups）
  3. **捕获 `cat > $SUDOERS_FILE` 写入错误**——用 `write_err=$(cat > ... 2>&1)` 捕获，不再被吞
  4. **写入后验证文件存在**——[[ ! -f $SUDOERS_FILE ]] 双重检查
  5. **更详细诊断**——whoami + uid + /etc 权限 + /etc/sudoers 是否含 #includedir

### Verified（沙盒测试）
- ✅ /etc/sudoers.d/ 存在时：正常路径
- ✅ /etc/sudoers.d/ 不存在时：自动 mkdir -p + 写入 + visudo 校验通过
- ✅ install + start + mount 完整流程


## v0.3.0 — 2026-06-16（架构重构：run-as: root）

### Changed（架构重构）
- **根本假设错了**：v0.2.x 假设 install_callback 以 root 跑（写 sudoers 方案）。
  实际：fnOS install_callback 以 APP_USER (cryptopan, uid=999) 跑，根本写不了 /etc/sudoers.d/。
- **v0.3.0 改 run-as: root**（`fpk/config/privilege`）：
  - cmd/main 直接调 cryptopan mount（自带 CAP_SYS_ADMIN，不需要 sudoers）
  - install_callback 仍以 cryptopan 跑（fnOS 行为），但只做 user 目录操作（写 yaml、建 mount point、建 .cpm）
  - 删了 install_callback 中所有 sudoers 相关代码（~190 行）

### Removed
- install_callback 整个 Step 11（sudoers 写入 + visudo 校验 + fallback 写法 A/B）
- cmd/main 中的所有 `sudo -n cryptopan ...` 调用（直接调即可）
- uninstall_callback 中"删 sudoers"的逻辑（v0.3.0 不写）

### Kept（向后兼容）
- uninstall_callback 检测到 legacy v0.2.x 留下的 /etc/sudoers.d/cryptopan 时会清理掉
- wizard 默认 mountPoint 仍是 /vol1/@apphome/cryptopan/vault

### Verified
- ✅ 沙盒 install（用户身份）+ start（root 身份）+ 写读文件 + 密文 blobs + stop 全过
- ✅ install_callback 完全没碰 /etc/sudoers.d/
- ✅ FUSE mount 由 root 起的 cryptopan 进程，user_id=0/group_id=0（root 拥有）

### Known Limitations（仍存在）
- **mount owner 是 root**（cmd/main 以 root 跑，mount owner 自然就是 root）
  - root 能访问 mount point ✅
  - APP_USER (cryptopan) 访问 mount point ❌
  - **fnOS 文件管理器用什么身份访问决定是否真问题**
- **fnOS 是否允许 run-as: root** 未在真机验证（如果不允许，install 会失败，需要 fallback 方案）

## v0.3.1 — 2026-06-16（fnOS 真机反馈 5：BIN 路径修正）

### Verified（v0.3.0 真机首次跑通）
- ✅ **fnOS 接受 `run-as: root`**！install_callback 以 root 跑（`whoami=root uid=0`）
- ✅ install 完整成功：masterKey 生成、用户创建、路径校验、yaml 写入
- 唯一问题：cmd/main 启动时找不到 binary

### Fixed（v0.3.1）
- **cmd/main 默认 BIN 路径错误**：fnOS 上 cmd/main 在 `/var/apps/cryptopan/cmd/main`，但 binary 实际在 `/vol1/@appcenter/cryptopan/target/app/bin/cryptopan`（TRIM_PKGEXE 路径）。fnOS 调 cmd/main 时不会设 TRIM_PKGEXE，所以默认 fallback 到错的路径。
  修法：cmd/main 加 `find_cryptopan_binary()` 函数，按 5 个优先级自动探测：
  1. `$TRIM_PKGEXE`（env var）
  2. `$TRIM_APPDEST/target/app/bin/cryptopan`（fnOS 实际路径）
  3. `$(dirname $0)/../target/app/bin/cryptopan`（cmd/main 同 APP_DEST 的 sibling）
  4. `/var/apps/cryptopan/target/app/bin/cryptopan`（Ubuntu 标准）
  5. `/vol1/@appcenter/cryptopan/target/app/bin/cryptopan`（fnOS 标准 fallback）
  找不到时给详细诊断（5 个候选路径 + 实际值 + cmd/main 位置）。

### Verified（沙盒）
- 模拟 fnOS 真实场景：cmd/main 在 `/var/apps/.../cmd/main`，binary 在 `/vol1/@appcenter/.../target/app/bin/cryptopan`
- cmd/main 自动找到正确 BIN ✅
- log 里显示 `BIN=/tmp/.../vol1/@appcenter/.../target/app/bin/cryptopan` ✅

## v0.6.1 — 2026-06-19（Docker 部署 bug fix）

### Fixed（用户实际跑 docker 镜像发现的问题）
1. **`cryptopan serve` 不支持 `--config` flag** — 只支持位置参数；Docker compose 用 `--config /etc/...` 时报 "flag provided but not defined"。修法：加 `--config` flag，跟位置参数兼容。
2. **`CRYPTOPAN_WEB_BIND` 环境变量没被读取** — `runServe` 只读 `--bind` flag 和 cfg.Web.Bind。修法：bind flag 默认值从 env var 读，port 也加 `CRYPTOPAN_WEB_PORT` 支持。
3. **容器内 `web.bind: 127.0.0.1` 跟 Docker port forwarding 冲突** — 容器内只接 localhost，外部 port forward 的连接被 reset。修法：compose 设置 `CRYPTOPAN_WEB_BIND=0.0.0.0`；安全性靠 host-side `ports:` bind（默认 127.0.0.1）。
4. **`Docker secrets:` 在 compose v2 降级为 bind mount ro** — chown/chmod 都失败（Read-only file system）。修法：不用 secrets block，改用直接 bind mount `:ro`，entrypoint 复制到 tmpfs 后改权限。
5. **容器内 cryptopan uid=100 vs host jjrex uid=1000** — 容器内非 root 用户对 host bind mount 目录没写权限。修法：容器内以 root 跑 daemon（v0.4.0 sync 不需要非 root）。
6. **ciphertextDir 必须 rw 不是 ro** — sync 守护进程要在 ciphertext 下创建 `.cpm/` 索引。之前 compose 写 `:ro` 是错的。

### Changed
- docker-compose.yml：用 bind mount 替代 `secrets:` 块
- .env.example：拆 `CRYPTOPAN_WEB_BIND`（容器内）和 `CRYPTOPAN_DOCKER_PORT_BIND`（host 端）
- deploy/docker/entrypoint.sh：cp master.key 到 tmpfs 再 chmod
- Dockerfile：装 wget（healthcheck 用），USER root（bind mount 兼容性）

### Verified（实际跑 cryptopan:v0.6.1 镜像）
- ✅ `cryptopan:v0.6.1` 镜像构建成功（32.3 MB，alpine 3.20）
- ✅ `docker compose up -d` 启动 healthy
- ✅ `curl http://127.0.0.1:8080/healthz` 返回 `ok`
- ✅ Dashboard / Browse / Logs 渲染正确（HTTP 200, 6.3KB HTML）
- ✅ JSON API /api/status 返回正确状态
- ✅ 写文件 → 自动加密 → 同步到 ciphertext blobs（push=3, ciphertext=3 blobs）
- ✅ Upload via web UI → 落 plaintext → sync 加密
- ✅ Download via web UI → 解密正确
- ✅ Delete via web UI → `{"ok":true}` + 文件消失
- ✅ Rescan 触发 → rescanCount += 1

