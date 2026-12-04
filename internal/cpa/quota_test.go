package cpa

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginabi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
)

// makeTestOasisToken 构造未过期的测试用 Oasis-Token，避免配额单测触发 Passport 刷新请求。
func makeTestOasisToken(exp time.Time) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d,"device_id":"web-test-01"}`, exp.Unix())))
	jwt := header + "." + payload + ".sig"
	return jwt + "..." + jwt
}

func TestQuotaFetchExcludesOpenPlatformAndStepPlanMetrics(t *testing.T) {
	var platformPlanCalls atomic.Int32
	var accountBalanceCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case stepstudio.QueryStudioRateLimitPath:
			_, _ = w.Write([]byte(`{
				"free_rate": 0.42,
				"credit_rate_limit": {
					"subscription_credit_left_rate": 0.85,
					"subscription_Credit_reset_time": "1798761600"
				}
			}`))
		case stepstudio.GetStepPlanStatusPath:
			_, _ = w.Write([]byte(`{
				"status": 0,
				"subscription": {
					"name": "Plus",
					"auto_renew": true,
					"expired_at": "1798761600"
				}
			}`))
		case stepstudio.QueryStepPlanRateLimitPath:
			platformPlanCalls.Add(1)
			_, _ = w.Write([]byte(`{"plan_credit_rate_limit":{"subscription_credit_left_rate":0.67}}`))
		case stepstudio.QueryAccountBalancePath:
			accountBalanceCalls.Add(1)
			_, _ = w.Write([]byte(`{"balance":"9987","cost_total":"313"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := NewPlugin(nil)
	p.config.BaseURL = srv.URL

	token := makeTestOasisToken(time.Now().Add(2 * time.Hour))
	storage, _ := json.Marshal(map[string]any{
		"oasis_token": token,
		"web_id":      "web-test-01",
	})
	rawReq, _ := json.Marshal(pluginapi.QuotaFetchRequest{
		AuthID:      "test-user",
		Provider:    ProviderID,
		StorageJSON: storage,
	})

	res, err := p.HandleMethod(pluginabi.MethodQuotaFetch, rawReq)
	if err != nil {
		t.Fatalf("quota.fetch 返回错误: %v", err)
	}
	got, ok := res.(pluginapi.QuotaFetchResponse)
	if !ok {
		t.Fatalf("返回类型异常: %T", res)
	}

	if platformPlanCalls.Load() != 0 {
		t.Errorf("不应再请求开放平台 Step Plan 月池接口，实际调用次数: %d", platformPlanCalls.Load())
	}
	if accountBalanceCalls.Load() != 0 {
		t.Errorf("不应再请求开放平台现金余额接口，实际调用次数: %d", accountBalanceCalls.Load())
	}

	if len(got.Groups) != 1 || got.Groups[0].DisplayName != "AI Studio (网页会话)" {
		t.Fatalf("配额分组仅应保留 AI Studio (网页会话)，实际得到: %+v", got.Groups)
	}
	if len(got.Groups[0].Buckets) != 2 {
		t.Fatalf("Plus 账号应保留 Studio 免费额度与 Studio Plus 额度两项，实际得到: %+v", got.Groups[0].Buckets)
	}
	for _, g := range got.Groups {
		if strings.Contains(g.DisplayName, "开放平台") || strings.Contains(g.DisplayName, "Step Plan") {
			t.Errorf("不应包含开放平台分组: %+v", g)
		}
	}
	for _, m := range got.Summary {
		if m.Key == "platform_balance" || m.Key == "cost_total" || strings.Contains(m.Label, "现金余额") || strings.Contains(m.Label, "累计消费") {
			t.Errorf("Summary 不应再包含开放平台现金余额或累计消费: %+v", m)
		}
	}
}

func TestWebUIDoesNotShowOpenPlatformCards(t *testing.T) {
	for _, removed := range []string{"Plus 套餐月池", "现金余额", "累计消费"} {
		if strings.Contains(webUIDashboardHTML, removed) {
			t.Errorf("内置管理页不应继续显示开放平台卡片 %q", removed)
		}
	}
}
