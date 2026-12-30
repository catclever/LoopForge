# 后端感知的大工作区 checkpoint 与手动保存

本开发线基于 v0.4.6 与当前完整补丁链；新增内容不包含 compact、迁移、清理 SQL、GC 或部署行为。未配置或身份校验失败时仍为压缩 512MiB、tar 流 2GiB、100000 条目；已验证外置 store 默认压缩 4GiB、tar 流 16GiB、500000 条目。inline 12MiB、RPC chunk 4MiB、流式 artifact 20MiB 不变。

## 配置

API、Worker 与 Runner 需要一致配置；所有值有限，零/负数/解析失败拒绝操作，不能表示无限。默认从环境按操作读取。

| 环境变量 | 默认 | 含义 |
|---|---|---|
| `AGENTFLOW_CHECKPOINT_MAX_COMPRESSED_BYTES` | SQL/兼容 536870912；外置 4294967296 | 每归档压缩字节，最高 1TiB |
| `AGENTFLOW_CHECKPOINT_MAX_TAR_BYTES` | SQL/兼容 2147483648；外置 17179869184 | 完整展开 tar 流含 header/padding，最高 16TiB |
| `AGENTFLOW_CHECKPOINT_MAX_ENTRIES` | SQL/兼容 100000；外置 500000 | 每归档条目，最高 1000000 |
| `AGENTFLOW_CHECKPOINT_STORE_MAX_BYTES` | 214748364800 | 受管存储/scratch/恢复父目录软预算，至少大于等于压缩上限 |
| `AGENTFLOW_CHECKPOINT_MIN_FREE_BYTES` | 67108864 | 最小可用磁盘空间，另预留一个最多 4MiB 写窗口 |
| `AGENTFLOW_CHECKPOINT_OPERATION_TIMEOUT` | 5m | 保存操作总预算 |
| `AGENTFLOW_CHECKPOINT_RESTORE_TIMEOUT` | 10m | 恢复操作总预算 |
| `AGENTFLOW_CHECKPOINT_TRANSFER_IDLE` | 5m | Runner transfer 无活动超时；仍需调用现有 Sweep |
| `AGENTFLOW_CHECKPOINT_SCRATCH_DIR` | `$TMPDIR/agentflow-checkpoint-transfers` | Runner 私有 scratch，绝对路径、0700；不要放进 run 工作区 |

示例（不是生产容量建议）：

```sh
AGENTFLOW_CHECKPOINT_MAX_COMPRESSED_BYTES=8589934592
AGENTFLOW_CHECKPOINT_MAX_TAR_BYTES=34359738368
AGENTFLOW_CHECKPOINT_STORE_MAX_BYTES=214748364800
AGENTFLOW_CHECKPOINT_MIN_FREE_BYTES=21474836480
AGENTFLOW_CHECKPOINT_OPERATION_TIMEOUT=60m
AGENTFLOW_CHECKPOINT_RESTORE_TIMEOUT=60m
AGENTFLOW_CHECKPOINT_TRANSFER_IDLE=15m
AGENTFLOW_CHECKPOINT_SCRATCH_DIR=/srv/loopforge-runner-checkpoint-tmp
```

目录必须位于有足够空间的 scratch/持久盘，不能使用小容量容器 `/tmp`。平台最终文件仍用 PR1 的 `AGENTFLOW_STORAGE_ROOT`。同机多个平台容器必须共享相同存储挂载和锁文件；目录保留 `.checkpoint-budget.lock`，禁止删除/重建活动锁。恢复目标的父目录也保留该元数据锁，失败只清恢复 staging。

## 传输与兼容

超过任一旧默认预算时，Engine 先查询 `checkpoint_capabilities`，必须获得 protocol 2 及不低于平台策略的压缩/展开/条目能力，然后发送完整策略；Runner 固定该 transfer 的策略。旧 Runner/Worker、不足能力或不遵守协商的 inline 响应明确失败，不退回 inline。兼容策略保留旧 Runner 的小快照 fallback；未协商的旧客户端在新 Runner 上仍受旧上限限制。

新写入仍只有文件+元数据，不回退 SQL。旧 SQL inline/chunks 继续读取，并受配置与旧 512MiB 上限两者的较小值保护；inline 在查询正文前检查 LENGTH。外置读取受新压缩策略保护。`WorkspaceCheckpointArchive` 这一兼容内存接口保持最多 512MiB，超出必须使用 streaming open；Engine 保存与恢复不使用该内存接口。

## 内存、磁盘与 lease

- capture/tar/gzip、校验、文件存储、4MiB 传输、恢复全部流式。校验只解析 tar 并丢弃正文，验证 gzip CRC、长度和路径/类型；不再额外解压一整份临时工作区。
- 路径与条目 map 随条目数增长；条目数单独有限。secret/exclude/Git tracked 例外及不能覆盖已有工作区的保护不变。
- 同目录使用跨进程 flock 串行写预算，开始统计既有文件；每操作 Meter 累计写入，最多每 4MiB 重查剩余空间，避免每个小文件反复全目录扫描。Runner append 每个 chunk 重新取得目录锁并盘点，未完成文件也计入预算。
- 预算是应用软保护，不是文件系统硬 quota；其他进程或不共享锁的旧版本仍可写盘。生产使用独立有界文件系统/project quota，store 与 workspace/MySQL 隔离。目录初始统计有元数据扫描开销；大量对象/超大条目数需压测。
- Engine 长保存/恢复每 20 秒检查并续 workspace lease；过期/丢 token/DB 失败则取消，不能复活过期 lease。恢复发布目录前再次检查 context。RPC 仍有 caller deadline、bounded 单消息和现有取消协议，不扩大 HTTP 20MiB envelope。
- 超限/磁盘不足/能力不足时保存失败，不更新 manifest、不授权清工作区、不回退 SQL。失败发布可能留下 PR1 prepared 文件，回收属于后续维护方案。

当前预算驱动使用 Unix statfs/flock；其他平台明确拒绝而不是跳过保护，非 Unix Runner 尚未验证。本 PR 面向当前 Linux 文件存储部署。

## 验证与上线

上线需另行授权；外置 store 的新默认值需要匹配平台/Worker/Runner，先显式设置旧限额验证兼容，再在独立测试卷调高参数。观测压缩/展开量、磁盘峰值与吞吐；源码、capture 临时文件、最终对象和恢复 staging 会同时占盘，软预算不代表整个宿主已预留最坏空间。

```sh
go test ./internal/checkpointpolicy ./internal/runtime -run 'Test.*Checkpoint|TestDiskBudget|TestDefaultAndFinite'
# 显式大 IO，至少数 GiB scratch，不能指向生产 store
TMPDIR=/scratch/loopforge-test AGENTFLOW_TEST_LARGE_CHECKPOINT=1 \
  go test ./internal/runtime -run '^TestLargeCheckpointOptInRoundTrip$' -v -timeout=10m
```

真实大测试分别使用不可压缩的 513MiB 内容和超过 2GiB 的可压缩内容，capture→校验→恢复→SHA 比对。普通 CI 默认跳过该测试。真实跨主机大传输/掉电/配额文件系统需另做部署验收。

回滚先恢复旧默认策略并处理已超过旧预算的对象；不能将 SQL-only 或不支持大对象的旧二进制当作安全回滚版。保留 PR1 兼容文件 reader 与大策略读取能力，禁止通过清 pointer 掩盖旧版无法读取的问题。

## 手动 API

`POST /api/runs/{id}/workspace/checkpoint` 使用现有登录与项目权限，并要求工作区写权限。运行不存在返回 404；只读用户返回 403；已清理返回 410；执行中、共享子工作区、活动终端/子任务/会话或 lease 冲突返回 409。共享子工作区应对 owner run 调用。成功返回 runID、status、storage_object_id、generation、sha256、bytes。操作同步完成，沿用 workspace lease、外置对象身份校验和预算；不会清理工作区或自动触发 compact。
