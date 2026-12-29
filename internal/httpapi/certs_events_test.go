// certs_events_test.go 守证书操作流水这条线的 HTTP 契约:
//   - 读要 cert.view:证书操作员(不是管理员)也要看得见「这张证书上次检查是什么时候」。
//   - 响应里绝不能出现私钥材料(流水记的是结论与原因,不是材料)。
//   - limit 参数生效;没有记录时返回空数组而不是 404。
package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

func TestCertEvents_ListRequiresViewAndCarriesNoSecrets(t *testing.T) {
	env := setupCertsAPI(t, true)
	m := newCertMaterial(t, "events.example.com", 9101)
	certID := importCert(t, env, env.admin, env.adminCS, m)

	// 换一次正文:这是会留痕的动作之一。
	code, body := certCall(t, env.admin, env.adminCS, http.MethodPost,
		env.srv.URL+"/api/certs/"+certID+"/replace",
		certBody(t, map[string]any{
			"domain": m.domain, "certPem": m.cert, "keyPem": m.key, "chainPem": m.chain,
		}))
	if code != http.StatusOK {
		t.Fatalf("替换正文 status = %d, want 200: %s", code, body)
	}

	// viewer 只有 cert.view,但流水就该给它看:里面没有密钥材料。
	code, body = certCall(t, env.viewer, env.viewerCS, http.MethodGet,
		env.srv.URL+"/api/certs/"+certID+"/events", "")
	if code != http.StatusOK {
		t.Fatalf("viewer 读流水 status = %d, want 200: %s", code, body)
	}
	items := certItems(t, body)
	if len(items) == 0 {
		t.Fatalf("替换过正文的证书应有流水: %s", body)
	}
	first, _ := items[0].(map[string]any)
	if first["kind"] != "replace" || first["source"] != "manual" || first["ok"] != true {
		t.Errorf("流水要素异常: %v", first)
	}
	if s, _ := first["summary"].(string); !strings.Contains(s, "替换") {
		t.Errorf("summary 没说是替换: %v", first["summary"])
	}
	assertNoPrivateKeyMaterial(t, "events 响应", body, m.key)

	// limit 生效:一条流水也要回一条,limit=0(缺省)也回全部。
	code, body = certCall(t, env.viewer, env.viewerCS, http.MethodGet,
		env.srv.URL+"/api/certs/"+certID+"/events?limit=1", "")
	if code != http.StatusOK {
		t.Fatalf("带 limit 读流水 status = %d, want 200: %s", code, body)
	}
	if got := len(certItems(t, body)); got != 1 {
		t.Errorf("limit=1 应只回 1 条,实得 %d", got)
	}
}

func TestCertEvents_UnknownCertIsNotFound(t *testing.T) {
	env := setupCertsAPI(t, true)
	code, body := certCall(t, env.admin, env.adminCS, http.MethodGet,
		env.srv.URL+"/api/certs/no-such-cert/events", "")
	if code != http.StatusNotFound {
		t.Fatalf("读不存在的证书流水 status = %d, want 404: %s", code, body)
	}
}
