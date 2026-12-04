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

func TestQuotaFetchExposesMonthlyWindowsWithoutOpenPlatformMetrics(t *testing.T) {
	var platformPlanCalls atomic.Int32
	var accountBalanceCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case stepstudio.QueryStudioRateLimitPath:
			_, _ = w.Write([]byte(`{
				"free_rate": 0.42,
				"five_hour_usage_left_rate": 1,
				"five_hour_usage_reset_time": "0",
				"weekly_usage_left_rate": 1,
				"weekly_usage_reset_time": "0",
				"credit_rate_limit": {
					"subscription_credit_left_rate": 0.85,
					"subscription_Credit_reset_time": "1798282800"
				}
			}`))
		case stepstudio.GetStepPlanStatusPath:
			_, _ = w.Write([]byte(`{
				"status": 0,
				"subscription": {
					"name": "Plus",
					"auto_renew": true,
					"expired_at": "1798286035"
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

	if platformPlanCalls.Load() != 0 || accountBalanceCalls.Load() != 0 {
		t.Errorf("不应再请求开放平台接口: plan=%d balance=%d", platformPlanCalls.Load(), accountBalanceCalls.Load())
	}

	if len(got.Groups) != 1 || got.Groups[0].DisplayName != "" {
		t.Fatalf("配额分组应使用精简无前缀分组，实际得到: %+v", got.Groups)
	}
	buckets := got.Groups[0].Buckets
	if len(buckets) != 2 {
		t.Fatalf("Plus 账号应返回 2 个月度窗口项，实际得到: %+v", buckets)
	}
	if buckets[0].Window != "Studio 月度免费额度" || buckets[0].ResetTime == "" {
		t.Errorf("第一项应为带重置时间的 Studio 月度免费额度，实际得到: %+v", buckets[0])
	}
	if buckets[1].Window != "Studio Plus 月度额度" || buckets[1].ResetTime == "" || !strings.Contains(buckets[1].Description, "有效期至") {
		t.Errorf("第二项应为带重置时间与有效期的 Studio Plus 月度额度，实际得到: %+v", buckets[1])
	}
	if len(got.Summary) != 0 {
		t.Errorf("Summary 不应再生成底部无窗口空进度条，实际得到: %+v", got.Summary)
	}
}

func TestWebUIDoesNotShowOpenPlatformCards(t *testing.T) {
	for _, removed := range []string{"Plus 套餐月池", "现金余额", "累计消费"} {
		if strings.Contains(webUIDashboardHTML, removed) {
			t.Errorf("内置管理页不应继续显示开放平台卡片 %q", removed)
		}
	}
}
