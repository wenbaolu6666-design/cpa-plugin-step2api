package stepstudio

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestFinalDataParsesStringUsage(t *testing.T) {
	var data FinalData
	err := json.Unmarshal([]byte(`{"message_id":"m1","usage":{"tokens_in":"1431","tokens_out":"64","cached_tokens":"1024"}}`), &data)
	if err != nil {
		t.Fatalf("unmarshal final data: %v", err)
	}
	if data.Usage == nil {
		t.Fatal("usage is nil")
	}
	if data.Usage.TokensIn != 1431 || data.Usage.TokensOut != 64 || data.Usage.CachedTokens != 1024 {
		t.Fatalf("unexpected usage: %+v", data.Usage)
	}
}

func TestStudioReviewOutcomesAndSSEError(t *testing.T) {
	for _, tc := range []struct {
		name, code, message, decision, biz, text string
		status                                   int
	}{
		{"block", "", "input did not pass safety review (risk_decision=BLOCK)", "BLOCK", "", "明确拦截", 200},
		{"inconclusive", "ERROR", "未完成内容审核", "", "SAFETY_REVIEW_FAILED", "未完成内容审核", 200},
		// Pass is abnormal, but it must not be displayed as a proven block.
		{"quota limit is not a decision", "CENSORED", "limit: 5", "", "CENSORED", "limit: 5", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []string{"data: " + mustJSON(map[string]any{"type": "error", "data": map[string]any{"code": tc.code, "message": tc.message, "risk_decision": tc.decision}}) + "\n\n"}
			if tc.name == "inconclusive" {
				items = append(items, "data: "+mustJSON(map[string]any{"type": "error", "data": map[string]any{"code": tc.code, "message": tc.message}})+"\n\n")
			}
			for _, body := range items {
				response := &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(body))}
				_, errors, err := readStudioStream(context.Background(), response, nil)
				if err != nil {
					t.Fatal(err)
				}
				apiErr, ok := (<-errors).(*APIError)
				if !ok || apiErr == nil || !strings.Contains(apiErr.Message, tc.text) {
					t.Fatalf("mapped review mismatch: %#v", apiErr)
				}
				if tc.biz != "" && apiErr.BizCode != tc.biz {
					t.Fatalf("unexpected outcome classification: %#v", apiErr)
				}
			}
		})
	}
}

func mustJSON(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(raw)
}
