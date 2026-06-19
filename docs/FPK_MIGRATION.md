# cryptoPan → 飞牛 fnpk 应用迁移指南

> 目标：把 cryptoPan 打包成飞牛 fnOS 的 .fpk 应用，让用户通过应用中心一键安装。
>
> 适用：cryptoPan v0.1.0+ → fpk v0.2.0+

---

## 1. 为什么要做 fpk？

| 现状（v0.1.0） | fpk 后（v0.2.0+） |
|--------------|------------------|
| 用户 SSH 进 fnOS 手动编译 | 一键安装，自动处理二进制、配置、systemd 等价物 |
| 手写 cryptopan.yaml | 向导收集 sourceDir、mountPoint、masterKey |
| 手写 sudoers | install_callback 自动写 sudoers 白名单 |
| 手写 systemd unit | cmd/main 由应用中心调度 start/stop/status |
| 没图标、没应用中心入口 | ICON_256.PNG + 应用中心卡片展示 |
| 日志散落各处 | TRIM_PKGVAR/info.log + error.log 集中 |

**核心价值**：用户不需要懂 FUSE、不需要懂 Linux、不需要懂 sudoers，点点鼠标就能用。

---

## 2. 目录结构

```
fpk/                              # fpk 项目根目录
├── manifest                      # 应用身份证（KV 格式，fnOS 解析）
├── ICON.PNG                      # 应用中心小图标（64×64）
├── ICON_256.PNG                  # 应用详情页大图标（256×256）
├── app/
│   └── bin/
│       └── cryptopan             # 编译好的 Go 二进制（5 MB）
├── cmd/
│   ├── main                      # start/stop/status 分发（核心）
│   ├── install_init              # 安装前环境检查
│   ├── install_callback          # 安装后：写 sudoers + 生成配置
│   ├── uninstall_init            # 卸载前钩子
│   ├── uninstall_callback        # 卸载后：清 sudoers + 可选删密文
│   ├── upgrade_init              # 升级前钩子
│   ├── upgrade_callback          # 升级后：重启服务
│   ├── config_init               # 配置变更前钩子
│   └── config_callback           # 配置变更后：重写配置 + 重启
├── config/
│   ├── privilege                 # JSON：应用用户运行（run-as=package）
│   └── resource                  # JSON：data-share 让用户授权 sourceDir/mountPoint
└── wizard/
    ├── install                   # JSON：4 步安装向导
    └── uninstall                 # JSON：确认保留/删除密文
```

打包后 fpk 是 gzip+tar 嵌套结构：

```
cryptopan.fpk (3 MB gzip)
└── tarball
    ├── manifest（含 checksum）
    ├── ICON.PNG, ICON_256.PNG
    ├── cmd/...
    ├── config/...
    ├── wizard/...
    └── app.tgz
        └── bin/cryptopan
```

---

## 3. 核心问题：FUSE mount 权限

FUSE mount 调用 `mount("fuse", ...)` syscall，**必须 CAP_SYS_ADMIN**。

但 fnOS 第三方 fpk 应用**默认以应用用户身份运行**（`run-as=package`），没有这个能力。

### 解决方案：sudoers 白名单（方案 D）

在 `cmd/install_callback`（root 跑）里写一个**严格白名单**的 sudoers：

```bash
# /etc/sudoers.d/cryptopan
cryptopan ALL=(root) NOPASSWD: /var/apps/cryptopan/target/app/bin/cryptopan mount *
cryptopan ALL=(root) NOPASSWD: /var/apps/cryptopan/target/app/bin/cryptopan unmount *
cryptopan ALL=(root) NOPASSWD: /var/apps/cryptopan/target/app/bin/cryptopan info *
```

**安全考量**：
- ✅ 命令白名单：只允许 cryptopan 这一个二进制
- ✅ 子命令白名单：只允许 mount / unmount / info（不含 shell 通配符、不含 system()）
- ✅ NOPASSWD：fnOS 不会给应用用户 TTY
- ✅ 路径硬编码：不能用变量绕过
- ✅ 安装时 `visudo -c` 校验语法，写错了整个 sudoers 会被删
- ✅ 卸载时自动删 sudoers

**为什么不用方案 A（run-as=root）**：
> 官方文档明确说：*"Root 权限模式仅适用于飞牛官方合作的企业开发者。第三方应用默认无法在应用中心发布需要 root 权限的应用。"*

---

## 4. 构建流程

### 4.1 前置条件

```bash
# 1. Go 1.23+
go version

# 2. fnpack 工具（任选其一）
#    a) 下载官方二进制
curl -sSLo /usr/local/bin/fnpack \
  https://static2.fnnas.com/fnpack/fnpack-1.2.1-linux-amd64
chmod +x /usr/local/bin/fnpack

#    b) 在 fnOS 上已经预装
which fnpack
```

### 4.2 构建

```bash
# 1. 编译 cryptopan 二进制（如果还没编译）
cd /home/jjrex/.openclaw/workspace/cryptoPan
go build -o cryptopan ./cmd/cryptopan

# 2. 复制二进制到 fpk/app/bin/
cp cryptopan fpk/app/bin/cryptopan
chmod +x fpk/app/bin/cryptopan

# 3. 构建 fpk
cd fpk
fnpack build
# → 输出 cryptopan.fpk（3 MB gzip+tar）
```

### 4.3 验证 fpk

```bash
# 看 fpk 内含文件
mkdir -p /tmp/fpk-inspect && cd /tmp/fpk-inspect
cp /path/to/cryptopan.fpk ./pkg.fpk.gz
gunzip -f pkg.fpk.gz
tar -tf pkg.fpk

# 应该看到：
#   manifest, ICON.PNG, ICON_256.PNG
#   cmd/main, cmd/install_callback, ...
#   config/privilege, config/resource
#   wizard/install, wizard/uninstall
#   app.tgz
```

### 4.4 签名（如果要上架到 fnOS 应用市场）

```bash
# TODO: 待补
# fnOS 上架需要官方企业开发者签名，应用本身不签
```

---

## 5. 安装（在 fnOS 上）

### 5.1 开发者本地安装（推荐）

```bash
# 在 fnOS 上 SSH 进去
ssh jjrex@<fnos-ip>

# 把 fpk 拷过去（scp）
# 或用 appcenter-cli install-local（如果 fpk 目录在 fnOS 上）

# 方式 A：手动 install-fpk
appcenter-cli install-fpk /path/to/cryptopan.fpk

# 方式 B：在 fpk 源码目录 install-local
cd /path/to/cryptopan/fpk
appcenter-cli install-local
```

### 5.2 安装流程

1. **应用中心** → 手动安装（如果上传到 fnOS）
   - 需要先 `appcenter-cli manual-install enable` 开启手动安装入口
2. **按向导填写**：
   - 步骤 1：阅读威胁模型说明，勾选确认
   - 步骤 2：选 masterKey 来源（自动生成 / 手动填入）
   - 步骤 3：填密文后端路径（云盘挂载点）和明文视图路径
   - 步骤 4：确认，看安装日志
3. **应用中心看到 cryptopan 卡片**，可以启动/停止/查看状态

### 5.3 安装后做了什么

`cmd/install_callback`（root 跑）执行：

| 步骤 | 动作 |
|------|------|
| 1 | 跑 `cryptopan genkey` 生成 masterKey（如果用户选 generate） |
| 2 | 写 `/var/apps/cryptopan/etc/cryptopan.yaml`（含 masterKey、sourceDir、mountPoint） |
| 3 | chown 给应用用户，chmod 600 |
| 4 | mkdir mountPoint 父目录 |
| 5 | 写 `/etc/sudoers.d/cryptopan` 白名单 |
| 6 | `visudo -c` 校验 sudoers 语法 |
| 7 | 尝试首次 mount（如果 sourceDir 已就绪） |
| 8 | 在前端 dialog 显示 masterKey（用户必须备份） |

### 5.4 启动流程

应用中心点"启动" → 调 `cmd/main start`：

```
TRIM_PKGETC=/var/apps/cryptopan/etc
TRIM_PKGVAR=/var/apps/cryptopan/var
TRIM_PKGEXE=/var/apps/cryptopan/target/app/bin/cryptopan
TRIM_USERNAME=cryptopan
wizard_mount_point=/vol1/@apphome/cryptopan/vault
wizard_source_dir=/vol1000/cloud/aliyun
wizard_master_key=auto-generated-hex
```

→ `cmd/main start` 内部：
1. 检查是否已 mount（避免重复）
2. `sudo -n cryptopan mount $TRIM_PKGETC/cryptopan.yaml`
3. 写 PID 到 `$TRIM_PKGVAR/cryptopan.pid`

### 5.5 状态查询

应用中心点"查看状态" → 调 `cmd/main status`：

- exit 0 → 应用中心显示"运行中"，UI 显示 mountPoint
- exit 3 → 应用中心显示"未运行"

---

## 6. 已知限制（fpk 版）

| 限制 | 原因 | 解决方案 |
|------|------|----------|
| **必须有 sudoers 才能 mount** | FUSE mount 必须 CAP_SYS_ADMIN | 方案 D（已实现） |
| **首次 mount 需要 sourceDir 就绪** | 如果云盘还没挂，mount 会失败 | 用户先挂云盘再启动应用 |
| **sudoers 文件名 = `${APP_USER}`** | 多实例部署不能冲突 | install/uninstall 同步变量 |
| **没有 Web UI** | 当前是纯服务模式 | v0.3.0 计划加（独立 PR） |
| **masterKey 在配置里** | fpk 应用没安全的 key store | 跟 v0.1.0 一致（documented in RUNBOOK） |
| **不支持飞牛 .~# 临时文件上传** | 跟 v0.1.0 一致 | 待 v0.2.x 解决 |
| **mount owner 是 root（sudo 不降权）** | `sudo -n cryptopan mount` 默认 (root) 身份 | fnOS 应用中心如需 APP_USER 身份访问，需 `chmod 0660 /dev/fuse` + APP_USER 加 `fuse` 组，或改 cryptopan 用 `-o allow_other` |

---

## 7. 调试

### 7.1 看日志

```bash
# 应用主日志（cmd/main 写的）
tail -f /var/apps/cryptopan/var/info.log

# 应用错误日志（start 失败时）
tail -f /var/apps/cryptopan/var/error.log

# 应用中心自己的日志（看 wizard / 安装错误）
tail -f /var/log/trim_app_center/*.log

# cryptopan 自身日志（如果 mount 成功）
tail -f /var/apps/cryptopan/var/cryptopan.log

# sudoers 审计日志（看 sudo 是否被拒）
grep cryptopan /var/log/auth.log
```

### 7.2 常见错误

| 错误现象 | 排查 |
|---------|------|
| 安装时 dialog 显示 "config missing" | cryptopan.yaml 没生成，看 install_callback 日志 |
| 启动失败："sudo: a password is required" | sudoers 没装好，`ls -la /etc/sudoers.d/cryptopan` |
| 启动失败："mount: bad usage" | /dev/fuse 缺失或 fuse 模块没加载 |
| 启动失败："permission denied" (源目录) | 应用用户没权限访问 sourceDir，要在 fnOS 应用设置授权 |
| 应用中心显示"未运行"但日志显示成功 | mount 起来了但 mountpoint 命令找不到 mount，升级 fnOS 或检查 mount 命令路径 |

### 7.3 重新走 install_callback

如果需要重新生成配置（比如改 masterKey）：

```bash
# 方式 A：应用设置页面改 wizard 字段并保存
#     → 自动调 config_callback → 重写 cryptopan.yaml → 重启

# 方式 B：完全卸载重装
appcenter-cli uninstall cryptopan
appcenter-cli install-fpk /path/to/cryptopan.fpk
```

---

## 8. 升级路径

| fpk 版本 | cryptoPan 版本 | 变更 |
|---------|---------------|------|
| **0.2.0**（当前） | 0.1.0 | 首版 fpk，sudoers 方案 |
| 0.3.0（计划） | 0.1.0 | 加 Web UI（app/ui/） |
| 0.4.0（计划） | 0.2.0+ | 升级到 AES-GCM（真加密） |
| 1.0.0（计划） | 1.0.0 | 上架 fnOS 官方应用市场 |

升级流程：
1. fnOS 应用中心检测到新版本
2. 调 `cmd/upgrade_callback`（应用用户跑）
3. 二进制被替换
4. upgrade_callback 调 `main stop` + `main start`
5. 新版本生效

---

## 9. 上架到 fnOS 应用市场（可选）

需要：
- ✅ **企业开发者资质**（联系 fnOS 商务）
- ✅ 应用通过 fnOS 安全审计
- ✅ 文档完整（README + 隐私政策 + 用户协议）
- ✅ 签名（fnOS 会给企业开发者签名证书）

**本项目目前不适合上架**，原因：
- XOR 加密档位 D，安全审计可能不过
- 第三方应用拿不到 root 权限（用了 sudoers workaround）
- 还没 Web UI

建议：**先自己用 / 团队用，等升级到 AES-GCM 再考虑上架**。

---

## 10. 时间线

| 日期 | 事件 |
|------|------|
| 2026-06-14 | cryptoPan v0.1.0 完成（CLI + systemd） |
| 2026-06-15 | cryptoPan v0.2.0 评估完成，开始 fpk 化 |
| 2026-06-15 | fpk v0.2.0 完成 |
| 2026-06-16 | fpk v0.2.1 完成（沙盒 dry-run 抓 5 个 bug，修复并重打包） |
| 待定 | 在 fnOS 真机测试 |
| 待定 | fpk v0.3.0 加 Web UI |
| 待定 | cryptoPan v0.2.x 升级到 AES-GCM |
| 待定 | fpk v1.0.0 上架应用市场 |

---

## 11. 文档索引

| 文档 | 内容 |
|------|------|
| [README.md](../README.md) | 项目总览 |
| [docs/DEPLOY.md](DEPLOY.md) | systemd 部署（v0.1.0 时代） |
| [docs/RUNBOOK.md](RUNBOOK.md) | 运维手册 |
| [docs/FPK_MIGRATION.md](FPK_MIGRATION.md) | **本文档：fpk 迁移** |
| [docs/DESIGN.md](DESIGN.md) | 设计细节 |
| [docs/EXPERIENCE.md](EXPERIENCE.md) | 开发经验 |
| [docs/REQUIREMENTS.md](REQUIREMENTS.md) | 需求来源 |
| [docs/CHANGELOG.md](CHANGELOG.md) | 版本历史 |

---

**最后更新**：2026-06-16（fpk v0.2.1）