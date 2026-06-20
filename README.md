# cryptoPan

> 单 key + XOR 混淆的云盘加密透传守护进程。Docker 镜像方式部署，**Ubuntu / fnOS / 群晖 / 极空间 / 任何 Linux 通吃**。
> 性能优先：只让云盘厂商"看不到内容"，不防国家级攻击者。

## 一句话

把挂载到 fnOS 的云盘目录（如 `/vol1000/cloud/aliyun`）当成"密文后端"，本地挂载出
一个明文视图（如 `/vol1/encrypted-vault`）。所有写到明文视图的文件在底层都是随机
字节，云盘厂商既看不到文件类型也读不到内容。

## 性能（实测，1 GiB 随机数据）

| 路径 | 吞吐 |
|---|---|
| 冷读 1 MiB 块 (FUSE) | **868 MiB/s** |
| 冷读 128 KiB 块 | **872 MiB/s** |
| 冷读 4 KiB 块 | **819 MiB/s** |
| 热读 (page cache) | **814 MiB/s** |
| 直接读密文（绕开 FUSE） | 8752 MiB/s（tmpfs 上限） |
| 密文熵 | 7.9998 bits/byte |

**XOR 本身**：约 1.7 GB/s（i5-6500 无 AES-NI），是磁盘/网络的 10-100 倍，
**永远不是瓶颈**。瓶颈在底层 tmpfs/磁盘速度。

## 加密方案（威胁模型档位 D）

> 设计目标：让云盘厂商读不到文件内容、识别不了文件类型、做不了去重、压不密。
> 不防：知道算法的攻击者、暴力破解（key 在配置文件里是单 key 短密钥）。

| 维度 | 方案 |
|---|---|
| 算法 | 文件级 XOR：`cipher[i] = plain[i] XOR key[i % keyLen]` |
| key | 16 字节（128-bit）hex 字符串，配置文件保存 |
| 文件头 | 16 字节明文：`[4B magic "CPM1"][4B reserved][8B origSize uint64 LE]` |
| 文件体 | 密文（与明文等长） |
| 文件名 | 16 字节随机 hex 命名：`blobs/{hash}/data.bin` |
| 目录索引 | `dirs/{dirHash}.json`，dirHash = sha256(目录路径)[:8] |
| 父索引更新 | 每次 Create/Write/Release 原子写入 |

**为什么"够用"：**
- 密文熵 7.9998/8.0 → 云盘无法识别文件类型、无法做内容压缩、无法 dedup
- 文件名是 16 字节随机 → 云盘看不到原文件名
- 目录结构扁平 → 云盘看不到你的目录树
- XOR 无认证 → 视频坏帧就让播放器处理；不防恶意篡改

## 快速上手（Docker 方式，推荐）

```bash
# 1. 创建部署目录 + 生成 master key
mkdir -p ~/cryptopan/secrets
head -c 32 /dev/urandom | base64 > ~/cryptopan/secrets/master.key
chmod 600 ~/cryptopan/secrets/master.key
cat ~/cryptopan/secrets/master.key  # ⚠️ 备份这个 key！丢了数据就没了

# 2. 写 .env（改两个路径！）
cat > ~/cryptopan/.env <<EOF
CRYPTOPAN_CIPHERTEXT_DIR=/mnt/cloud/webdav-mount/cryptopan
CRYPTOPAN_PLAINTEXT_DIR=/home/jjrex/cryptopan-vault
CRYPTOPAN_KEY_FILE=./secrets/master.key
EOF

# 3. 写 docker-compose.yml（复制本仓库里的 docker-compose.yml）

# 4. 启动
cd ~/cryptopan && docker compose up -d

# 5. 使用
echo "hello" > /home/jjrex/cryptopan-vault/test.txt
sleep 1
ls /mnt/cloud/webdav-mount/cryptopan/.cpm/blobs/  # 加密 blob 出现
```

完整跨平台部署指南（Ubuntu / fnOS / 群晖 / 极空间）见 **[docs/DOCKER_DEPLOYMENT.md](docs/DOCKER_DEPLOYMENT.md)**。

## 快速上手（裸 binary，开发者用）

```bash
# 1. 编译
cd /home/jjrex/.openclaw/workspace/cryptoPan
go build -o cryptopan ./cmd/cryptopan

# 2. 生成 key（保存下来！丢了数据就没了）
./cryptopan genkey
# 输出形如：a3f1e8b2c4d6e9f0a1b2c3d4e5f6a7b8

# 3. 初始化配置
./cryptopan init \
  --ciphertext /mnt/cloud/aliyun \
  --plaintext /tmp/vault \
  /tmp/cryptopan

# 4. 启动 sync 守护进程（v0.4.0+，userspace，不需要 FUSE/CAP_SYS_ADMIN）
./cryptopan sync /tmp/cryptopan/cryptopan.yaml

# 5. 使用
echo "hello" > /tmp/vault/test.txt
sleep 1
ls /mnt/cloud/aliyun/.cpm/blobs/  # 加密 blob 出现
cat /tmp/vault/test.txt  # 看到明文
```

## 配置示例

```yaml
# cryptopan.yaml (v0.4.0+)
masterKey: "a3f1e8b2c4d6e9f0a1b2c3d4e5f6a7b8"   # 32 hex chars = 16 bytes
ciphertextDir: "/mnt/cloud/aliyun"                  # 密文后端
plaintextDir:  "/tmp/vault"                         # 明文视图
logFile: "/var/log/cryptopan.log"                   # 日志
sync:
  debounceMs: 500                                   # fsnotify debounce
  conflictPolicy: "mtime-newer-wins"                # 冲突解决
  scanIntervalSeconds: 60                           # 全量重扫间隔
```

**字段名变更（v0.4.0）**：`sourceDir` → `ciphertextDir`，`mountPoint` → `plaintextDir`。
旧名字仍兼容。

## 目录结构（云盘上看到的样子）

```
/vol1000/cloud/aliyun/            # 用户配置的 sourceDir
└── .cpm/                          # cryptopan 私有目录
    ├── root.json                  # 根目录索引
    ├── dirs/
    │   ├── 3a7f...8b.json         # 子目录索引（hash= sha256(path)[:8]）
    │   └── ...
    └── blobs/
        └── 5e1a9f...7c/
            └── data.bin           # 16B header + 密文
```

`ls /vol1000/cloud/aliyun/.cpm/blobs/` 看到的就是一堆 `5e1a9f...7c` 命名的目录，
里面只有一个 `data.bin`。**完全无法推断原文件是什么**。

## 项目结构

```
cryptoPan/
├── cmd/cryptopan/main.go       # CLI 入口
├── internal/
│   ├── crypto/xor.go           # XOR 加密 + 文件头编解码
│   ├── store/store.go          # 索引 + blob 存储后端
│   ├── fuse/fs.go              # FUSE 文件系统（go-fuse v2）
│   ├── config/config.go        # YAML 配置加载
│   └── logx/logx.go            # 简单日志
├── scripts/
│   ├── e2e_test.sh             # 端到端测试（write+read+blob+dir+unmount）
│   └── perf_test.sh            # 性能基准
├── docs/                       # 部署 / 设计 / 经验
├── go.mod
└── cryptopan                   # 编译产物
```

## 子命令

| 命令 | 用途 | 推荐 |
|---|---|---|
| `genkey [-bytes N]` | 生成随机 hex key，默认 16 字节 | ✅ |
| `init <configDir> --key <hex> --ciphertext <dir> --plaintext <dir>` | 生成 config.yaml | ✅ |
| `sync <configPath>` | **v0.4.0+ 启动双向同步守护进程**（userspace，不需要 FUSE） | ✅ 推荐 |
| `serve <configPath> [--port 8080] [--bind 127.0.0.1] [--web-user X --web-password Y]` | **v0.6.0+ 启动 sync + Web UI**（单进程） | ✅ 推荐（Docker） |
| `mount <configPath>` | v0.1-v0.3 旧版 FUSE 挂载，保留作参考 | ⚠️ deprecated |
| `unmount <mountPoint>` | 卸载旧版 FUSE（fusermount3 -u） | ⚠️ deprecated |
| `info <configPath>` | 查看 vault 状态 | ✅ |

## 测试

```bash
go test ./...                    # 单元测试
bash scripts/e2e_test.sh         # 端到端 FUSE 测试
bash scripts/perf_test.sh        # 性能基准
```

## 部署方式

### 推荐：标准 Docker 镜像（v0.5.0+）

**一次构建，多环境跑**（Ubuntu / fnOS / 群晖 / 极空间 / 任何 Linux）：

```bash
# Ubuntu
git clone https://github.com/jjrex/cryptopan
cd cryptopan && bash deploy/ubuntu.sh

# 飞牛 fnOS（从 Ubuntu SSH 过去）
FNOS_HOST=jjrex@192.168.99.3 bash deploy/fnos.sh
```

镜像：`ghcr.io/jjrexwang/cryptopan:v0.6.1`（多架构 linux/amd64 + linux/arm64）。

**不需要 FUSE 设备、不需要 `CAP_SYS_ADMIN`**——v0.4.0 改成 userspace sync 守护进程。

完整部署指南见 **[docs/DOCKER_DEPLOYMENT.md](docs/DOCKER_DEPLOYMENT.md)**。

### 不推荐：fpk 模式（v0.2-v0.3.1，已停止维护）

fnOS 第三方 fpk 部署存在根本性 ACL 限制（不能写 `/vol02/1000-1-*` 子目录、需要 sudoers workaround 等）。
**强烈建议迁移到 Docker 模式**。详见 [docs/EXPERIENCE.md 第 26 节](docs/EXPERIENCE.md)。

### 历史：裸 binary + systemd（v0.4.0+ sync 模式）

需要环境：
- Linux（Ubuntu 26 / Debian / CentOS 任意发行版）
- 运行时：**不需要 FUSE，不需要 root 权限**（v0.4.0 userspace sync）
- Go 1.23+ 仅编译时需要

完整步骤（含 systemd 单元、fnOS 专项、用户/组权限）见 **[docs/DEPLOY.md](docs/DEPLOY.md)**。

## 文档

| 文档 | 内容 |
|------|------|
| [README.md](README.md) | 本文档：项目总览、性能、威胁模型、快速上手 |
| [docs/DOCKER_DEPLOYMENT.md](docs/DOCKER_DEPLOYMENT.md) | **Docker 部署指南**（v0.5.0+ 推荐）：架构、跨平台、配置、安全、运维、**Web UI** |
| [docs/DEPLOY.md](docs/DEPLOY.md) | 裸 binary + systemd 部署（开发者 / 无 Docker 环境） |
| [docs/FPK_MIGRATION.md](docs/FPK_MIGRATION.md) | 老 fpk 迁移文档（v0.2-v0.3.1 已停止维护，迁移到 Docker） |
| [docs/RUNBOOK.md](docs/RUNBOOK.md) | 运维手册：巡检、故障排查、应急、监控、备份 |
| [docs/DESIGN.md](docs/DESIGN.md) | 设计：文件格式、索引、sync 守护进程、并发模型 |
| [docs/EXPERIENCE.md](docs/EXPERIENCE.md) | 开发经验：go-fuse v2 踩坑、FUSE 性能、fpk 死局、Docker 决策 |
| [docs/REQUIREMENTS.md](docs/REQUIREMENTS.md) | 需求来源和场景 |
| [docs/CHANGELOG.md](docs/CHANGELOG.md) | 版本历史 |

## 飞牛 fnOS 部署（v0.5.0+ 推荐 Docker 方式）

```bash
# 在 Ubuntu 工作站执行
FNOS_HOST=jjrex@192.168.99.3 bash deploy/fnos.sh
```

`deploy/fnos.sh` 会 SSH 到 fnOS 自动部署 docker compose + 镜像。
fnOS 上不需要应用中心，直接 dockerd 跑（fnOS 自带 dockerd）。

详细流程 + 历史 fpk 模式说明见 **[docs/DOCKER_DEPLOYMENT.md](docs/DOCKER_DEPLOYMENT.md)** + **[docs/FPK_MIGRATION.md](docs/FPK_MIGRATION.md)**（deprecated）。

## 运维速查

```bash
# 服务状态
systemctl status cryptopan
mount | grep cryptopan

# 健康/告警日志
tail /home/jjrex/.openclaw/workspace/cryptoPan/logs/cron-health.log
cat /home/jjrex/.openclaw/workspace/cryptoPan/logs/cron-alerts.log

# 应急卸载
fusermount3 -u -z /vol1/encrypted-vault
```

更详细的内容见 [docs/RUNBOOK.md](docs/RUNBOOK.md)。

## 安全 / 取舍说明

**这个方案故意放弃了什么：**
- 不防算法已知的攻击者（XOR 太弱）
- 不防暴力破解（key 短且单 key）
- 不防篡改（没有 MAC/GCM）
- 不防重命名攻击（文件 hash 改了原 hash 就丢了）

**为什么对云盘厂商够用：**
- 云盘厂商不会对你的文件做密码学分析
- 云盘厂商的目标：节省存储（压缩、dedup）、降低成本（转码）、合规（扫描）
- 上面这些都被完全加密打乱

**如果你需要更安全：** 换 AES-128-GCM 即可（仍在 "无感" 性能范围内）。改
`internal/crypto/xor.go` 即可，文件格式向后兼容（magic 还是 CPM1）。

## 已知限制

1. **Getattr 在 Write 后短暂过期**：FUSE 协议本身不在 Write 时更新 kernel 的 i_size
   缓存，导致 `stat` 看到的 size 短暂为 0；用 read() 仍然能读到正确数据。视频播放器
   走 read，不影响。
2. **不支持符号链接、xattr**：基础 FUSE 节点没实现。需要的话从 ClearVault 的
   `internal/fuse/fs.go` 移植。
3. **没有跨进程锁**：元数据索引用进程内 mutex。多实例 mount 同一 sourceDir 会
   损坏。单 mount 没问题（也是推荐用法）。

## License

MIT
