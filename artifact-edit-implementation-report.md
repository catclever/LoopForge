---
title: LoopForge 运行产物编辑实现报告
version: 1
status: implemented
produced_by_session: codex
produced_at: 2026-12-29
---

## 分支与提交

- worktree：`/workspace/catclever/LoopForge-artifact-edit`
- 分支：`feat/artifact-edit-workspace`，基于 `1d244208`
- commit：`f66aa4ec feat: add run artifact workspace editing API`

## 改动

- `internal/repo/artifact_edit.go`：工作区路径安全校验、原子替换、sha 乐观锁、历史快照、恢复。
- `internal/repo/models.go`：`run_artifact_versions` 模型与 SQLite 自动迁移登记。
- `internal/httpapi/artifact_edit.go`、`server.go`：HTTP API。
- `migrations/062_run_artifact_versions.sql`：显式迁移。

## API 契约

- `PUT /api/runs/{runId}/artifacts/{artifactId}/content`，JSON `{base_sha256, content}`。
  成功返回当前 artifact、`history_id`、`previous_sha256`，并明确 `affected=future_downstream_only`。
- `GET .../versions` 返回历史版本列表（历史只用于审计/恢复）。
- `POST .../versions/{versionId}/restore`，JSON `{base_sha256}`；恢复会写回工作区并生成新的审计历史。
- 工作区缺失返回 409；路径穿越/符号链接逃逸返回 400；sha 不匹配返回 409。

## 语义与限制

当前文件是工作区真实文件；提交使用临时文件、保留权限、fsync 后原子 rename，并更新当前 artifact 的 content/sha/size。历史不参与默认读取。已物化输入、已启动节点和 gate 不自动变化；现有 gate/approval 数据结构未提供 artifact hash 绑定，当前实现未静默改审批状态，调用方应在编辑后要求重新审批。

本实现当前将编辑内容写回 inline `content`；PR1 外置 blob 的不可变 generation 复用尚未接入，超过 inline 阈值的大内容编辑需后续补充新 blob 记录/外置对象策略。历史表保存文本快照，GC 引用关系尚未建立。

## 测试证据

已运行 `git diff --check`。环境中没有 `go`/`gofmt` 可执行文件，因此 `go test` 与格式化无法运行，需在 Go 工具链环境补跑定向 `go test ./internal/repo ./internal/httpapi`。

## 前端待决定

页面需要决定内容编辑器、二进制产物编辑能力、历史分页/展示、恢复确认，以及编辑后 gate 重新审批提示文案。API 已返回受影响范围和历史 id，前端不应把历史版本当作默认下游输入。
