package stepstudio

import (
	"context"
	"fmt"
	"strings"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
)

type Mode string

const (
	Playground Mode = "playground"
	Task       Mode = "task"
)

const (
	playgroundCatalogPath = "/api/step.openapi.devcenter.Dashboard/GetStudioPlaygroundConfig"
	taskCatalogPath       = "/api/step.openapi.devcenter.Dashboard/ListStudioModelConfigs"
)

type NumericParameter struct {
	Key     string  `json:"key"`
	Default float64 `json:"default_value"`
	Min     float64 `json:"min"`
	Max     float64 `json:"max"`
}

type ModelInfo struct {
	ID                string             `json:"id"`
	DisplayName       string             `json:"display_name"`
	Mode              Mode               `json:"mode"`
	MaxTokens         int                `json:"max_tokens,omitempty"`
	SupportsThinking  bool               `json:"supports_thinking"`
	DefaultThinking   bool               `json:"default_thinking"`
	DefaultEffort     string             `json:"default_effort,omitempty"`
	AllowedEfforts    []string           `json:"allowed_efforts,omitempty"`
	SupportsVision    bool               `json:"supports_vision"`
	SupportsTools     bool               `json:"supports_tools"`
	SupportsWebSearch bool               `json:"supports_web_search"`
	Parameters        []NumericParameter `json:"parameters,omitempty"`
}

type catalogRow struct {
	Model       string             `json:"model"`
	DisplayName string             `json:"display_name"`
	Multimodal  bool               `json:"is_multimodal"`
	Config      []NumericParameter `json:"config"`
	Thinking    struct {
		Mode           int   `json:"mode"`
		DefaultEnabled bool  `json:"default_enabled"`
		DefaultEffort  int   `json:"default_effort"`
		EffortOptions  []int `json:"effort_options"`
	} `json:"thinking"`
}

func effortName(value int) string {
	names := [...]string{"", "low", "medium", "high", "xhigh", "max"}
	if value < 1 || value >= len(names) {
		return ""
	}
	return names[value]
}

func (m ModelInfo) Alias() string {
	return m.ID + "-" + string(m.Mode)
}

func (m ModelInfo) HostModel(prefix string) pluginapi.ModelInfo {
	id := m.Alias()
	row := pluginapi.ModelInfo{
		ID: prefix + id, Name: id, DisplayName: m.DisplayName + " (" + string(m.Mode) + ")",
		Object: "model", OwnedBy: "stepfun", MaxCompletionTokens: int64(m.MaxTokens),
		SupportedInputModalities: []string{"text"}, SupportedOutputModalities: []string{"text"},
	}
	if m.SupportsVision {
		row.SupportedInputModalities = append(row.SupportedInputModalities, "image")
	}
	if m.SupportsThinking {
		// CPA also needs the compatibility values accepted from older clients;
		// the plugin maps those to the closest tier Studio actually provides.
		row.Thinking = &pluginapi.ThinkingSupport{
			Levels: []string{"low", "medium", "high", "xhigh", "max", "ultra"}, ZeroAllowed: true,
		}
		row.SupportedParameters = append(row.SupportedParameters, "reasoning_effort")
	}
	if m.SupportsTools {
		row.SupportedParameters = append(row.SupportedParameters, "tools", "tool_choice")
	}
	if m.SupportsWebSearch {
		row.SupportedParameters = append(row.SupportedParameters, "web_search")
	}
	for _, options := range m.Parameters {
		row.SupportedParameters = append(row.SupportedParameters, options.Key)
	}
	return row
}

func convertCatalog(rows []catalogRow, mode Mode) []ModelInfo {
	result := make([]ModelInfo, 0, len(rows))
	known := make(map[string]bool, len(rows))
	for _, row := range rows {
		id := strings.TrimSpace(row.Model)
		if id == "" || known[id] {
			continue
		}
		known[id] = true
		m := ModelInfo{
			ID: id, DisplayName: row.DisplayName, Mode: mode,
			SupportsThinking: row.Thinking.Mode >= 2, DefaultThinking: row.Thinking.DefaultEnabled,
			DefaultEffort: effortName(row.Thinking.DefaultEffort),
		}
		if m.DisplayName == "" {
			m.DisplayName = m.ID
		}
		for _, n := range row.Thinking.EffortOptions {
			if name := effortName(n); name != "" {
				m.AllowedEfforts = append(m.AllowedEfforts, name)
			}
		}
		if mode == Playground {
			m.SupportsVision = row.Multimodal
			m.SupportsTools = true
			m.SupportsWebSearch = true
			for _, slider := range row.Config {
				switch slider.Key {
				case "max_tokens":
					m.MaxTokens = int(slider.Max)
					fallthrough
				case "temperature", "top_p", "frequency_penalty":
					m.Parameters = append(m.Parameters, slider)
				}
			}
		}
		result = append(result, m)
	}
	return result
}

func (c *Client) ListModels(ctx context.Context, mode Mode) ([]ModelInfo, error) {
	var result struct {
		Chat struct {
			Models []catalogRow `json:"models"`
		} `json:"chat"`
		Models []catalogRow `json:"models"`
	}
	path := taskCatalogPath
	if mode == Playground {
		path = playgroundCatalogPath
	}
	if err := c.studioJSON(ctx, path, struct{}{}, &result); err != nil {
		return nil, err
	}
	if mode == Playground {
		result.Models = result.Chat.Models
	}
	if len(result.Models) == 0 {
		return nil, fmt.Errorf("Studio returned no %s models", mode)
	}
	return convertCatalog(result.Models, mode), nil
}

func FallbackModels(mode Mode) []ModelInfo {
	sliders := []NumericParameter{
		{Key: "temperature", Default: 1, Min: 0, Max: 1},
		{Key: "top_p", Default: .95, Min: 0, Max: 1},
		{Key: "max_tokens", Default: 64000, Min: 1, Max: 64000},
		{Key: "frequency_penalty", Default: 0, Min: 0, Max: 2},
	}
	rows := []catalogRow{
		{Model: "step-5", DisplayName: "Step 5", Multimodal: true, Config: sliders},
		{Model: "step-5-preview", DisplayName: "Step 5 Preview", Multimodal: true, Config: sliders},
		{Model: "step-3.7-flash", DisplayName: "Step 3.7 Flash", Multimodal: true, Config: sliders},
		{Model: "step-3.5-flash-2603", DisplayName: "Step 3.5 Flash", Config: sliders},
	}
	efforts := [][]int{{1, 2, 3, 4, 5}, {1, 2, 3}, {1, 2, 3}, {1, 3}}
	defaults := []int{3, 2, 2, 1}
	for i := range rows {
		rows[i].Thinking.Mode = 3
		rows[i].Thinking.DefaultEnabled = true
		rows[i].Thinking.DefaultEffort = defaults[i]
		rows[i].Thinking.EffortOptions = efforts[i]
	}
	return convertCatalog(rows, mode)
}

func ParseModel(name string) (string, Mode) {
	name = strings.TrimSpace(strings.ToLower(name))
	mode := Playground
	switch {
	case strings.HasSuffix(name, "-task"):
		name, mode = strings.TrimSuffix(name, "-task"), Task
	case strings.HasSuffix(name, "-playground"):
		name = strings.TrimSuffix(name, "-playground")
	}
	if name == "step-3.5-flash" {
		name = "step-3.5-flash-2603"
	}
	return name, mode
}

func FindModel(models []ModelInfo, id string) (ModelInfo, bool) {
	for _, model := range models {
		if model.ID == id {
			return model, true
		}
	}
	return ModelInfo{}, false
}
