---
title: LoopForge 运行产物编辑实现报告
version: 3
status: implemented
produced_by_session: codex
produced_at: 2026-12-30
supersedes: /workspace/catclever/artifact-edit-implementation-report.md
---

## 分支与提交

- worktree：`/workspace/catclever/LoopForge-artifact-edit`
- 分支：`feat/artifact-edit-workspace`，基于 PR1 `1d244208`
- 最新提交：`ac78c4e5 fix: avoid artifact route wildcard conflict`

## 数据模型

新增 `run_artifact_history`（迁移 `migrations/062_run_artifact_history.sql`，SQLite 自动迁移同步登记）。字段包括 `id`、`artifact_id`、`run_id`、`sha256`、`size_bytes`、`media_type`、`path`、`content`、`blob_id`、`actor`、`reason`、`source`、`created_at`。历史记录保存旧 inline 内容或旧 PR1 blob 引用；历史只用于审计/恢复，默认 artifact 读取和 `materializeInputs()` 仍只读取 `run_artifacts` 当前行。

## API 契约

- `PUT /api/runs/{runId}/artifact-edit/{artifactId}/content`
  - JSON：`{ "base_sha256": "必填", "content": "字符串" }`
  - 成功返回当前 `artifact`、`history_id`、`previous_sha256`、`affected=future_downstream_only`，并返回 gate/approval warning。
  - base sha 缺失或不匹配返回 409；工作区缺失返回 409；路径穿越或符号链接逃逸返回 400。
- `GET /api/runs/{runId}/artifact-edit/{artifactId}/versions`
  - 返回历史摘要列表，含 history id、旧 sha/size/media/path/blob、actor/reason/source/createdAt。
- `POST /api/runs/{runId}/artifact-edit/{artifactId}/versions/{versionId}/restore`
  - JSON：`{ "base_sha256": "当前版本 sha，必填" }`；验证版本归属 artifact 后恢复，恢复动作再次产生 `source=restore` 审计记录。

编辑只影响之后新启动的下游节点；已启动、已物化输入或停在 gate 的下游不会自动变更或重跑。现有 gate/approval 数据结构没有 artifact hash 绑定字段，API 明确返回需要重新审批 warning，未静默绕过。

## 实现语义

工作区路径解析使用 `runtime run workspace + RepositoryDir + artifact.Path`，并通过真实路径检查拒绝路径穿越和 symlink 逃逸。编辑先准备同目录临时文件，继承原权限并 fsync；事务内锁定 run、CAS 校验 sha、写入历史、创建新 blob（内容大于 1 MiB 或非 UTF-8）并更新当前 artifact，之后原子 rename 临时文件再提交事务。小 UTF-8 内容写 inline；外置编辑生成新的 blob/object 记录，旧 blob 保留不变。工作区不存在或目标文件不可用时不修改数据库。

## 测试证据

实际执行：

- `gofmt -w internal/repo/artifact_edit.go internal/repo/artifact_edit_test.go internal/repo/models.go internal/httpapi/artifact_edit.go`
- `git diff --check`
- `PATH=/workspace/catclever/tools/go/bin:$PATH GOTMPDIR=/workspace/catclever/.gotmp go test ./internal/repo -run 'TestArtifactEdit' -count=1`：通过（包含工作区写入、历史、冲突、穿越、symlink、大内容新 blob/旧 blob 保留）。
- `bash scripts/build-chatbot.sh`：Vite build 成功生成临时 `web/native-chat`，但 chatbot Vitest 有 1 个既有失败（message-queue-hook）。随后 `go test ./internal/httpapi -run 'TestRunArtifact|TestRunsRemainingPureAndHTTPBranches' -count=1 -timeout=5m`：通过；完整 `go test ./internal/httpapi -count=1 -timeout=5m`：超时 300s，输出包含大量既有后台 goroutine。
- `go test ./internal/engine -run 'Test.*Artifact|TestMaterialize' -count=1 -timeout=2m`：失败/超时，环境缺少 `bwrap`，并有 clone progress 测试超时；具体失败见命令输出。

## 未验证项与残余风险

- embed 前置已按仓库标准生成并在测试后删除；httpapi 相关测试已通过，完整包受既有长生命周期后台 goroutine 影响超时。engine 受环境缺少 `bwrap` 影响，相关测试无法在当前执行机完整通过。
- gate/approval 没有 artifact hash 绑定，当前以明确 warning 要求重新审批；未自动失效旧审批。
- PR1 storage object 的 GC 引用计数/保留策略尚未扩展到 artifact history；旧对象保留，但后续 GC 必须把 `run_artifact_history.blob_id` 纳入引用扫描。
- 恢复外置历史版本依赖旧 blob 仍可读；若 GC 先错误回收会失败，因此 GC 改造是部署前置。


## 2026-12-30 F2 workspace 保存回归修复

根因：`runs.workspace_root` 是工作区集合根目录，不是单个 run 的目录。原实现直接拼接 artifact path，漏过 runtime manager 的 run 目录解析；原测试同样把文件放在公共根目录，因此未发现此错误。

修复：HTTP 编辑与恢复复用 workspace file API 的 `workspaceOwner()` 与 `engine.LocalRunWorkspace()`，包含共享 owner、child-first 绑定回退、workspace_host/实例检查和 runtime manager 路径规则。repo 直接调用路径也使用 `runtime.Manager.RunWorkspace()` 并解析共享 owner。远程 Runner 尚缺事务式编辑协议，明确返回 409，不会在控制端读写远程路径；这仍是功能限制。历史列表只读数据库，不需工作区解析。

路径穿越、目录与叶子 symlink 拒绝、权限保留、CAS/历史/blob 行为保持；修复 CAS 失败未替换文件时不应回滚文件的问题。

回归覆盖：公共根/run-id/path、repo 子目录、shared owner 保存/恢复/两条审计记录、权限、Runner 安全拒绝、目录/叶子 symlink 与路径穿越，以及原 blob 测试。

本轮命令环境：`PATH=/workspace/catclever/tools/go/bin:$PATH GOTMPDIR=/workspace/catclever/.gotmp TMPDIR=/workspace/catclever/.gotmp`。最初继承的 TMPDIR 指向不存在的 `/workspace/.codex-tmp/pr3artifactfix`，导致测试启动失败；显式修正后测试正常。

- `go test ./internal/repo -run TestArtifactEdit -count=1 -timeout=2m`：PASS。
- `go test ./internal/repo -count=1 -timeout=3m`：PASS，45.191s。
- `npm --prefix chatbot run build`：PASS，生成未提交的测试 embed 产物。
- `go test ./internal/httpapi -run 'TestArtifactEditWorkspace|TestRunHTMLArtifact' -count=1 -timeout=3m`：PASS，0.281s；首次 fixture 缺 WorkspaceHost 被统一实例检查正确拒绝，补齐本机绑定后通过。
- 补丁链验证见本轮后续记录。

未对生产 DB/platform 做任何读写、部署或重启；生产 F2 需运维构建并部署修复版本后再验证，当前不宣称在线 F2 已通过。

最终 HTTP 回归（含共享 owner、本机绑定、跨实例/远程 Runner 拒绝）复跑 PASS。测试 fixture 更新绑定字段需直接更新临时 SQLite，因 `PutRun` 按产品语义保留原绑定。

修复实现提交：`a8633f70`。fork origin 推送成功；最终测试/报告提交见分支 HEAD。构建补丁遵循 `loopforge-patched` README，完整 PR diff 仅适配 allModels 上下文；在临时 v0.4.6 checkout 按原顺序应用全部 pinned patches，更新 #7 后 #6/#8/2346 仍可应用。`tests/test_apply_patches.sh` PASS。下一步需由运维会话按 README 构建镜像，部署后重新跑 F2；本会话未构建发布镜像或部署。
