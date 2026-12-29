package cert

// events.go —— 「这张证书做过什么」的留痕:检查、签发/续期、替换正文、发布。
//
// 为什么另开一张表而不是复用审计流水:审计记的是「谁在什么时候调了哪个接口」(管理员视角,
// 只对管理员可见);这里记的是「这张证书上一次检查是什么时候、续期后有没有铺发成功」
// —— 证书操作员(cert.view)也要看,与操作者身份无关,是证书自己的状态史。
//
// 落库纪律:
//   - 内容只到人读结论与原因,**绝不含私钥、证书正文与用户指令正文**。
//   - 写失败只记日志(best-effort):「历史没记上」不该让签发、续期或发布失败。

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"
)

// 事件种类(领域枚举)。
const (
	// EventKindCheck 一轮检查(含这轮有没有续期、有没有自动铺发)。
	EventKindCheck = "check"
	// EventKindIssue 一次签发或续期。
	EventKindIssue = "issue"
	// EventKindReplace 手工替换证书正文。
	EventKindReplace = "replace"
	// EventKindDeploy 一次发布(手动或自动铺发)。
	EventKindDeploy = "deploy"
)

// 事件来源(领域枚举):后台巡检自动做的,还是人在页面上动手的。
const (
	EventSourceAuto   = "auto"
	EventSourceManual = "manual"
)

const (
	// EventLimitDefault 是接口默认返回条数;EventLimitMax 是上限。
	EventLimitDefault = 50
	EventLimitMax     = 200
)

// CertEventRecord 是证书操作流水的一行(对外视图,不含任何密钥材料)。
type CertEventRecord struct {
	ID        string
	CertID    string
	Kind      string
	Source    string
	OK        bool
	Summary   string
	Detail    string
	NotAfter  time.Time
	CreatedAt time.Time
}

type eventCtxKey int

const (
	eventCtxSource eventCtxKey = iota
	eventCtxCheckRound
)

// withEventSource 标记这次动作的来源。
func withEventSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, eventCtxSource, source)
}

// eventSource 取这次动作的来源;ctx 没标记时用调用方给的默认(手动入口默认 manual)。
func eventSource(ctx context.Context, def string) string {
	if v, _ := ctx.Value(eventCtxSource).(string); v != "" {
		return v
	}
	return def
}

// withCheckRound 标记「这一轮是巡检」:巡检里每张证书只留一条汇总事件,
// 内部的 Issue / DeployAuto 不再各写一条 —— 一次续期在时间线上应该是一条,不是三条。
func withCheckRound(ctx context.Context) context.Context {
	return context.WithValue(ctx, eventCtxCheckRound, true)
}

// inCheckRound 判断当前是否在一轮巡检里。
func inCheckRound(ctx context.Context) bool {
	v, _ := ctx.Value(eventCtxCheckRound).(bool)
	return v
}

// Events 返回一张证书的操作流水(新到旧)。limit <= 0 用默认,超过上限截到上限。
func (s *service) Events(ctx context.Context, certID string, limit int) ([]CertEventRecord, error) {
	if _, err := s.store.getCert(ctx, certID); err != nil {
		return nil, err
	}
	rows, err := s.store.listEvents(ctx, certID, normalizeEventLimit(limit))
	if err != nil {
		return nil, err
	}
	out := make([]CertEventRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}
	return out, nil
}

// normalizeEventLimit 归一 limit:非正数取默认,超上限截到上限。
func normalizeEventLimit(limit int) int {
	if limit <= 0 {
		return EventLimitDefault
	}
	if limit > EventLimitMax {
		return EventLimitMax
	}
	return limit
}

// recordEvent 记一条流水。**尽力而为**:写不动只记日志,不影响主流程。
func (s *service) recordEvent(ctx context.Context, certID, kind, source string, ok bool, summary, detail string, notAfter time.Time) {
	if certID == "" {
		return
	}
	// 证书已经没了就没处挂这条流水(外键也不收):记它只会留下一条指不到东西的行。
	if _, err := s.store.getCert(ctx, certID); err != nil {
		return
	}
	e := &CertEventRecord{
		ID:        uuid.NewString(),
		CertID:    certID,
		Kind:      kind,
		Source:    source,
		OK:        ok,
		Summary:   truncateText(summary, 400),
		Detail:    truncateText(detail, 1500),
		NotAfter:  notAfter,
		CreatedAt: s.now().UTC(),
	}
	if err := s.store.insertEvent(ctx, e); err != nil {
		log.Printf("[cert] 证书 %s 记流水失败(%s):%v", certID, kind, err)
	}
}

// truncateText 按字符截断长文本(不切坏 UTF-8)。
func truncateText(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

const eventCols = `id, cert_id, kind, source, ok, summary, detail, not_after, created_at`

// insertEvent 落库一条流水。id 与时间由调用方给好(时间走 s.now(),便于单测固定)。
func (s *Store) insertEvent(ctx context.Context, e *CertEventRecord) error {
	if e.ID == "" {
		e.ID = uuid.NewString()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO cert_events (`+eventCols+`) VALUES (`+placeholders(9)+`)`,
		e.ID, e.CertID, e.Kind, e.Source, b2i(e.OK), e.Summary, e.Detail, ts(e.NotAfter), ts(e.CreatedAt))
	if err != nil {
		return fmt.Errorf("cert: insert event: %w", err)
	}
	return nil
}

// listEvents 读一张证书的流水,按发生时间倒序(同一时刻按 id 倒序,保证顺序稳定)。
func (s *Store) listEvents(ctx context.Context, certID string, limit int) ([]*CertEventRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, cert_id, kind, source, ok, summary, detail, not_after, created_at
		 FROM cert_events WHERE cert_id=? ORDER BY created_at DESC, id DESC LIMIT ?`, certID, limit)
	if err != nil {
		return nil, fmt.Errorf("cert: list events: %w", err)
	}
	defer rows.Close()
	out := make([]*CertEventRecord, 0, 16)
	for rows.Next() {
		var e CertEventRecord
		var ok int64
		var notAfter, createdAt string
		if err := rows.Scan(&e.ID, &e.CertID, &e.Kind, &e.Source, &ok, &e.Summary, &e.Detail, &notAfter, &createdAt); err != nil {
			return nil, fmt.Errorf("cert: scan event: %w", err)
		}
		e.OK = ok != 0
		e.NotAfter = parseTS(notAfter)
		e.CreatedAt = parseTS(createdAt)
		out = append(out, &e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("cert: list events: %w", err)
	}
	return out, nil
}
