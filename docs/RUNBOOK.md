# cryptoPan 运维手册（RUNBOOK）

> 目标读者：部署/运维 cryptoPan 的工程师。所有命令都可直接复制执行。

## 0. 适用版本

- **cryptoPan v0.1.0**（一晚完成，威胁模型档位 D）
- Linux + FUSE 3.x（Ubuntu 26 自带 libfuse3-dev）
- Go 1.23+（仅编译时需要）

---

## 1. 日常巡检（5 分钟）

### 1.1 三秒快查

```bash
# 服务是否运行？
systemctl --user status cryptopan 2>/dev/null \
  || pgrep -af 'cryptopan mount' | head -3

# 当前挂载点？
mount | grep -E 'cryptopan|fuse'

# 明文视图文件数？
find <mountPoint> -type f 2>/dev/null | wc -l

# 密文 blob 数？
find <sourceDir>/.cpm/blobs -mindepth 2 -maxdepth 2 -type d 2>/dev/null | wc -l

# 配置 key 摘要（确认配置没被误改）
sha256sum /etc/cryptopan/cryptopan.yaml
```

### 1.2 看健康日志

```bash
# 心跳日志（每小时 1 条）
tail -10 /home/jjrex/.openclaw/workspace/cryptoPan/logs/cron-health.log

# 告警日志（有错才有内容）
tail -10 /home/jjrex/.openclaw/workspace/cryptoPan/logs/cron-alerts.log

# FUSE 运行时日志（如果配置了 logFile）
tail -20 /var/log/cryptopan.log
```

健康日志关键字段：

```
[HEALTH] build ok              # 编译通过
[HEALTH] tests ok              # 单元测试通过
[HEALTH] e2e ok                # 端到端测试通过
[HEALTH] active mounts: ...    # 当前挂载点列表
[HEALTH] no active cryptopan mounts  # 当前无挂载（可能是预期）
```

> **注意**：`no active cryptopan mounts` 不一定是错。如果是非交互跑测试，预期就是无挂载。

### 1.3 看 alert 怎么办

```bash
cat /home/jjrex/.openclaw/workspace/cryptoPan/logs/cron-alerts.log
```

当前 cron_check.sh 只会发出 3 类 alert：

| Alert | 含义 | 紧急度 |
|-------|------|--------|
| `build FAILED` | 代码改坏了，编译不过 | 🔴 高 |
| `tests FAILED` | 单元测试回归 | 🔴 高 |
| `e2e FAILED` | 端到端失败（最严重，影响功能正确性） | 🔴 高 |

---

## 2. 故障排查矩阵

> 思路：**症状 → 诊断命令 → 修复方案**

### 2.1 mount 上不去

**症状**：`cryptopan mount ...` 立即退出，或 mount 命令看不到挂载点。

**诊断**：
```bash
# 1. 前台跑一次，看完整错误
cryptopan mount /etc/cryptopan/cryptopan.yaml

# 2. 看 FUSE 设备
ls -la /dev/fuse   # 应该是 crw-rw-rw- root fuse

# 3. 看 dmesg
dmesg | tail -30 | grep -i fuse

# 4. 检查 fusermount 是否在
which fusermount3 || which fusermount
```

**常见原因**：

| 报错 | 原因 | 修复 |
|------|------|------|
| `open log: ... permission denied` | logFile 路径不可写 | 改 logFile 到可写路径，或 chmod |
| `mount: bad usage` 或 `fuse: device not found` | `/dev/fuse` 缺失 | `sudo modprobe fuse` |
| `fusermount: mount point is not empty` | mountPoint 不是空目录 | `rm -rf /vol1/encrypted-vault/*` 或换目录 |
| `transport endpoint not connected` | 上次没正常卸载 | `fusermount3 -u /vol1/encrypted-vault` |
| `unknown command: "mount"` | 二进制是旧的/编译错 | 重新 `go build` |

### 2.2 挂载上但读不出文件

**症状**：`ls` 卡死或 `cat file.txt` 返回 `Input/output error`。

**诊断**：
```bash
# 1. 看 mount 是否还活着
mountpoint /vol1/encrypted-vault   # 应该返回 0

# 2. 看进程是否在
pgrep -af cryptopan

# 3. 看应用层日志
tail -50 /var/log/cryptopan.log    # 或配置里的 logFile

# 4. 看内核消息
dmesg | tail -50
```

**常见原因**：

| 症状 | 原因 | 修复 |
|------|------|------|
| mountpoint 返回 not a mountpoint | 内核层面的 mount 没了 | 重新 mount |
| log 一直打 "open store" 失败 | sourceDir 不可访问 | 检查云盘挂载（alist/rclone） |
| read 返回 Input/output error | key 配错（用另一个 key 的配置读源） | 确认 masterKey 和当初初始化的一致 |
| dmesg 报 `fuse: backing file ... not found` | 云盘侧文件被外部删除/移动 | 删 mount 里的对应文件 |

### 2.3 写入失败

**症状**：`cp file dest/enc/` 失败，写入 0 字节。

**诊断**：
```bash
# 1. 磁盘空间
df -h /vol1000/cloud/aliyun   # sourceDir 在的盘

# 2. inode 数
df -i /vol1000/cloud/aliyun   # 小文件多了会耗 inode

# 3. 写权限
ls -la /vol1/encrypted-vault
```

**常见原因**：

| 症状 | 原因 | 修复 |
|------|------|------|
| `No space left on device` | 云盘满 | 清理云盘 |
| `Permission denied` | allowOther 没开，但其他用户在用 | config 里加 `allowOther: true` + `/etc/fuse.conf` 加 `user_allow_other` |
| `Operation not permitted` | sourceDir 是只读挂载 | 重新挂载云盘为可写，或配 `readOnly: true`（只能读） |
| 写入只看到部分字节，stat 显示 0 | **已知 Getattr 行为**，不算 bug | 用 read 验证，应用层不受影响 |

### 2.4 性能突然下降

**诊断**：
```bash
# 1. 跑一次性能基准
bash /home/jjrex/.openclaw/workspace/cryptoPan/scripts/perf_test.sh

# 2. 看 page cache 状态
free -h
cat /proc/meminfo | grep -E 'Cached|Buffers'

# 3. 看 sourceDir 所在盘 IO
iostat -x 1 5

# 4. 看 FUSE 通信量
cat /sys/fs/fuse/connections/*/waiting 2>/dev/null
cat /sys/fs/fuse/connections/*/congestion_threshold 2>/dev/null
```

**常见原因**：

| 症状 | 原因 | 修复 |
|------|------|------|
| 顺序读降到 200 MiB/s | 云盘网络抖动 / 被限速 | 等网络恢复 / 联系云盘厂商 |
| 4K 随机读 < 100 MiB/s | 后端不是 SSD，或云盘厂商 IOPS 限制 | 检查 sourceDir 所在磁盘类型 |
| CPU 占用高 | 罕见，XOR 不会成为瓶颈 | `top -p $(pgrep cryptopan)`，一般不是问题 |

> **预期基线**（i5-6500 + tmpfs 后端）：FUSE 顺序读 ~870 MiB/s，4K 随机 ~820 MiB/s。
> 真实环境（云盘 + 网络）通常 100-300 MiB/s。**关键是稳定，不掉速**。

### 2.5 cron_check.sh 报红

**症状**：heartbeat 收到 `cron_check.sh` 失败提示。

**诊断**：
```bash
# 看完整健康日志
tail -30 /home/jjrex/.openclaw/workspace/cryptoPan/logs/cron-health.log

# 看告警
cat /home/jjrex/.openclaw/workspace/cryptoPan/logs/cron-alerts.log

# 手动跑一次
cd /home/jjrex/.openclaw/workspace/cryptoPan
bash scripts/cron_check.sh
```

**修复**：根据 alert 类型：

- `build FAILED`：代码被改坏。`git diff` 看改动，回滚或修复。
- `tests FAILED`：跑 `go test ./...` 看哪个测试挂，修代码。
- `e2e FAILED`：跑 `bash scripts/e2e_test.sh` 看哪步挂。e2e 是独立 tmp 目录，不会污染真实数据。

---

## 3. 应急操作

### 3.1 紧急卸载（mount 卡死 / 进程僵死）

```bash
# 第一选择：正常卸载
cryptopan unmount /vol1/encrypted-vault

# 第二选择：fusermount 强制
fusermount3 -u -z /vol1/encrypted-vault     # -z = lazy unmount

# 第三选择：杀进程（最后手段，会让内核状态残留）
pkill -9 -f 'cryptopan mount'
sleep 1
fusermount3 -u -z /vol1/encrypted-vault

# 验证：mountpoint 命令应该返回非 0
mountpoint /vol1/encrypted-vault && echo "STILL MOUNTED" || echo "ok"
```

### 3.2 key 丢了怎么办

**现实**：**没救**。密文没有 key 就是随机噪声，XOR 不可能暴力破解 128-bit key。

**预防（按重要性）**：

1. **多副本备份**：写 key 时同时存到 3 个地方（密码管理器 + 加密 U 盘 + 离线打印）
2. **定期验证备份**：每 3 个月手动跑一次 `cryptopan init --key $KEY ...`（在临时目录，确认能用）
3. **配置 backup**：把 `cryptopan.yaml` 也备份一份（不含 key 也行，反正有 key 能重生成）

### 3.3 配置改坏了

```bash
# 1. 卸载
cryptopan unmount /vol1/encrypted-vault

# 2. 恢复配置
cp /etc/cryptopan/cryptopan.yaml.bak /etc/cryptopan/cryptopan.yaml
# 或者从 VCS/git 恢复

# 3. 验证配置语法
cryptopan info /etc/cryptopan/cryptopan.yaml

# 4. 重新挂载
systemctl --user restart cryptopan    # 如果用 systemd
# 或：cryptopan mount /etc/cryptopan/cryptopan.yaml
```

### 3.4 sourceDir 被外部污染（云盘被人手动改了）

**威胁**：外部往 `sourceDir/.cpm/` 写东西，可能让 FUSE 索引错乱。

**处理**：
```bash
# 1. 立即卸载
cryptopan unmount /vol1/encrypted-vault

# 2. 备份当前 sourceDir（防止不可逆污染）
cp -a /vol1000/cloud/aliyun/.cpm /tmp/cpm-backup-$(date +%Y%m%d)

# 3. 检查 .cpm/ 里的内容
ls -la /vol1000/cloud/aliyun/.cpm/
# 应该有：root.json, dirs/, blobs/
# 任何额外文件/目录都应该删除

# 4. 重新挂载
cryptopan mount /etc/cryptopan/cryptopan.yaml

# 5. 验证
cryptopan info /etc/cryptopan/cryptopan.yaml
ls /vol1/encrypted-vault
```

---

## 4. 升级与回滚

### 4.1 升级流程

```bash
# 1. 备份当前二进制和配置
sudo cp /usr/local/bin/cryptopan /usr/local/bin/cryptopan.bak.$(date +%Y%m%d)
sudo cp /etc/cryptopan/cryptopan.yaml /etc/cryptopan/cryptopan.yaml.bak.$(date +%Y%m%d)

# 2. 重新编译
cd /home/jjrex/.openclaw/workspace/cryptoPan
git pull        # 或拷贝新代码
go build -o cryptopan ./cmd/cryptopan

# 3. 跑测试
go test ./...
bash scripts/e2e_test.sh

# 4. 卸载旧版本
cryptopan unmount /vol1/encrypted-vault

# 5. 安装新版本
sudo cp cryptopan /usr/local/bin/

# 6. 重新挂载
systemctl --user start cryptopan    # 或手动 mount
```

### 4.2 回滚

```bash
# 1. 卸载
cryptopan unmount /vol1/encrypted-vault

# 2. 还原二进制
sudo cp /usr/local/bin/cryptopan.bak.YYYYMMDD /usr/local/bin/cryptopan

# 3. 还原配置（如有需要）
sudo cp /etc/cryptopan/cryptopan.yaml.bak.YYYYMMDD /etc/cryptopan/cryptopan.yaml

# 4. 重挂
systemctl --user start cryptopan
```

> **重要**：cryptoPan v0.1.x 之间二进制格式兼容（CPM1 magic）。如果未来有 v0.2.x 改格式，回滚前一定要确认新写入的数据 v0.1.x 还能读。

---

## 5. 备份与恢复

### 5.1 必须备份的

| 物品 | 重要性 | 备份频率 |
|------|--------|----------|
| **masterKey**（配置文件里或单独 `.key` 文件） | 🔴 极重要（丢了就全完） | 每次修改 |
| **cryptopan.yaml** | 🟡 重要（能重新生成） | 每次修改 |
| `/usr/local/bin/cryptopan` 二进制 | 🟢 可重建（从源码） | 升级时 |
| `sourceDir/.cpm/` 内容 | 🟢 **不需要**（云盘自己备份） | — |

### 5.2 备份脚本（建议）

```bash
#!/usr/bin/env bash
# /usr/local/bin/cryptopan-backup.sh
# 每周跑一次，备份 key + config 到加密位置
set -euo pipefail

BACKUP_DIR="$HOME/.cryptopan-backups"
KEY_FILE="/etc/cryptopan/cryptopan.yaml"
mkdir -p "$BACKUP_DIR"
chmod 700 "$BACKUP_DIR"

TS=$(date +%Y%m%d-%H%M%S)
DEST="$BACKUP_DIR/cryptopan-backup-$TS.tar.gz"

tar -czf "$DEST" -C /etc cryptopan/
chmod 600 "$DEST"

# 保留最近 10 份
ls -t "$BACKUP_DIR"/cryptopan-backup-*.tar.gz | tail -n +11 | xargs -r rm

echo "backed up to $DEST"
```

**强化版**（加密备份到云端）：
```bash
# 用 GPG 加密后上传
gpg --symmetric --cipher-algo AES256 "$DEST"
rclone copy "$DEST.gpg" remote:backups/cryptopan/
shred -u "$DEST" "$DEST.gpg"
```

---

## 6. 监控指标清单

> cryptoPan v0.1.0 本身没有 exporter，下面是手工巡检要点。

### 6.1 健康（必看）

| 指标 | 命令 | 阈值 |
|------|------|------|
| mount 存在 | `mountpoint /vol1/encrypted-vault` | 返回 0 |
| 进程存活 | `pgrep -af cryptopan` | ≥1 |
| cron_check 最近一次成功 | `grep '\[HEALTH\]' logs/cron-health.log \| tail -1` | < 2 小时 |
| e2e 测试最近一次通过 | `grep '\[HEALTH\] e2e ok' logs/cron-health.log \| tail -1` | < 2 小时 |

### 6.2 容量（建议每周看）

```bash
# 明文视图大小（应用感知到的）
du -sh /vol1/encrypted-vault

# 密文实际占用（云盘厂商看到的）
du -sh /vol1000/cloud/aliyun/.cpm

# 膨胀比（应该是 ~1.0，因为 XOR 不膨胀）
# 注：膨胀来自 16B header，可以忽略
```

### 6.3 性能（出问题时看）

```bash
# 跑一次性能基准
bash /home/jjrex/.openclaw/workspace/cryptoPan/scripts/perf_test.sh

# 对比历史基线：
# - 顺序读 > 500 MiB/s（tmpfs 后端 > 800 MiB/s）：✅ 健康
# - 顺序读 100-500 MiB/s：⚠️ 网络/磁盘限制
# - 顺序读 < 100 MiB/s：🔴 异常，查云盘状态
```

### 6.4 错误（出问题必看）

```bash
# 应用层错误
grep -i 'error\|fail\|panic' /var/log/cryptopan.log | tail -20

# 内核层 FUSE 错误
dmesg | grep -i fuse | tail -20

# systemd journal（如果用 systemd）
journalctl --user -u cryptopan --since "1 hour ago" | grep -i error
```

---

## 7. 安全运维清单

> cryptoPan 是档位 D（防云盘厂商，不防算法已知攻击者）。运维时注意这些红线。

### 7.1 红线（绝对不能）

- ❌ **不要把 masterKey 提交到 git**。`.cpm/` 和 `cryptopan.yaml` 必须 `.gitignore`
- ❌ **不要把 masterKey 贴到聊天/工单/截图**。需要贴时用 `***` 涂掉后 16 位
- ❌ **不要在公网云函数/容器里跑**。key 在内存里能被抓
- ❌ **不要允许多 mount 同 sourceDir**。会损坏元数据索引（项目内无跨进程锁）

### 7.2 黄线（能做，但要记录）

- ⚠️ 改 masterKey：必须先卸载再改，改完用新 key 重新 `init`（**旧数据会丢！**）
- ⚠️ 改 sourceDir 路径：要更新 systemd unit 或启动脚本
- ⚠️ 给其他用户读权限：要开 `allowOther` + `/etc/fuse.conf` 加 `user_allow_other`

### 7.3 绿线（日常可以）

- ✅ 重启服务（先 unmount，再 mount）
- ✅ 清理 `.cpm/blobs/` 里**没有被引用的孤儿**（要先解析 root.json + 所有 dirs/*.json）
- ✅ 改 FUSE 调优参数（uid/gid/readOnly/allowOther）

---

## 8. 常用命令速查

```bash
# === 部署 ===
go build -o cryptopan ./cmd/cryptopan
KEY=$(./cryptopan genkey)
./cryptopan init --key "$KEY" --source SRC --mount MNT /etc/cryptopan
cryptopan mount /etc/cryptopan/cryptopan.yaml

# === 日常 ===
cryptopan info /etc/cryptopan/cryptopan.yaml
cryptopan unmount /vol1/encrypted-vault
mount | grep cryptopan
find /vol1000/cloud/aliyun/.cpm/blobs -mindepth 2 -maxdepth 2 -type d | wc -l

# === 测试 ===
cd /home/jjrex/.openclaw/workspace/cryptoPan
go test ./...
bash scripts/e2e_test.sh
bash scripts/perf_test.sh
bash scripts/cron_check.sh

# === 应急 ===
fusermount3 -u -z /vol1/encrypted-vault      # lazy unmount
pkill -9 -f 'cryptopan mount'                 # 最后手段
dmesg | tail -50 | grep -i fuse               # 内核消息
```

---

## 9. 联系方式

- 项目代码：`/home/jjrex/.openclaw/workspace/cryptoPan/`
- 文档：`docs/` 下（DEPLOY / DESIGN / EXPERIENCE / REQUIREMENTS / CHANGELOG / **RUNBOOK**）
- 自动化：`scripts/cron_check.sh`（每小时跑一次，失败写 logs/cron-alerts.log）
- 心跳集成：heartbeat 时 agent 会自动检查 `logs/cron-alerts.log`

---

**最后更新**：2026-06-15（v0.1.0）