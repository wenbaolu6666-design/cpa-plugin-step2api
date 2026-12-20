package cpa

import (
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	PluginID          = "step-studio-oauth"
	PluginName        = "Step Studio"
	PluginDisplayName = "Step Studio OAuth"
	ProviderID        = "step-studio"
	OAuthProviderID   = ProviderID
)

var Version = "1.0.78-test.safety-task.2"

type PluginConfig struct {
	Enabled                    bool       `yaml:"enabled"`
	BaseURL                    string     `yaml:"base_url"`
	Proxy                      string     `yaml:"proxy"`
	ModelPrefix                string     `yaml:"model_prefix"`
	RouteUnprefixedModels      bool       `yaml:"route_unprefixed_models"`
	PlanWeight                 int        `yaml:"plan_weight"`
	StudioWeight               int        `yaml:"studio_weight"`
	PlanProvider               string     `yaml:"plan_provider"`
	DefaultWebSearch           bool       `yaml:"default_web_search"`
	DefaultThinking            bool       `yaml:"default_thinking"`
	DefaultEffort              string     `yaml:"default_effort"`
	PlaygroundThinking         modeToggle `yaml:"playground_thinking"`
	PlaygroundEffort           string     `yaml:"playground_effort"`
	PlaygroundWebSearch        modeToggle `yaml:"playground_web_search"`
	PlaygroundTemperature      *float64   `yaml:"playground_temperature"`
	PlaygroundTopP             *float64   `yaml:"playground_top_p"`
	PlaygroundMaxTokens        *int       `yaml:"playground_max_tokens"`
	PlaygroundFrequencyPenalty *float64   `yaml:"playground_frequency_penalty"`
	TaskThinking               modeToggle `yaml:"task_thinking"`
	TaskEffort                 string     `yaml:"task_effort"`
	SyncAuthFiles              bool       `yaml:"sync_auth_files"`
	DataDir                    string     `yaml:"data_dir"`
	BrowserPath                string     `yaml:"browser_path"`
	LoginTimeoutSeconds        int        `yaml:"login_timeout_seconds"`
	StudioMaxConcurrency       int        `yaml:"studio_max_concurrency"`
	StudioSlotWaitSeconds      int        `yaml:"studio_slot_wait_seconds"`
	UpstreamWaitSeconds        int        `yaml:"upstream_concurrency_wait_seconds"`
	UpstreamDrainSeconds       int        `yaml:"upstream_drain_timeout_seconds"`
}

func DefaultPluginConfig() PluginConfig {
	return PluginConfig{
		Enabled:               true,
		BaseURL:               "https://studio.stepfun.com",
		ModelPrefix:           "step2api/",
		RouteUnprefixedModels: true,
		PlanWeight:            3,
		StudioWeight:          1,
		PlanProvider:          "openai-compatible-step",
		DefaultWebSearch:      true,
		DefaultThinking:       true,
		DefaultEffort:         "medium",
		SyncAuthFiles:         true,
		DataDir:               "~/.step2api",
		LoginTimeoutSeconds:   300,
		StudioMaxConcurrency:  2,
		StudioSlotWaitSeconds: 45,
		UpstreamWaitSeconds:   90,
		UpstreamDrainSeconds:  180,
	}
}

func ParsePluginConfig(rawYAML []byte) (PluginConfig, error) {
	cfg := DefaultPluginConfig()
	if len(rawYAML) == 0 {
		return cfg, nil
	}

	var root struct {
		Plugins struct {
			Configs map[string]yaml.Node `yaml:"configs"`
		} `yaml:"plugins"`
	}

	if err := yaml.Unmarshal(rawYAML, &root); err != nil {
		return cfg, err
	}
	node := root.Plugins.Configs[PluginID]
	if node.Kind == 0 {
		node = root.Plugins.Configs["Step-Studio"]
	}
	if node.Kind == 0 {
		node = root.Plugins.Configs["step2api"]
	}
	if node.Kind != 0 {
		if err := node.Decode(&cfg); err != nil {
			return DefaultPluginConfig(), err
		}
	} else if err := yaml.Unmarshal(rawYAML, &cfg); err != nil {
		return DefaultPluginConfig(), err
	}
	defaults := DefaultPluginConfig()
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaults.BaseURL
	}
	if cfg.ModelPrefix == "" {
		cfg.ModelPrefix = defaults.ModelPrefix
	}
	if cfg.DefaultEffort == "" {
		cfg.DefaultEffort = defaults.DefaultEffort
	}
	return cfg, nil
}

func CleanModelName(model, prefix string) string {
	m := strings.TrimSpace(model)
	if prefix != "" && strings.HasPrefix(m, prefix) {
		m = strings.TrimPrefix(m, prefix)
	}
	m = strings.TrimPrefix(m, "Step-Studio/")
	m = strings.TrimPrefix(m, "step2api/")
	m = strings.TrimPrefix(m, "stepstudio/")
	m = strings.TrimPrefix(m, "step/")
	return m
}
