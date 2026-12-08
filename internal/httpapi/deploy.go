package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/fuuhoo/pipewright/internal/audit"
	"github.com/fuuhoo/pipewright/internal/auth"
	"github.com/fuuhoo/pipewright/internal/deploy"
	"github.com/fuuhoo/pipewright/internal/run"
	"github.com/fuuhoo/pipewright/internal/target"
	"github.com/go-chi/chi/v5"
)

// ---- 冻结 run-detail targets 子 DTO(Story 4.2;填 3-1 留的 null slot) -------
//
// 形状由本 story 定义并冻结:每台目标机一张结果。部署过 → 数组;否则 null。
// status 枚举:pending | deploying | success | failed | rolled_back(冻结)。
// 4-4 回滚置 rolled_back;4-5 多机扇出新增多条;均不改此形状。message 人读(绝无明文密钥)。

// targetDTO 是单台目标机的部署结果(run-detail targets slot 元素)。
type targetDTO struct {
	ServerID   string  `json:"serverId"`
	ServerName string  `json:"serverName"`
	Status     string  `json:"status"`               // pending|deploying|success|failed|rolled_back(冻结枚举)
	Message    string  `json:"message"`              // 人读摘要(绝无明文密钥)
	StartedAt  string  `json:"startedAt"`            // RFC3339
	FinishedAt *string `json:"finishedAt,omitempty"` // RFC3339;未结束为 null
	// DeployPath / BackupMode 是这次部署落在哪、开了哪种备份(只读展示 + 决定是否给「备份」入口;
	// 恢复时以服务端记录为准,不从这里回传)。
	DeployPath string `json:"deployPath,omitempty"`
	BackupMode string `json:"backupMode,omitempty"`
}

func toTargetDTO(t run.DeployTarget) targetDTO {
	return targetDTO{
		ServerID:   t.ServerID,
		ServerName: t.ServerName,
		Status:     t.Status,
		Message:    t.Message,
		StartedAt:  t.StartedAt.UTC().Format(time.RFC3339),
		FinishedAt: rfc3339Ptr(t.FinishedAt),
		DeployPath: t.DeployPath,
		BackupMode: t.BackupMode,
	}
}

// toTargetDTOs 把领域部署目标切片映射为 DTO 切片(始终非 nil;空 → [])。
func toTargetDTOs(ts []run.DeployTarget) []targetDTO {
	out := make([]targetDTO, 0, len(ts))
	for i := range ts {
		out = append(out, toTargetDTO(ts[i]))
	}
	return out
}

// healthCheckDTO 是部署后健康门控配置(Story 4.3 / FR-12;冻结子结构)。
// type=none / 缺省 → 不做健康检查(向后兼容 4-2)。retries/interval/timeout 的
// 默认值与上限由领域层 deploy.HealthCheck 归一(retries 默认 3、≤20;interval 默认 3s;
// timeout 默认 5s、≤60s)。命令 array 化经 target.Exec 执行(AC-SEC-02,不拼 shell)。
type healthCheckDTO struct {
	Type            string   `json:"type"`            // none | http | command
	URL             string   `json:"url"`             // type=http
	Command         []string `json:"command"`         // type=command(array)
	Retries         int      `json:"retries"`         // 默认 3,上限 20
	IntervalSeconds int      `json:"intervalSeconds"` // 默认 3
	TimeoutSeconds  int      `json:"timeoutSeconds"`  // 默认 5,上限 60
}

// deployRequest 是 POST /api/runs/{id}/deploy 请求体。
// 4-3 扩展:可选 healthCheck(部署后健康门控);targets 子 DTO 形状不变(4-2 冻结)。
// 文件类产物(dist/jar)走**直铺**:deployConfig["deployPath"] 指定部署目录,产物内容直接落在
// 该目录下(不套 releases/<runId> + current 软链),配 restartCommand 则在该目录重启。
// 历史键 path / releaseBase 仍作为 deployPath 的别名读取(旧数据兼容)。
type deployRequest struct {
	ArtifactID   string            `json:"artifactId"`
	ServerIDs    []string          `json:"serverIds"`
	DeployConfig map[string]string `json:"deployConfig"`
	HealthCheck  *healthCheckDTO   `json:"healthCheck"`
	// Strategy 是部署策略(Story 8-8 / FR-8-8):rolling(默认)| canary | blue_green。
	// 空 / 未知 → rolling。金丝雀批量经 deployConfig["canaryCount"|"canaryPercent"] 透传。
	Strategy string `json:"strategy"`
}

// toHealthCheck 把请求 DTO 映射为领域 HealthCheck(nil / type=none → nil,跳过健康检查)。
func toHealthCheck(h *healthCheckDTO) *deploy.HealthCheck {
	if h == nil || h.Type == "" || h.Type == deploy.HealthCheckNone {
		return nil
	}
	return &deploy.HealthCheck{
		Type:            h.Type,
		URL:             h.URL,
		Command:         h.Command,
		Retries:         h.Retries,
		IntervalSeconds: h.IntervalSeconds,
		TimeoutSeconds:  h.TimeoutSeconds,
	}
}

// manualDeployLog 给手工部署链路(运行详情里的部署 / 重试 / 续发 / 中止)挂一份运行级日志
// (stepOrdinal -1):目标机上执行的命令与输出、逐台结果都写进 run_logs,get_run_logs /
// 运行终端与流水线部署节点的「$ 命令 + 输出」同口径,不再只能上机翻 journal。
//
// 流水线部署节点由 step sink 脱敏;手工部署没有 sink,这里用该 run 的 Masker 补上同一道。
// 写日志一律用去取消的 ctx:客户端断开后部署结果仍要落库,否则最需要的那几行反而丢了。
func manualDeployLog(ctx context.Context, runSvc run.Service, secrets *RunSecretSource, runID string) (context.Context, deploy.CmdLogFunc) {
	logCtx := context.WithoutCancel(ctx)
	scrub := func(s string) string { return s }
	if secrets != nil {
		scrub = secrets.MaskerForRun(logCtx, runID).Scrub
	}
	appendLine := func(stream, text string) {
		_, _ = runSvc.AppendLog(logCtx, runID, stream, -1, scrub(text))
	}
	return deploy.WithCmdLog(ctx, appendLine), appendLine
}

// logManualDeployTargets 逐台把部署结果写进运行日志(成功 stdout、失败/回滚 stderr)。
func logManualDeployTargets(logLine deploy.CmdLogFunc, results []deploy.TargetResult) {
	for _, t := range results {
		stream := "stdout"
		if t.Status != run.TargetSuccess && t.Status != run.TargetPending {
			stream = "stderr"
		}
		logLine(stream, fmt.Sprintf("· %s:%s — %s", t.ServerName, t.Status, t.Message))
	}
}

// deployResponse 是 POST /api/runs/{id}/deploy 响应体:本期同步执行,返回填好的 targets 数组。
type deployResponse struct {
	Targets []targetDTO `json:"targets"`
}

// makeDeployRunHandler 返回 POST /api/runs/{id}/deploy handler(认证 + CSRF)。
//
// 取 run + 产物 + 服务器 → deploy.Deploy(逐机经 SSH 执行部署命令)→ 据结果更新 run 终态
// → 返回每机 targets。本期同步执行返回最终 targets(简单可验)。
//
// run 不存在 → 404;run 非成功 / 无该产物 / 服务器不存在 / 未指定服务器 → 422(人读)。
// **部署执行失败不 500**:每机 status=failed 记录,整体 200(由 deploy.Deploy 保证不上抛执行错误)。
func makeDeployRunHandler(svc deploy.Service, runSvc run.Service, secrets *RunSecretSource) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil || runSvc == nil {
			writeError(w, http.StatusServiceUnavailable, "internal", "部署服务未初始化")
			return
		}
		id := chi.URLParam(r, "id")

		r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
		var req deployRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "请求体格式错误")
			return
		}

		dctx, logLine := manualDeployLog(r.Context(), runSvc, secrets, id)
		logLine("stdout", fmt.Sprintf("· 手工部署开始(产物 %s → %d 台主机)", req.ArtifactID, len(req.ServerIDs)))
		results, err := svc.Deploy(dctx, deploy.DeployInput{
			RunID:       id,
			ArtifactID:  req.ArtifactID,
			ServerIDs:   req.ServerIDs,
			Config:      req.DeployConfig,
			HealthCheck: toHealthCheck(req.HealthCheck),
			Strategy:    req.Strategy,
		})
		if err != nil {
			logLine("stderr", "手工部署失败:"+err.Error())
			writeDeployError(w, err)
			return
		}
		logManualDeployTargets(logLine, results)

		// 部署后回读权威持久化结果(填 run-detail targets slot 同源);保证响应与详情一致。
		targets, lerr := runSvc.ListDeployTargets(r.Context(), id)
		if lerr != nil {
			// 回读失败:降级用执行结果直接映射(不阻断已成功的部署)。
			out := make([]targetDTO, 0, len(results))
			for i := range results {
				out = append(out, targetResultToDTO(results[i]))
			}
			writeJSON(w, http.StatusOK, deployResponse{Targets: out})
			return
		}
		writeJSON(w, http.StatusOK, deployResponse{Targets: toTargetDTOs(targets)})
	}
}

// targetResultToDTO 把 deploy.TargetResult 映射为 DTO(回读降级路径用)。
func targetResultToDTO(r deploy.TargetResult) targetDTO {
	var finished *string
	if r.FinishedAt != nil {
		s := r.FinishedAt.UTC().Format(time.RFC3339)
		finished = &s
	}
	return targetDTO{
		ServerID:   r.ServerID,
		ServerName: r.ServerName,
		Status:     r.Status,
		Message:    r.Message,
		StartedAt:  r.StartedAt.UTC().Format(time.RFC3339),
		FinishedAt: finished,
		DeployPath: r.DeployPath,
		BackupMode: r.BackupMode,
	}
}

// retryDeployRequest 是 POST /api/runs/{id}/deploy/retry 请求体(Story 4.5「仅重试失败目标」)。
//
// 无迁移、复用 deploy_targets:retry 不持久化原始部署产物/配置,故由前端(已持有上次部署表单)
// 随请求带回 artifactId + deployConfig + healthCheck,复用既有 deployOne 链路。serverIds 可选:
// 省略 → 重试该 run 当前所有 failed/rolled_back 目标;给定 → 只重试其中已有失败的目标。
type retryDeployRequest struct {
	ArtifactID   string            `json:"artifactId"`
	ServerIDs    []string          `json:"serverIds"`
	DeployConfig map[string]string `json:"deployConfig"`
	HealthCheck  *healthCheckDTO   `json:"healthCheck"`
}

// makeRetryDeployHandler 返回 POST /api/runs/{id}/deploy/retry handler(认证 + CSRF)。
//
// 取 run 的失败/回滚目标 → 复用产物 + 配置并行重跑 deployOne → 逐目标 upsert(成功目标不动)
// → 重算 run 终态 → 返回该 run 全量最新 targets。
//
// run 不存在 → 404;run 非失败 / 无失败目标 / 未部署过 / 无该产物 / 服务器不存在 → 422(人读)。
// **重试执行失败不 500**:被重试目标 status=failed 记录,整体 200(由 deploy.RetryFailed 保证不上抛执行错误)。
func makeRetryDeployHandler(svc deploy.Service, runSvc run.Service, secrets *RunSecretSource) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil || runSvc == nil {
			writeError(w, http.StatusServiceUnavailable, "internal", "部署服务未初始化")
			return
		}
		id := chi.URLParam(r, "id")

		r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
		var req retryDeployRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "请求体格式错误")
			return
		}

		dctx, logLine := manualDeployLog(r.Context(), runSvc, secrets, id)
		logLine("stdout", "· 手工重试失败部署目标开始")
		results, err := svc.RetryFailed(dctx, deploy.RetryInput{
			RunID:       id,
			ArtifactID:  req.ArtifactID,
			ServerIDs:   req.ServerIDs,
			Config:      req.DeployConfig,
			HealthCheck: toHealthCheck(req.HealthCheck),
		})
		if err != nil {
			logLine("stderr", "手工重试部署失败:"+err.Error())
			writeDeployError(w, err)
			return
		}
		logManualDeployTargets(logLine, results)

		// 重试后回读权威持久化结果(与 run-detail targets slot 同源);保证响应与详情一致。
		targets, lerr := runSvc.ListDeployTargets(r.Context(), id)
		if lerr != nil {
			out := make([]targetDTO, 0, len(results))
			for i := range results {
				out = append(out, targetResultToDTO(results[i]))
			}
			writeJSON(w, http.StatusOK, deployResponse{Targets: out})
			return
		}
		writeJSON(w, http.StatusOK, deployResponse{Targets: toTargetDTOs(targets)})
	}
}

// continueDeployRequest 是 POST /api/runs/{id}/deploy/continue 请求体(交互式分批续发其余 pending)。
// 同 retry:不持久化原始产物/配置,故前端(已持有上次部署表单)随请求带回 artifactId + 配置。
type continueDeployRequest struct {
	ArtifactID   string            `json:"artifactId"`
	DeployConfig map[string]string `json:"deployConfig"`
	HealthCheck  *healthCheckDTO   `json:"healthCheck"`
	Strategy     string            `json:"strategy"`
}

// makeContinueDeployHandler 返回 POST /api/runs/{id}/deploy/continue handler(认证 + CSRF)。
// 续发交互式分批部署中暂停(pending)的其余目标。run/产物/服务器定位类错误 → 404/422;
// 执行失败不 500(目标置 failed,整体 200)。
func makeContinueDeployHandler(svc deploy.Service, runSvc run.Service, secrets *RunSecretSource) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil || runSvc == nil {
			writeError(w, http.StatusServiceUnavailable, "internal", "部署服务未初始化")
			return
		}
		id := chi.URLParam(r, "id")
		r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
		var req continueDeployRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "请求体格式错误")
			return
		}
		dctx, logLine := manualDeployLog(r.Context(), runSvc, secrets, id)
		logLine("stdout", "· 续发分批部署的其余主机开始")
		results, err := svc.ContinueDeploy(dctx, deploy.ContinueInput{
			RunID:       id,
			ArtifactID:  req.ArtifactID,
			Config:      req.DeployConfig,
			HealthCheck: toHealthCheck(req.HealthCheck),
			Strategy:    req.Strategy,
		})
		if err != nil {
			logLine("stderr", "续发其余主机失败:"+err.Error())
			writeDeployError(w, err)
			return
		}
		logManualDeployTargets(logLine, results)
		targets, lerr := runSvc.ListDeployTargets(r.Context(), id)
		if lerr != nil {
			out := make([]targetDTO, 0, len(results))
			for i := range results {
				out = append(out, targetResultToDTO(results[i]))
			}
			writeJSON(w, http.StatusOK, deployResponse{Targets: out})
			return
		}
		writeJSON(w, http.StatusOK, deployResponse{Targets: toTargetDTOs(targets)})
	}
}

// makeAbortDeployHandler 返回 POST /api/runs/{id}/deploy/abort handler(认证 + CSRF)。
// 中止交互式分批部署:pending 目标标记为已中止(保留旧版本),不触碰已部署批次。
func makeAbortDeployHandler(svc deploy.Service, runSvc run.Service, secrets *RunSecretSource) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil || runSvc == nil {
			writeError(w, http.StatusServiceUnavailable, "internal", "部署服务未初始化")
			return
		}
		id := chi.URLParam(r, "id")
		_, logLine := manualDeployLog(r.Context(), runSvc, secrets, id)
		results, err := svc.AbortDeploy(r.Context(), deploy.AbortInput{RunID: id})
		if err != nil {
			logLine("stderr", "中止分批部署失败:"+err.Error())
			writeDeployError(w, err)
			return
		}
		logLine("stdout", "· 已中止分批部署:其余主机保留旧版本")
		logManualDeployTargets(logLine, results)
		targets, lerr := runSvc.ListDeployTargets(r.Context(), id)
		if lerr != nil {
			out := make([]targetDTO, 0, len(results))
			for i := range results {
				out = append(out, targetResultToDTO(results[i]))
			}
			writeJSON(w, http.StatusOK, deployResponse{Targets: out})
			return
		}
		writeJSON(w, http.StatusOK, deployResponse{Targets: toTargetDTOs(targets)})
	}
}

// ---- 部署前备份的列表与恢复(运行详情 → 部署目标)---------------------------------
//
//	GET  /api/runs/{id}/targets/{serverId}/backups             → 该目标机上的可用备份(新→旧)
//	POST /api/runs/{id}/targets/{serverId}/backups/{backupId}/restore → 覆盖式还原 + 重启
//
// 部署目录 / 重启命令一律取自**该次部署记录**(deploy_targets),请求体不带命令 —— 恢复是一段
// 会在目标机上执行的脚本,绝不让客户端临时指定。

// backupArchiveDTO 是一份可恢复的备份(归档名即 id)。
type backupArchiveDTO struct {
	ID        string `json:"id"`
	CreatedAt string `json:"createdAt"` // RFC3339
	SizeBytes int64  `json:"sizeBytes"`
}

// deployBackupsResponse 是备份列表响应体。mode 为空表示该目标这次部署没开备份。
type deployBackupsResponse struct {
	DeployPath string             `json:"deployPath"`
	Mode       string             `json:"mode"` // dir | suffix | 空
	Backups    []backupArchiveDTO `json:"backups"`
}

// restoreBackupResponse 是一次恢复的执行结果(执行失败也是 200:ok=false + 人读 message)。
type restoreBackupResponse struct {
	OK         bool   `json:"ok"`
	BackupID   string `json:"backupId"`
	DeployPath string `json:"deployPath"`
	Restarted  bool   `json:"restarted"`
	Message    string `json:"message"`
}

// makeListDeployBackupsHandler 返回 GET /api/runs/{id}/targets/{serverId}/backups handler(认证 + 只读)。
// 未开备份 → 200(mode 为空、backups 为空数组),不是错误。
func makeListDeployBackupsHandler(svc deploy.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil {
			writeError(w, http.StatusServiceUnavailable, "internal", "部署服务未初始化")
			return
		}
		list, err := svc.ListBackups(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "serverId"))
		if err != nil {
			writeDeployError(w, err)
			return
		}
		out := make([]backupArchiveDTO, 0, len(list.Archives))
		for _, b := range list.Archives {
			out = append(out, backupArchiveDTO{
				ID:        b.ID,
				CreatedAt: b.CreatedAt.UTC().Format(time.RFC3339),
				SizeBytes: b.SizeBytes,
			})
		}
		writeJSON(w, http.StatusOK, deployBackupsResponse{
			DeployPath: list.DeployPath,
			Mode:       list.Mode,
			Backups:    out,
		})
	}
}

// makeRestoreDeployBackupHandler 返回 POST /api/runs/{id}/targets/{serverId}/backups/{backupId}/restore
// handler(认证 + CSRF + 审计)。定位类错误 → 404/422;解包/重启失败 → 200 + ok=false。
func makeRestoreDeployBackupHandler(svc deploy.Service, rec audit.Recorder, ac auth.Authenticator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil {
			writeError(w, http.StatusServiceUnavailable, "internal", "部署服务未初始化")
			return
		}
		runID := chi.URLParam(r, "id")
		serverID := chi.URLParam(r, "serverId")
		res, err := svc.RestoreBackup(r.Context(), deploy.RestoreInput{
			RunID:    runID,
			ServerID: serverID,
			BackupID: chi.URLParam(r, "backupId"),
		})
		if err != nil {
			writeDeployError(w, err)
			return
		}
		// 恢复是覆盖目标机部署目录的写操作:成功与「执行失败但已尝试」都留痕。
		recordAuditFromRequest(r, rec, ac, audit.Entry{
			Action:     "deploy.restore_backup",
			TargetType: audit.TargetRun,
			TargetID:   runID,
			Detail: map[string]any{
				"serverId":   serverID,
				"backupId":   res.BackupID,
				"deployPath": res.DeployPath,
				"ok":         res.OK,
				"restarted":  res.Restarted,
			},
			IP: clientIP(r),
		})
		writeJSON(w, http.StatusOK, restoreBackupResponse{
			OK:         res.OK,
			BackupID:   res.BackupID,
			DeployPath: res.DeployPath,
			Restarted:  res.Restarted,
			Message:    res.Message,
		})
	}
}

// writeDeployError 把部署定位类错误映射为契约错误码 / 状态码(绝不回显明文 / 私钥 / 口令 / 栈)。
// 执行类失败由 deploy.Deploy 内化为每机 failed,不走此路径(整体 200)。
func writeDeployError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, deploy.ErrRunNotFound), errors.Is(err, run.ErrNotFound):
		writeError(w, http.StatusNotFound, "run_not_found", "运行不存在")
	case errors.Is(err, deploy.ErrRunNotSuccessful):
		writeError(w, http.StatusUnprocessableEntity, "run_not_successful", "运行非成功态,无可部署产物")
	case errors.Is(err, deploy.ErrArtifactNotFound):
		writeError(w, http.StatusUnprocessableEntity, "artifact_not_found", "该运行下不存在指定产物")
	case errors.Is(err, deploy.ErrServerNotFound), errors.Is(err, target.ErrNotFound):
		writeError(w, http.StatusUnprocessableEntity, "server_not_found", "目标服务器不存在")
	case errors.Is(err, deploy.ErrNoServers):
		writeError(w, http.StatusUnprocessableEntity, "no_servers", "请至少选择一台目标服务器")
	case errors.Is(err, deploy.ErrNoFailedTargets):
		writeError(w, http.StatusUnprocessableEntity, "no_failed_targets", "该运行没有可重试的失败目标")
	case errors.Is(err, deploy.ErrRunNotDeployed):
		writeError(w, http.StatusUnprocessableEntity, "run_not_deployed", "该运行尚未部署过,无可重试目标")
	case errors.Is(err, deploy.ErrNoPendingTargets):
		writeError(w, http.StatusUnprocessableEntity, "no_pending_targets", "该运行没有暂停待续发的目标")
	case errors.Is(err, deploy.ErrTargetNotFound):
		writeError(w, http.StatusNotFound, "target_not_found", "该运行下没有这台目标机的部署记录")
	case errors.Is(err, deploy.ErrBackupsDisabled):
		writeError(w, http.StatusUnprocessableEntity, "backups_disabled", "该目标这次部署未开启备份")
	case errors.Is(err, deploy.ErrBackupNotFound):
		writeError(w, http.StatusNotFound, "backup_not_found", "备份不存在或已被裁掉")
	default:
		writeError(w, http.StatusInternalServerError, "internal", "服务器内部错误")
	}
}
