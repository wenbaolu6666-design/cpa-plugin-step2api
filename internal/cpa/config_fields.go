package cpa

import (
	"strings"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
)

type modeToggle string

func (toggle modeToggle) value(fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(string(toggle))) {
	case "true":
		return true
	case "false":
		return false
	default:
		return fallback
	}
}

func studioConfigFields(cfg PluginConfig) []pluginapi.ConfigField {
	const (
		enum    = pluginapi.ConfigFieldTypeEnum
		number  = pluginapi.ConfigFieldTypeNumber
		integer = pluginapi.ConfigFieldTypeInteger
		str     = pluginapi.ConfigFieldTypeString
	)
	toggle := func(key, label, hint string, inherited bool) pluginapi.ConfigField {
		state := "关闭"
		if inherited {
			state = "开启"
		}
		return pluginapi.ConfigField{
			Name: key, Type: enum, Default: "inherit", EnumValues: []string{"inherit", "true", "false"},
			Description: label + "。" + hint + "。true 开启，false 关闭，inherit 沿用旧配置（当前" + state + "）。",
		}
	}
	effort := func(key, label string) pluginapi.ConfigField {
		return pluginapi.ConfigField{
			Name: key, Type: enum, EnumValues: []string{"auto", "low", "medium", "high", "xhigh", "max"},
			Description: label + "。auto 按模型默认。low 低，medium 中，high 高，xhigh 极高，max 最高。支持档位随模型而异。留空沿用 " + cfg.DefaultEffort + "。",
		}
	}
	return []pluginapi.ConfigField{
		toggle("playground_thinking", "Playground · 思考模式", "允许模型在回答前推理", cfg.DefaultThinking),
		effort("playground_effort", "Playground · 思考强度"),
		toggle("playground_web_search", "Playground · 联网搜索", "允许模型搜索网页资料", cfg.DefaultWebSearch),
		{Name: "playground_temperature", Type: number, Default: 1, Description: "Playground · 随机性。范围 0–1，默认 1。越低越稳定，越高越多样。"},
		{Name: "playground_top_p", Type: number, Default: 0.95, Description: "Playground · 核采样。范围 0–1，默认 0.95。越低，选择下一词时考虑的候选越少。"},
		{Name: "playground_max_tokens", Type: integer, Default: 64000, Description: "Playground · 输出上限。范围 1–64000 Token，默认 64000。限制单次请求最多可生成的 Token 数。"},
		{Name: "playground_frequency_penalty", Type: number, Default: 0, Description: "Playground · 重复惩罚。范围 0–2，默认 0。越高，模型越少重复出现过的词。"},
		toggle("task_thinking", "新建任务 · 思考模式", "允许模型在执行任务前推理，只对 -task 模型生效", cfg.DefaultThinking),
		effort("task_effort", "新建任务 · 思考强度"),
		{Name: "base_url", Type: str, Default: "https://studio.stepfun.com", Description: "连接与运行 · Studio 服务地址。Playground 和新建任务共用。"},
		{Name: "browser_path", Type: str, Description: "连接与运行 · 授权浏览器路径。留空时自动选择已安装的浏览器。"},
		{Name: "studio_max_concurrency", Type: integer, Default: 2, Description: "连接与运行 · 同时请求数上限。Playground 和新建任务共用。"},
		{Name: "studio_slot_wait_seconds", Type: integer, Default: 45, Description: "连接与运行 · 本地排队时间（秒）。插件的并发槽位占满后等待多久。"},
		{Name: "upstream_concurrency_wait_seconds", Type: integer, Default: 90, Description: "连接与运行 · 上游繁忙等待（秒）。Studio 并发已满时用于等待和重试。"},
	}
}
