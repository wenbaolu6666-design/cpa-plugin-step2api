package cpa

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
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

// The local desktop can launch Studio directly. Keep the single-use loopback
// link for clients that ask to open the authorization manually.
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
	browser, _ := req.Metadata["browser"].(string)
	browser = strings.ToLower(strings.TrimSpace(browser))
	autoOpen := browser != "" && browser != "none" && fmt.Sprint(req.Metadata["auto_open"]) != "false"
	path := "/login/" + session.state
	if autoOpen {
		// ECPA leaves plugin resource links alone. The plugin already opens
		// the isolated Studio window, so the desktop must not open this link.
		path = "/v0/resource/plugins/" + PluginID + path
	}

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
	if autoOpen {
		_ = p.openStudioLogin(session) // surfaced by the next status poll
	}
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
		fileName, metadata, err := matchLoginCredential(strings.TrimSpace(req.Host.AuthDir), &payload)
		if err != nil {
			return nil, err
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

// Keep an existing file and its preferences when the same upstream account
// signs in again from a different temporary browser profile.
func matchLoginCredential(authDir string, payload *AuthFilePayload) (string, map[string]any, error) {
	fileName, err := accountFilename(payload.AccountID)
	if err != nil || authDir == "" {
		return fileName, nil, err
	}
	root, err := os.OpenRoot(authDir)
	if err != nil {
		return "", nil, err
	}
	defer root.Close()

	accountID := stepstudio.OasisAccountID(payload.OasisToken)
	names := []string{fileName}
	if accountID != "" {
		dir, err := root.Open(".")
		if err != nil {
			return "", nil, err
		}
		entries, err := dir.Readdirnames(-1)
		_ = dir.Close()
		if err != nil {
			return "", nil, err
		}
		slices.Sort(entries)
		for _, name := range entries {
			if !strings.EqualFold(name, fileName) && studioCredentialFileID(name) != "" {
				names = append(names, name)
			}
		}
	}

	for _, name := range names {
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		raw, err := root.ReadFile(name)
		if err != nil {
			continue
		}
		var metadata map[string]any
		if json.Unmarshal(raw, &metadata) != nil {
			continue
		}
		token, _ := metadata["oasis_token"].(string)
		if accountID != "" && (stepstudio.IsGuestToken(token) || stepstudio.OasisAccountID(token) != accountID) {
			continue
		}
		fileID := studioCredentialFileID(name)
		if _, err := accountFilename(fileID); err != nil {
			continue
		}
		if storedID, _ := metadata["account_id"].(string); storedID != "" {
			if _, err := accountFilename(storedID); err == nil {
				fileID = storedID
			}
		}
		payload.AccountID = fileID
		payload.Name, _ = metadata["name"].(string)
		payload.Disabled, _ = metadata["disabled"].(bool)
		return name, metadata, nil
	}
	return fileName, nil, nil
}
