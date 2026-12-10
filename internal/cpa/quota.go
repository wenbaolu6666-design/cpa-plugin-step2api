package cpa

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"time"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
)

func (p *Plugin) handleQuotaIdentifier() (any, error) {
	return rpcIdentifierResponse{
		Identifier:          ProviderID,
		Identifiers:         studioProviderIDs(),
		CredentialProviders: studioProviderIDs(),
	}, nil
}

func (p *Plugin) handleQuotaDescribe() (any, error) {
	return pluginapi.QuotaDescribeResponse{
		SupportedProviders: studioProviderIDs(),
		DisplayName:        PluginName + " Quota",
		SupportsReset:      false,
	}, nil
}

func (p *Plugin) handleQuotaFetch(raw []byte) (any, error) {
	var req pluginapi.QuotaFetchRequest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}

	token, webID, accountFile := p.extractCredentialsWithSource(req.StorageJSON, req.Metadata)

	if token == "" {
		return pluginapi.QuotaFetchResponse{}, fmt.Errorf("no Oasis-Token found for credential %s", req.AuthID)
	}

	if stepstudio.IsGuestToken(token) {
		return pluginapi.QuotaFetchResponse{}, fmt.Errorf("此凭据是 Studio 游客会话，请在 Studio 窗口完成账号登录")
	}

	// 1. Refresh token if expired or near expiration
	access, refresh, _ := stepstudio.SplitToken(token)
	if webID == "" {
		webID = stepstudio.ExtractDeviceID(refresh)
		if webID == "" {
			webID = stepstudio.ExtractDeviceID(access)
		}
	}

	// 2. Query upstream APIs with bounded timeout
	fetchCtx, cancel := context.WithTimeout(p.ctx, 8*time.Second)
	defer cancel()

	if stepstudio.NeedsRefresh(token, 180*time.Second) {
		newTok, errRef := stepstudio.RefreshToken(fetchCtx, nil, p.config.BaseURL, token, webID)
		if errRef == nil && newTok != "" {
			token = newTok
			p.saveTokenToDisk(accountFile, token, webID)
		}
	}

	client := stepstudio.NewClient(p.config.BaseURL, token, webID, nil)

	rateLimit, errRate := client.QueryRateLimit(fetchCtx)
	if errRate != nil {
		if newTok, errRef := stepstudio.RefreshToken(fetchCtx, nil, p.config.BaseURL, token, webID); errRef == nil && newTok != "" {
			token = newTok
			client.SetToken(newTok)
			p.saveTokenToDisk(accountFile, token, webID)
			rateLimit, errRate = client.QueryRateLimit(fetchCtx)
		}
	}

	if errRate != nil {
		return pluginapi.QuotaFetchResponse{}, fmt.Errorf("未能获取 Studio 额度: %w", errRate)
	}
	planStatus, errPlan := client.GetStepPlanStatus(fetchCtx)

	hasPlan := planStatus != nil && planStatus.Subscription != nil && planStatus.Subscription.Name != ""
	planName := ""
	tierName := ""
	if errPlan == nil {
		planName = "免费版"
		tierName = "免费用户"
	}
	if hasPlan {
		planName = planStatus.Subscription.Name
		tierName = planName + " (Token Plan)"
	}

	resp := pluginapi.QuotaFetchResponse{
		Subscription: &pluginapi.QuotaSubscription{
			Plan:     planName,
			TierName: tierName,
			TierID:   planName,
		},
	}

	// 仅展示 AI Studio（网页会话）自身周期窗口额度，标题携带周期词以触发客户端渲染窗口用量与预测面板
	cstZone := time.FixedZone("CST", 8*3600)
	var studioBuckets []pluginapi.QuotaBucket
	now := time.Now().In(cstZone)
	nextMonth := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, cstZone)

	if rateLimit.FiveHourUsageResetTime != "" && rateLimit.FiveHourUsageResetTime != "0" {
		if sec, err := strconv.ParseInt(rateLimit.FiveHourUsageResetTime, 10, 64); err == nil && sec > 0 {
			studioBuckets = append(studioBuckets, pluginapi.QuotaBucket{
				Window:            "5 小时限额",
				RemainingFraction: math.Max(0, math.Min(1, rateLimit.FiveHourUsageLeftRate)),
				ResetTime:         time.Unix(sec, 0).In(cstZone).Format(time.RFC3339),
			})
		}
	}

	if rateLimit.WeeklyUsageResetTime != "" && rateLimit.WeeklyUsageResetTime != "0" {
		if sec, err := strconv.ParseInt(rateLimit.WeeklyUsageResetTime, 10, 64); err == nil && sec > 0 {
			studioBuckets = append(studioBuckets, pluginapi.QuotaBucket{
				Window:            "周限额",
				RemainingFraction: math.Max(0, math.Min(1, rateLimit.WeeklyUsageLeftRate)),
				ResetTime:         time.Unix(sec, 0).In(cstZone).Format(time.RFC3339),
			})
		}
	}

	studioBuckets = append(studioBuckets, pluginapi.QuotaBucket{
		Window:            "Studio 月度免费额度",
		RemainingFraction: math.Max(0, math.Min(1, rateLimit.FreeRate)),
		ResetTime:         nextMonth.Format(time.RFC3339),
		Description:       "每月 1 日刷新 · 会话优先消耗",
	})

	studioPlanResetStr := ""
	if rateLimit.CreditRateLimit != nil && rateLimit.CreditRateLimit.SubscriptionCreditResetTime != "" && rateLimit.CreditRateLimit.SubscriptionCreditResetTime != "0" {
		if sec, err := strconv.ParseInt(rateLimit.CreditRateLimit.SubscriptionCreditResetTime, 10, 64); err == nil && sec > 0 {
			studioPlanResetStr = time.Unix(sec, 0).In(cstZone).Format(time.RFC3339)
		}
	}
	if hasPlan && rateLimit.CreditRateLimit != nil {
		plusRemaining := math.Max(0, math.Min(1, rateLimit.CreditRateLimit.SubscriptionCreditLeftRate))
		renewDesc := "自动续费已关闭"
		if planStatus.Subscription.AutoRenew {
			renewDesc = "自动续费已开启"
		}
		if planStatus.NextRenew != nil && planStatus.NextRenew.NextDeductAt != "" {
			if sec, err := strconv.ParseInt(planStatus.NextRenew.NextDeductAt, 10, 64); err == nil && sec > 0 {
				renewDesc += " · 下次扣费 " + time.Unix(sec, 0).In(cstZone).Format("01-02 15:04")
			}
		}
		if planStatus.Subscription.ExpiredAt != "" && planStatus.Subscription.ExpiredAt != "0" {
			if sec, err := strconv.ParseInt(planStatus.Subscription.ExpiredAt, 10, 64); err == nil && sec > 0 {
				renewDesc += " · 有效期至 " + time.Unix(sec, 0).In(cstZone).Format("2006-01-02")
			}
		}
		plusDesc := "Plus 待启用 · 免费额度用完后自动启用"
		if rateLimit.FreeRate <= 0 {
			plusDesc = fmt.Sprintf("套餐已用 %.0f%%", math.Round((1-plusRemaining)*100))
		}
		plusDesc += " · " + renewDesc
		studioBuckets = append(studioBuckets, pluginapi.QuotaBucket{
			Window:            "Studio Plus 月度额度",
			RemainingFraction: plusRemaining,
			ResetTime:         studioPlanResetStr,
			Description:       plusDesc,
		})
	}

	resp.Groups = append(resp.Groups, pluginapi.QuotaGroup{
		Buckets: studioBuckets,
	})

	return resp, nil
}

func (p *Plugin) saveTokenToDisk(fpath, token, webID string) {
	if fpath == "" || token == "" {
		return
	}
	data, err := os.ReadFile(fpath)
	if err != nil {
		return
	}
	var rawMap map[string]any
	if err := json.Unmarshal(data, &rawMap); err != nil || rawMap == nil {
		return
	}
	previous, _ := rawMap["oasis_token"].(string)
	if previous == token {
		return
	}
	if previous != "" && !hasUsableRefreshedAccess(token, previous, time.Now()) {
		return
	}
	rawMap["oasis_token"] = token
	if access, _, err := stepstudio.SplitToken(token); err == nil {
		if expiry := stepstudio.GetTokenExpiration(access); !expiry.IsZero() {
			rawMap["expires_at"] = expiry.UTC().Format(time.RFC3339)
		}
	}
	if webID != "" {
		rawMap["web_id"] = webID
	}
	rawMap["updated_at"] = time.Now().Format(time.RFC3339)
	if updated, errM := json.MarshalIndent(rawMap, "", "  "); errM == nil {
		_ = os.WriteFile(fpath, updated, 0600)
	}
}
