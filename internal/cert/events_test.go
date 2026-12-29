package cert

// events_test.go 验的是「证书做过什么」的流水:哪些动作留痕、留成什么样、
// 巡检那一轮会不会把同一件事记成好几条、以及删证书时这些历史会不会跟着走。

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/fuuhoo/pipewright/internal/storetest"
)

// eventsOf 读一张证书的流水,按时间倒序(与接口一致)。
func eventsOf(t *testing.T, svc *service, certID string) []CertEventRecord {
	t.Helper()
	evs, err := svc.Events(context.Background(), certID, 0)
	if err != nil {
		t.Fatalf("读流水: %v", err)
	}
	return evs
}

// kindsOf 取流水里的种类序列。
func kindsOf(evs []CertEventRecord) []string {
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		out = append(out, e.Kind)
	}
	return out
}

func TestReplaceRecordsEvent(t *testing.T) {
	st := storetest.Open(t)
	svc := newSvc(t, st.DB, fakeSeal{})
	ctx := context.Background()
	c := importExpiring(t, svc, "replace.example.com", testNow.AddDate(0, 0, 30), 8101)

	key := newKey(t)
	if _, err := svc.Replace(ctx, c.ID, ImportInput{
		Domain:  "replace.example.com",
		CertPEM: selfCertPEM(t, []string{"replace.example.com"}, testNow.AddDate(0, 0, -1), testNow.AddDate(0, 0, 60), key, 8102),
		KeyPEM:  keyPEMFor(t, key, "pkcs8"),
	}); err != nil {
		t.Fatalf("替换正文: %v", err)
	}

	evs := eventsOf(t, svc, c.ID)
	if len(evs) != 1 {
		t.Fatalf("替换应留 1 条流水,实得 %d 条: %+v", len(evs), kindsOf(evs))
	}
	e := evs[0]
	if e.Kind != EventKindReplace || e.Source != EventSourceManual || !e.OK {
		t.Errorf("流水要素异常: %+v", e)
	}
	if !strings.Contains(e.Summary, "替换") {
		t.Errorf("summary 没说是替换: %q", e.Summary)
	}
	if !strings.Contains(e.Detail, "到期时间") {
		t.Errorf("detail 没写到期时间变化: %q", e.Detail)
	}
}

func TestReplaceFailureRecordsEvent(t *testing.T) {
	st := storetest.Open(t)
	svc := newSvc(t, st.DB, fakeSeal{})
	ctx := context.Background()
	c := importExpiring(t, svc, "bad.example.com", testNow.AddDate(0, 0, 30), 8111)

	if _, err := svc.Replace(ctx, c.ID, ImportInput{Domain: "bad.example.com", CertPEM: "这不是证书", KeyPEM: "也不是私钥"}); err == nil {
		t.Fatal("坏正文应当替换失败")
	}
	evs := eventsOf(t, svc, c.ID)
	if len(evs) != 1 || evs[0].Kind != EventKindReplace || evs[0].OK {
		t.Fatalf("失败也该留痕且标成失败: %+v", evs)
	}
}

func TestDeployFailureRecordsEvent(t *testing.T) {
	st := storetest.Open(t)
	svc := newSvc(t, st.DB, fakeSeal{})
	ctx := context.Background()
	c := importExpiring(t, svc, "deploy.example.com", testNow.AddDate(0, 0, 30), 8201)

	if _, err := svc.Deploy(ctx, c.ID); err == nil {
		t.Fatal("没接发布能力时发布应当报错")
	}
	evs := eventsOf(t, svc, c.ID)
	if len(evs) != 1 || evs[0].Kind != EventKindDeploy || evs[0].Source != EventSourceManual || evs[0].OK {
		t.Fatalf("发布失败应留一条失败流水: %+v", evs)
	}
}

func TestCheckOnceRecordsCheckEventManualAndAuto(t *testing.T) {
	st := storetest.Open(t)
	svc := newSvc(t, st.DB, fakeSeal{})
	clk := installClock(svc)
	ctx := context.Background()
	c := importExpiring(t, svc, "quiet.example.com", testNow.AddDate(0, 0, 200), 8301)

	if _, err := svc.CheckOnce(ctx, nil); err != nil {
		t.Fatalf("手动检查: %v", err)
	}
	evs := eventsOf(t, svc, c.ID)
	if len(evs) != 1 {
		t.Fatalf("一轮检查应留 1 条流水,实得 %d: %+v", len(evs), kindsOf(evs))
	}
	if evs[0].Kind != EventKindCheck || evs[0].Source != EventSourceManual || !evs[0].OK {
		t.Errorf("手动检查的流水要素异常: %+v", evs[0])
	}
	if !strings.Contains(evs[0].Summary, "检查正常") {
		t.Errorf("summary 没说是检查正常: %q", evs[0].Summary)
	}

	// 后台巡检:同一个 notifier 非空,来源要变成 auto。
	clk.add(time.Hour)
	if _, err := svc.CheckOnce(ctx, &recNotifier{}); err != nil {
		t.Fatalf("后台巡检: %v", err)
	}
	evs = eventsOf(t, svc, c.ID)
	if len(evs) != 2 {
		t.Fatalf("两轮后应留 2 条流水: %+v", kindsOf(evs))
	}
	if evs[0].Source != EventSourceAuto {
		t.Errorf("后台巡检的流水来源应为 auto,实得 %q", evs[0].Source)
	}
	if !evs[0].CreatedAt.After(evs[1].CreatedAt) {
		t.Errorf("流水没有按时间倒序: %+v", evs)
	}
}

func TestCheckOnceRecordsManualRenewNeeded(t *testing.T) {
	st := storetest.Open(t)
	svc := newSvc(t, st.DB, fakeSeal{})
	ctx := context.Background()
	c := importExpiring(t, svc, "soon.example.com", testNow.AddDate(0, 0, 20), 8401)

	if _, err := svc.CheckOnce(ctx, nil); err != nil {
		t.Fatalf("检查: %v", err)
	}
	evs := eventsOf(t, svc, c.ID)
	if len(evs) != 1 {
		t.Fatalf("应留 1 条流水: %+v", evs)
	}
	e := evs[0]
	if e.OK {
		t.Errorf("平台续不动的那张不该标成正常: %+v", e)
	}
	if !strings.Contains(e.Detail, "导入的证书") {
		t.Errorf("detail 没说清「为什么平台不自己续」: %q", e.Detail)
	}
}

// 巡检里的续期只留一条:一张证书一轮只该有一条「检查」事件,不能再多出签发、发布各一条。
func TestCheckOnceRenewalRecordsSingleEvent(t *testing.T) {
	st := storetest.Open(t)
	txt := newTXTRecorder()
	f := newFakeCA(t, txt)
	svc := newAcmeSvc(t, st.DB, txt, f.directoryURL())
	ctx := context.Background()
	seedProvider(t, st.DB, "dns-1")

	id := renewReadyAcmeCert(t, svc, st.DB, CALetsEncryptStaging, "renew.example.com", testNow.AddDate(0, 0, 10))
	// 首次签发那条流水先记下来,便于对比「巡检之后多了一条还是多条」。
	before := eventsOf(t, svc, id)

	clk := installClock(svc)
	clk.add(time.Hour)
	if _, err := svc.CheckOnce(ctx, nil); err != nil {
		t.Fatalf("巡检: %v", err)
	}
	after := eventsOf(t, svc, id)
	if len(after) != len(before)+1 {
		t.Fatalf("巡检后应只多 1 条流水,实得多 %d 条: %+v", len(after)-len(before), kindsOf(after))
	}
	e := after[0]
	if e.Kind != EventKindCheck || !e.OK {
		t.Errorf("巡检续期后的流水异常: %+v", e)
	}
	if !strings.Contains(e.Summary, "续期成功") {
		t.Errorf("summary 没写续期成功: %q", e.Summary)
	}
}

func TestEventsLimitAndNotFound(t *testing.T) {
	st := storetest.Open(t)
	svc := newSvc(t, st.DB, fakeSeal{})
	ctx := context.Background()
	c := importExpiring(t, svc, "limit.example.com", testNow.AddDate(0, 0, 200), 8501)

	for i := 0; i < 3; i++ {
		svc.recordEvent(ctx, c.ID, EventKindCheck, EventSourceManual, true, "第几次检查", "", time.Time{})
	}
	if _, err := svc.Events(ctx, c.ID, 2); err != nil {
		t.Fatalf("读流水: %v", err)
	}
	evs, err := svc.Events(ctx, c.ID, 2)
	if err != nil {
		t.Fatalf("读流水: %v", err)
	}
	if len(evs) != 2 {
		t.Errorf("limit=2 应只回 2 条,实得 %d", len(evs))
	}
	if _, err := svc.Events(ctx, "没有这张证书", 10); err == nil {
		t.Error("读不存在的证书应报错")
	}
}

func TestDeleteCertCascadesEvents(t *testing.T) {
	st := storetest.Open(t)
	svc := newSvc(t, st.DB, fakeSeal{})
	ctx := context.Background()
	c := importExpiring(t, svc, "gone.example.com", testNow.AddDate(0, 0, 200), 8601)
	svc.recordEvent(ctx, c.ID, EventKindCheck, EventSourceManual, true, "检查正常", "", time.Time{})

	if err := svc.Delete(ctx, c.ID); err != nil {
		t.Fatalf("删证书: %v", err)
	}
	var n int
	if err := st.DB.QueryRow(`SELECT COUNT(1) FROM cert_events WHERE cert_id=?`, c.ID).Scan(&n); err != nil {
		t.Fatalf("查事件: %v", err)
	}
	if n != 0 {
		t.Errorf("证书删了还留着 %d 条流水", n)
	}
}
