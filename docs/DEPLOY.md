# cryptoPan 部署指南

> 目标：把 cryptoPan 部署到一台 Linux 上，挂载云盘加密透传到本地明文视图。
> 日常运维、故障排查、监控告警请看 **[RUNBOOK.md](RUNBOOK.md)**。

---

## 1. 适用场景

```
alist / rclone / clouddrive2  →  /vol1000/cloud/aliyun (云盘本地视图)
                                 │
                          cryptoPan mount (FUSE)
                                 │
                                 ▼
                          /vol1/encrypted-vault (明文视图，给应用用)
```

**核心架构**：用户空间 FUSE 进程拦截读写，把文件加密后存到云盘，把明文视图呈现给上层应用。

---

## 2. 环境要求

### 2.1 系统

- **OS**：Linux（Ubuntu 22.04+ / Debian 12+ / 飞牛 fnOS 1.x+）
- **内核**：≥ 5.10（支持 FUSE 3）
- **/dev/fuse**：必须存在（默认在）

### 2.2 编译期（只编译时需要）

| 依赖 | 版本 | 说明 |
|------|------|------|
| Go | ≥ 1.23 | `go version` 验证 |
| gcc | ≥ 9 | 编译 CGO（FUSE 绑定） |
| libfuse3-dev | 最新 | FUSE 3 头文件 |
| pkg-config | 最新 | 找 libfuse |

Ubuntu 装命令：
```bash
sudo apt-get update
sudo apt-get install -y golang-go gcc libfuse3-dev pkg-config
```

### 2.3 运行期（生产环境）

只需要编译产物：
- `cryptopan` 二进制（~5 MB）
- `cryptopan.yaml` 配置文件
- `/dev/fuse` 设备 + `fusermount3` 命令

无需 Go，无需 gcc，无需 libfuse3-dev（运行时不连）。

---

## 3. 部署流程（7 步）

### 步骤 1：预检（preflight）

```bash
# 1. FUSE 设备存在
ls -la /dev/fuse
# 期望：crw-rw-rw- 1 root fuse 10, 229 ...

# 2. fusermount 可用
which fusermount3 || which fusermount

# 3. 用户在 fuse 组里（普通用户运行时必需）
groups | grep -q fuse || sudo usermod -aG fuse $USER

# 4. 云盘已挂载且可写
ls -la /vol1000/cloud/aliyun/    # 或你的 sourceDir

# 5. mount point 是空目录
ls -la /vol1/encrypted-vault/    # 或你的 mountPoint
```

### 步骤 2：编译

```bash
cd /home/jjrex/.openclaw/workspace/cryptoPan
go build -o cryptopan ./cmd/cryptopan
ls -la cryptopan       # 确认 ~5 MB
```

### 步骤 3：跑测试（确保编译产物可用）

```bash
go test ./...                       # 单元测试（秒级）
bash scripts/e2e_test.sh            # 端到端（分钟级，含 256 MiB 写入）
bash scripts/perf_test.sh           # 性能基准（可选，分钟级）
```

### 步骤 4：生成 key + 初始化配置

```bash
# 生成 16 字节（128-bit）随机 key
KEY=$(./cryptopan genkey -bytes 16)
echo "你的 key: $KEY"

# === 备份 key 到 3 个地方 ===
echo "$KEY" | tee /etc/cryptopan.key                              # 本地（chmod 600）
echo "$KEY" | gpg --symmetric --cipher-algo AES256 > key.gpg      # 加密 U 盘
echo "$KEY" > /tmp/key-printout.txt && lp /tmp/key-printout.txt    # 打印（最可靠）

# 初始化配置
./cryptopan init \
  --key "$KEY" \
  --source /vol1000/cloud/aliyun \
  --mount /vol1/encrypted-vault \
  /etc/cryptopan
```

生成的 `/etc/cryptopan/cryptopan.yaml`：
```yaml
masterKey: "a3f1e8b2c4d6e9f0a1b2c3d4e5f6a7b8"
sourceDir: "/vol1000/cloud/aliyun"
mountPoint: "/vol1/encrypted-vault"
logFile: "/etc/cryptopan/cryptopan.log"
fuse:
  allowOther: false
  uid: 0
  gid: 0
  readOnly: false
```

收紧权限：
```bash
sudo chmod 600 /etc/cryptopan/cryptopan.yaml
sudo chmod 700 /etc/cryptopan
```

### 步骤 5：首次挂载（前台验证）

```bash
# 前台跑，看完整启动日志
sudo cryptopan mount /etc/cryptopan/cryptopan.yaml
```

预期日志：
```
INFO  starting cryptopan; config=/etc/cryptopan/cryptopan.yaml ...
INFO  cryptopan mounted at /vol1/encrypted-vault (source=/vol1000/cloud/aliyun)
```

另开一个终端验证：
```bash
mount | grep cryptopan                          # 看到挂载
echo "hello" > /vol1/encrypted-vault/test.txt   # 写
cat /vol1/encrypted-vault/test.txt              # 读 → "hello"
ls /vol1000/cloud/aliyun/.cpm/blobs/            # 看到一堆乱码目录
xxd /vol1000/cloud/aliyun/.cpm/blobs/*/data.bin | head
# 头 4 字节是 "CPM1"，后面是随机字节
```

按 Ctrl-C 停止前台进程（会自动 unmount）。

### 步骤 6：安装 systemd unit（开机自启）

```bash
# 安装二进制
sudo cp cryptopan /usr/local/bin/

# 安装 systemd unit
sudo tee /etc/systemd/system/cryptopan.service <<'EOF'
[Unit]
Description=cryptoPan FUSE mount (XOR obfuscation for cloud drives)
Documentation=file:///home/jjrex/.openclaw/workspace/cryptoPan/docs/RUNBOOK.md
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=jjrex
Group=fuse
ExecStart=/usr/local/bin/cryptopan mount /etc/cryptopan/cryptopan.yaml
ExecStop=/usr/local/bin/cryptopan unmount /vol1/encrypted-vault
Restart=on-failure
RestartSec=5
TimeoutStopSec=10

# === 安全加固（v0.1.0 推荐配置）===
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/vol1/encrypted-vault /var/log/cryptopan.log
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
RestrictRealtime=true
RestrictNamespaces=true

# FUSE 需要的能力（不能全 drop）
AmbientCapabilities=CAP_DAC_OVERRIDE
CapabilityBoundingSet=CAP_DAC_OVERRIDE CAP_SYS_ADMIN

[Install]
WantedBy=multi-user.target
EOF

# 启用并启动
sudo systemctl daemon-reload
sudo systemctl enable --now cryptopan
sudo systemctl status cryptopan
```

**Unit 文件关键点**：

| 字段 | 作用 |
|------|------|
| `After=network-online.target` | 等网络（云盘挂载）就绪 |
| `User=jjrex` `Group=fuse` | 普通用户运行；需要 fuse 组才能挂载 |
| `ExecStop` 用 unmount 子命令 | 优雅停机（vs kill -9） |
| `ProtectSystem=strict` | 整个 FS 只读，只 `ReadWritePaths` 可写 |
| `ProtectHome=true` | 不能访问 /home /root /etc |
| `AmbientCapabilities=CAP_DAC_OVERRIDE` | FUSE 挂载需要的最小能力 |
| `NoNewPrivileges=true` | 禁止提权 |

> **注意**：如果用云函数/容器跑，可能需要更多 capabilities。本机部署这套 hardening 够用。

### 步骤 7：部署后验证（post-deploy）

```bash
# 1. 服务是 active
sudo systemctl is-active cryptopan    # 应返回 active

# 2. 挂载存在
mountpoint /vol1/encrypted-vault      # 应返回 0

# 3. 读写 OK
echo "deploy-$(date +%s)" > /vol1/encrypted-vault/.deploy-test
cat /vol1/encrypted-vault/.deploy-test
rm /vol1/encrypted-vault/.deploy-test

# 4. 密文是加密的
xxd /vol1000/cloud/aliyun/.cpm/blobs/*/data.bin 2>/dev/null | head
# 期望：头 4 字节是 "CPM1"（43504d31），后面是随机字节

# 5. 自动启动生效（下次开机测）
sudo reboot   # 或 systemctl restart cryptopan

# 6. cron 监控在跑
crontab -l | grep cryptopan
tail -5 /home/jjrex/.openclaw/workspace/cryptoPan/logs/cron-health.log
```

---

## 4. fnOS / 飞牛 NAS 专项

### 4.1 飞牛特殊性

飞牛（fnOS）有几个值得注意的点：

| 现象 | 处理 |
|------|------|
| 文件管理器上传时用 `.~#0` 临时文件再 rename | **当前不处理**，大文件上传可能留临时文件残留 |
| Web UI 拉文件列表频繁 stat | ✅ Getattr 是 O(1)，性能 OK |
| 默认 SFTP/SMB 服务跑在 root | 你的 mountPoint 必须在可写盘（`/vol1` 系列） |

### 4.2 飞牛上的挂载点选择

飞牛默认挂载点：
- `/vol1`, `/vol1000`, `/vol1001`... → 用户盘（推荐 mountPoint）
- `/vol2` ~ `/vol99` → 系统盘（**不要挂载到这**）

### 4.3 飞牛自动挂载云盘

cryptoPan 假设云盘**已经挂载到本地**。飞牛场景：

```bash
# 选项 1：用飞牛自带的 alist 套件
# 飞牛应用中心 → 安装 alist → 配置云盘 → 挂载到 /vol1000/cloud/xxx

# 选项 2：用 rclone（SSH 进飞牛后）
rclone mount aliyun: /vol1000/cloud/aliyun --daemon --vfs-cache-mode full

# 选项 3：用 clouddrive2
# 飞牛应用中心 → 安装 clouddrive2 → 配置
```

**注意**：云盘挂载服务必须**比 cryptoPan 早启动**。我们的 systemd unit 已经 `After=network-online.target`，如果云盘挂载有专门的 service，要加 `After=cloud-mount.service`。

### 4.4 飞牛 + SMB/NFS 共享

如果你要把 `/vol1/encrypted-vault` 通过 SMB 共享给局域网：

```bash
# /etc/samba/smb.conf 加：
[encrypted]
   path = /vol1/encrypted-vault
   browseable = yes
   read only = no
   guest ok = no
   valid users = @smbusers
```

注意：SMB 服务会高频 stat，FUSE Getattr 是 O(1) 但**不是零开销**。如果 SMB 客户端很多（>10 个），可能需要把缓存逻辑再优化。

---

## 5. 升级

```bash
# 1. 备份当前
sudo cp /usr/local/bin/cryptopan /usr/local/bin/cryptopan.bak.$(date +%Y%m%d)
sudo cp /etc/cryptopan/cryptopan.yaml /etc/cryptopan/cryptopan.yaml.bak.$(date +%Y%m%d)

# 2. 拉新代码 + 编译
cd /home/jjrex/.openclaw/workspace/cryptoPan
git pull
go build -o cryptopan ./cmd/cryptopan

# 3. 跑测试
go test ./...
bash scripts/e2e_test.sh

# 4. 停服务 → 替换 → 启动
sudo systemctl stop cryptopan
sudo cp cryptopan /usr/local/bin/
sudo systemctl start cryptopan
sudo systemctl status cryptopan
```

详细回滚流程见 [RUNBOOK.md §4](RUNBOOK.md#4-升级与回滚)。

---

## 6. 卸载

```bash
# 1. 停止服务
sudo systemctl disable --now cryptopan

# 2. 卸载 FUSE（如果还在挂）
sudo cryptopan unmount /vol1/encrypted-vault

# 3. 删除文件
sudo rm /etc/systemd/system/cryptopan.service
sudo rm -rf /usr/local/bin/cryptopan
sudo rm -rf /etc/cryptopan

# 4. 清云盘（慎重！会删所有数据）
sudo rm -rf /vol1000/cloud/aliyun/.cpm/

sudo systemctl daemon-reload
```

---

## 7. 文档索引

| 文档 | 用途 |
|------|------|
| [README.md](../README.md) | 项目总览、性能、威胁模型 |
| [DEPLOY.md](DEPLOY.md) | 部署指南（本文档） |
| **[RUNBOOK.md](RUNBOOK.md)** | **运维手册（巡检 / 故障 / 应急 / 监控）** |
| [DESIGN.md](DESIGN.md) | 设计细节（文件格式、索引、FUSE 节点） |
| [EXPERIENCE.md](EXPERIENCE.md) | 开发经验（FUSE 踩坑、go-fuse v2） |
| [REQUIREMENTS.md](REQUIREMENTS.md) | 需求来源和场景 |
| [CHANGELOG.md](CHANGELOG.md) | 版本历史 |

---

**最后更新**：2026-06-15（v0.1.0）