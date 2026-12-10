package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// This fixture emulates the browser DevTools protocol with a synthetic token.
// It never opens a real browser or contacts a provider.
func main() {
	var profile string
	for _, arg := range os.Args[1:] {
		if value, ok := strings.CutPrefix(arg, "--user-data-dir="); ok {
			profile = value
		}
	}
	if profile == "" || os.Getenv("STEP2API_TEST_BROWSER_TOKEN") == "" {
		panic("fixture needs a temporary profile and synthetic test token")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	address := listener.Addr().String()
	startedAt := time.Now()
	mux := http.NewServeMux()
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "[]")
	})
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"webSocketDebuggerUrl": "ws://" + address + "/cdp"})
	})
	mux.HandleFunc("/cdp", func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		conn, upgradeErr := upgrader.Upgrade(w, r, nil)
		if upgradeErr != nil {
			return
		}
		defer conn.Close()
		var call struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if readErr := conn.ReadJSON(&call); readErr != nil || call.Method != "Storage.getCookies" {
			return
		}
		token := os.Getenv("STEP2API_TEST_BROWSER_TOKEN")
		if guest := os.Getenv("STEP2API_TEST_BROWSER_GUEST"); guest != "" && time.Since(startedAt) < 2*time.Second {
			token = guest
		}
		cookies := []map[string]string{
			{"name": "Oasis-Token", "value": token, "domain": ".stepfun.com"},
			{"name": "Oasis-Webid", "value": filepath.Base(profile), "domain": ".stepfun.com"},
		}
		_ = conn.WriteJSON(map[string]any{"id": call.ID, "result": map[string]any{"cookies": cookies}})
	})
	port := listener.Addr().(*net.TCPAddr).Port
	if err := os.WriteFile(filepath.Join(profile, "DevToolsActivePort"), []byte(fmt.Sprintf("%d\n/cdp\n", port)), 0600); err != nil {
		panic(err)
	}
	if err := http.Serve(listener, mux); err != nil {
		panic(err)
	}
}
