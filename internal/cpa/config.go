package cpa

import (
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	PluginID   = "step2api"
	PluginName = "Step2API"
	ProviderID = "step2api"
	Version    = "1.0.72"
)

type PluginConfig struct {
	Enabled               bool   `yaml:"enabled"`
	BaseURL               string `yaml:"base_url"`
	Proxy                 string `yaml:"proxy"`
	ModelPrefix           string `yaml:"model_prefix"`
	RouteUnprefixedModels bool   `yaml:"route_unprefixed_models"`
	PlanWeight            int    `yaml:"plan_weight"`
	StudioWeight          int    `yaml:"studio_weight"`
	PlanProvider          string `yaml:"plan_provider"`
	DefaultThinking       bool   `yaml:"default_thinking"`
	DefaultEffort         string `yaml:"default_effort"`
	SyncAuthFiles         bool   `yaml:"sync_auth_files"`
	DataDir               string `yaml:"data_dir"`
	BrowserPath           string `yaml:"browser_path"`
	LoginTimeoutSeconds   int    `yaml:"login_timeout_seconds"`
	StudioMaxConcurrency  int    `yaml:"studio_max_concurrency"`
	StudioSlotWaitSeconds int    `yaml:"studio_slot_wait_seconds"`
	UpstreamWaitSeconds   int    `yaml:"upstream_concurrency_wait_seconds"`
	UpstreamDrainSeconds  int    `yaml:"upstream_drain_timeout_seconds"`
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
			Configs struct {
				Step2API PluginConfig `yaml:"step2api"`
			} `yaml:"configs"`
		} `yaml:"plugins"`
	}

	if err := yaml.Unmarshal(rawYAML, &root); err == nil && root.Plugins.Configs.Step2API.BaseURL != "" {
		c := root.Plugins.Configs.Step2API
		if c.ModelPrefix == "" {
			c.ModelPrefix = cfg.ModelPrefix
		}
		if c.DefaultEffort == "" {
			c.DefaultEffort = cfg.DefaultEffort
		}
		return c, nil
	}

	_ = yaml.Unmarshal(rawYAML, &cfg)
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://studio.stepfun.com"
	}
	return cfg, nil
}

func CleanModelName(model, prefix string) string {
	m := strings.TrimSpace(model)
	if prefix != "" && strings.HasPrefix(m, prefix) {
		m = strings.TrimPrefix(m, prefix)
	}
	m = strings.TrimPrefix(m, "step2api/")
	m = strings.TrimPrefix(m, "stepstudio/")
	m = strings.TrimPrefix(m, "step/")
	return m
}

