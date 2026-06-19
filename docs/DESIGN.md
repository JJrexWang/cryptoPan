# cryptoPan 设计文档

## 目标

> 飞牛（fnOS）上把已挂载的云盘做"加密透传"：云盘厂商读不到内容、做不了压缩、
> 做不了 dedup；本地挂载出明文视图，应用像操作普通目录一样读写。

性能优先级最高：4K 视频文件 50GB，加解密不能成为瓶颈。

## 威胁模型

**只防：云盘厂商**。
- 看到文件内容
- 识别文件类型（.mp4、.pdf、.iso...）
- 压缩文件
- 去重
- 服务端扫描
- 服务端转码

**不防：**
- 知道算法的攻击者（XOR 太弱）
- 暴力破解（key 16 字节明文存配置文件）
- 篡改（没 MAC）
- 跨用户重命名攻击

## 算法选择

| 算法 | XOR（档位 D）| AES-128-GCM | AES-256-GCM |
|---|---|---|---|
| 软件吞吐 | 1.7 GB/s | 1 GB/s | 1 GB/s |
| AES-NI 吞吐 | 1.7 GB/s | 6 GB/s | 4 GB/s |
| 安全性 | ★★ | ★★★★ | ★★★★★ |
| 防 dedup | ✓（密文熵 8.0）| ✓ | ✓ |
| 防压缩 | ✓ | ✓ | ✓ |
| 防篡改 | ✗ | ✓ | ✓ |
| 实现复杂度 | 100 行 | 200 行 | 200 行 |

**选 XOR 的理由：**
- 1.7 GB/s 软件速度 = 任何磁盘/网络下都"无感"
- 实现 100 行，零依赖（不依赖任何 cipher 库）
- 密文熵 7.9998 bits/byte，云盘压缩/去重/类型识别全废
- 用户明确说"我不在意安全"

## 文件格式

### 密文文件（16 字节头 + 等长密文）

```
┌──────────────────────────────────────────────┐
│ Header (16 bytes, 明文)                      │
│   [0..4)   magic    = "CPM1"                 │
│   [4..8)   reserved = 0x00000000             │
│   [8..16)  origSize = uint64 little-endian   │
├──────────────────────────────────────────────┤
│ Ciphertext (origSize bytes)                  │
│   cipher[i] = plain[i] XOR key[i % 16]       │
└──────────────────────────────────────────────┘
```

**为什么头明文：**
- 必须知道 origSize 才能 Getattr
- 不放头就得开两个文件，或者元数据存到外部（额外 I/O）
- 16 字节成本可忽略

**为什么用 random nonce？** 这次不用！XOR 不需要 nonce。
但**文件名用 16 字节随机 hex**，作用类似 nonce：
- 防 dedup（不同文件 → 不同 hash → 不同 blob 路径）
- 防文件名识别（云盘看不到原名）

### 目录索引

每个目录一个 JSON：

```json
{
  "version": 1,
  "entries": [
    {"name": "vacation.mp4", "hash": "5e1a9f...7c", "size": 12345, "mtime": 1700000000, "mode": 33188, "isDir": false},
    {"name": "subdir",      "hash": "",            "size": 0,     "mtime": 1700000000, "mode": 2147484141, "isDir": true}
  ]
}
```

文件名 `dirs/{dirHash}.json`：
- 根目录：`root.json`
- 其他：`dirs/3a7f8b2c.json`（dirHash = sha256(路径)[:8]）

**为什么按 dir 分文件：**
- 1000 个文件的目录，list 一次 = 读 1 个 JSON
- 写 1 个文件 = 更新 1 个父目录的 JSON
- 简单，可手动 cat 检查

**为什么不用 SQLite：** 一个轻量项目不需要 DB。文件级隔离在云盘上更鲁棒
（SQLite 一旦损坏整个 vault 都没了）。

## 存储布局

```
{config.sourceDir}/
└── .cpm/
    ├── root.json                        # 根目录索引
    ├── dirs/
    │   ├── 3a7f8b2c.json               # sha256("/foo")[:8]
    │   ├── 9b2e4d10.json               # sha256("/foo/bar")[:8]
    │   └── ...
    └── blobs/
        └── 5e1a9f...7c/                # 16 random bytes
            └── data.bin                 # 16B header + ciphertext
```

## FUSE 接口

| FUSE 操作 | 实现 |
|---|---|
| Lookup | 读父目录 JSON，找 entry |
| Readdir | 读目录 JSON，返回 entries + . .. |
| Getattr | 优先 FileHandle 的 origSize，其次读 header |
| Open | 创建 FileHandle（懒加载 blob） |
| Read | ensureBlob + parseHeader + ReadAt + XOR |
| Write | ensureBlob + parseHeader + WriteAt(XOR) |
| Release | 关闭 blob + 写新 header + 更新父索引 |
| Create | 生成 hash + PrepareBlob + 写 placeholder header + 插入索引 |
| Unlink | 删索引 entry + RemoveBlob |
| Rmdir | 检查空 + 删索引 entry |
| Rename | 新父目录 Insert + 老父目录 Remove |
| Mkdir | 父目录 Insert 目录 entry |
| Setattr | 改 size（truncate） + 改 mtime + 改 mode + 更新索引 |

## 性能分析

### XOR 吞吐（i5-6500，无 AES-NI）

```
BenchmarkXOR1M-4    1989    603867 ns/op    1736.44 MB/s
```

1.7 GB/s 永远不是瓶颈。

### FUSE 端到端

| 操作 | 速度 | 瓶颈 |
|---|---|---|
| 1 GiB 顺序读 (4K 块) | 819 MiB/s | tmpfs |
| 1 GiB 顺序读 (1M 块) | 868 MiB/s | tmpfs |
| 直接读密文（绕开 FUSE）| 8752 MiB/s | tmpfs |
| XOR 加密（单进程）| 1736 MiB/s | CPU |

**FUSE 开销**：约 10%（870 vs 8752）。来源是 FUSE 协议穿越（kernel ↔ userspace）。

### 优化空间（不做）

- `direct_io` 跳过 kernel page cache → 一般 5-10% 收益
- 预读 → kernel readahead 已经做了
- 并发读 → 单 FUSE 线程已经够用
- SIMD XOR → Go 编译器已经自动向量化

## 飞牛场景适配

**未实现（v0.1.0）：**
- .~# 临时文件模式
- 写入中 rename
- 顺序写检查

**为什么：**
- 用户用例是"读云盘上的大视频"为主，不是"通过 mount 上传"
- 如果要支持，写起来要参考 ClearVault 的 `internal/fuse/fs.go` 实现
- 一两天的额外工作量

## 升级路径

| 阶段 | 改动 | 性能影响 |
|---|---|---|
| v0.1.0（当前）| XOR，16 字节 key | 1.7 GB/s |
| v0.2.0 | 飞牛适配（.~#）| 不变 |
| v0.3.0 | AES-128-GCM（保留向后兼容）| 1-6 GB/s |
| v0.4.0 | S3 后端（用 S3 替代 Local）| 取决于网络 |
| v0.5.0 | 动态挂载（按需）| 不变 |

**v0.1.0 → v0.3.0 的兼容性：**
- magic 改 1 字节（如 CPM2）
- 老 v0.1.0 密文文件 = 新版本"用 XOR 算法"读
- 新版本密文 = 用 magic 字节决定算法
