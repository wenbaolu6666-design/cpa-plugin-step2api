package cpa

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
	"github.com/google/uuid"
)

type authLoginSession struct {
	state     string
	expiresAt time.Time
	ctx       context.Context
	cancel    context.CancelFunc
	started   bool
	startErr  string
}

// Start returns a short-lived loopback URL because Studio exposes a browser
// sign-in. ECPA opens the URL on an explicit user action and polls the standard
// host OAuth endpoint. The loopback handler only launches the isolated window.
func (p *Plugin) handleAuthLoginStart(raw []byte) (any, error) {
	var req rpcAuthLoginStartRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("decode auth.login.start request: %w", err)
		}
	}
	timeout := time.Duration(p.Config().LoginTimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for local Studio sign-in: %w", err)
	}
	ctx, cancel := context.WithTimeout(p.ctx, timeout)
	expiresAt, _ := ctx.Deadline()
	session := &authLoginSession{state: uuid.NewString(), expiresAt: expiresAt, ctx: ctx, cancel: cancel}
	address := listener.Addr().String()
	path := "/login/" + session.state

	p.loginStateMu.Lock()
	if previous := p.authLogin; previous != nil {
		previous.cancel()
	}
	p.authLogin = session
	p.loginStateMu.Unlock()

	server := &http.Server{
		ReadHeaderTimeout: 3 * time.Second,
		IdleTimeout:       3 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host != address || r.URL.Path != path || r.Method != http.MethodGet {
				http.NotFound(w, r)
				return
			}
			if strings.Contains(r.Header.Get("Sec-Purpose")+" "+r.Header.Get("Purpose"), "prefetch") {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			if err := p.openStudioLogin(session); err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = fmt.Fprintln(w, "请在单独打开的 Studio 登录窗口完成授权，然后返回 EasyCLIProxyAPI。")
		}),
	}
	go func() {
		defer server.Close()
		stop := context.AfterFunc(ctx, func() { _ = server.Close() })
		defer stop()
		_ = server.Serve(listener)
	}()
	return pluginapi.AuthLoginStartResponse{
		Provider: OAuthProviderID, URL: "http://" + address + path, State: session.state, ExpiresAt: expiresAt,
	}, nil
}

func (p *Plugin) openStudioLogin(session *authLoginSession) error {
	p.loginStateMu.Lock()
	defer p.loginStateMu.Unlock()
	if p.authLogin != session || session.ctx.Err() != nil {
		return fmt.Errorf("Studio 登录已失效，请在 EasyCLIProxyAPI 重新生成链接")
	}
	if !session.started {
		session.started = true
		if _, err := p.startBrowserLogin(session.ctx, session.state, true); err != nil {
			session.startErr = err.Error()
		}
	}
	if session.startErr != "" {
		return fmt.Errorf("%s", session.startErr)
	}
	return nil
}

func (p *Plugin) handleAuthLoginPoll(raw []byte) (any, error) {
	var req rpcAuthLoginPollRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, fmt.Errorf("decode auth.login.poll request: %w", err)
	}
	p.loginStateMu.Lock()
	session := p.authLogin
	if session == nil || session.state != req.State || session.ctx.Err() != nil {
		p.loginStateMu.Unlock()
		return pluginapi.AuthLoginPollResponse{
			Status: pluginapi.AuthLoginStatusError, Message: "Studio 登录已过期或已被替换",
		}, nil
	}
	startErr := session.startErr
	snapshot := p.browserLoginSnapshot()
	p.loginStateMu.Unlock()

	if startErr != "" {
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: startErr}, nil
	}
	if snapshot == nil || snapshot.ID != req.State {
		return pluginapi.AuthLoginPollResponse{
			Status: pluginapi.AuthLoginStatusPending, Message: "请在 EasyCLIProxyAPI 中打开授权链接",
		}, nil
	}
	switch snapshot.Status {
	case browserLoginSuccess:
		if snapshot.Account == nil {
			break
		}
		payload := *snapshot.Account
		fileName, err := accountFilename(payload.AccountID)
		if err != nil {
			return nil, err
		}
		var metadata map[string]any
		if authDir := strings.TrimSpace(req.Host.AuthDir); authDir != "" {
			if root, name, openErr := openAccountFile(authDir, payload.AccountID); openErr == nil {
				defer root.Close()
				if raw, readErr := root.ReadFile(name); readErr == nil {
					_ = json.Unmarshal(raw, &metadata)
					payload.Disabled, _ = metadata["disabled"].(bool)
				}
			}
		}
		return pluginapi.AuthLoginPollResponse{
			Status: pluginapi.AuthLoginStatusSuccess, Message: "Studio 授权成功",
			Auth: stepAuthData(payload, fileName, metadata),
		}, nil
	case browserLoginError, browserLoginCancelled:
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: snapshot.Message}, nil
	}
	return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusPending, Message: snapshot.Message}, nil
}
