package cpa

import (
	"context"
	"sync"
	"time"

	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
)

type studioCatalog struct {
	mu      sync.Mutex
	base    string
	checked time.Time
	modes   map[stepstudio.Mode][]stepstudio.ModelInfo
}

var studioModes = []stepstudio.Mode{stepstudio.Playground, stepstudio.Task}

func catalogCredential(accounts []localAccountInfo) (string, string) {
	for _, account := range accounts {
		if !account.Disabled && account.token != "" {
			return account.token, account.webID
		}
	}
	return "", ""
}

func (p *Plugin) catalogModels(token, webID string) []stepstudio.ModelInfo {
	cfg := p.Config()
	catalog := &p.catalog
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	if catalog.base != cfg.BaseURL || catalog.modes == nil {
		catalog.base = cfg.BaseURL
		catalog.checked = time.Time{}
		catalog.modes = make(map[stepstudio.Mode][]stepstudio.ModelInfo, len(studioModes))
		for _, mode := range studioModes {
			catalog.modes[mode] = stepstudio.FallbackModels(mode)
		}
	}
	if token != "" && time.Since(catalog.checked) >= 15*time.Minute {
		client := stepstudio.NewClient(cfg.BaseURL, token, webID, nil)
		ctx, cancel := context.WithTimeout(p.ctx, 1400*time.Millisecond)
		defer cancel()
		type result struct {
			mode   stepstudio.Mode
			models []stepstudio.ModelInfo
		}
		results := make(chan result, len(studioModes))
		for _, mode := range studioModes {
			go func(mode stepstudio.Mode) {
				models, _ := client.ListModels(ctx, mode)
				results <- result{mode, models}
			}(mode)
		}
		for range studioModes {
			item := <-results
			if len(item.models) > 0 {
				catalog.modes[item.mode] = item.models
			}
		}
		catalog.checked = time.Now()
	}
	var models []stepstudio.ModelInfo
	for _, mode := range studioModes {
		models = append(models, catalog.modes[mode]...)
	}
	return models
}

func (c *studioCatalog) find(id string, mode stepstudio.Mode) (stepstudio.ModelInfo, bool) {
	c.mu.Lock()
	models := c.modes[mode]
	c.mu.Unlock()
	if models == nil {
		models = stepstudio.FallbackModels(mode)
	}
	return stepstudio.FindModel(models, id)
}
