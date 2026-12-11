"""Exercise the published CPA host and a native plugin against synthetic Studio sessions."""
import base64
from email import policy
from email.parser import BytesParser
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode
from urllib.request import Request, urlopen


def oasis(access_seconds, **extra):
    def jwt(seconds):
        claims = json.dumps({"exp": int(time.time()) + seconds, **extra}).encode()
        encoded = base64.urlsafe_b64encode(claims).rstrip(b"=").decode()
        return f"eyJhbGciOiJub25lIn0.{encoded}.test"

    return jwt(access_seconds) + "..." + jwt(86400)


class StudioStub(BaseHTTPRequestHandler):
    updated_token = oasis(1800)
    old_token = oasis(185)
    refreshes = []
    chats = []
    tasks = []

    def catalog_rows(self, models):
        return [{
            "model": model, "display_name": model, "is_multimodal": model != "step-3.5-flash-2603",
            "thinking": {"mode": 3, "default_enabled": True, "default_effort": 2,
                         "effort_options": [1, 2, 3, 4, 5] if model == "step-5" else [1, 2, 3]},
            "config": [
                {"key": "temperature", "default_value": 1, "min": 0, "max": 1},
                {"key": "top_p", "default_value": .95, "min": 0, "max": 1},
                {"key": "max_tokens", "default_value": 64000, "min": 1, "max": 64000},
                {"key": "frequency_penalty", "default_value": 0, "min": 0, "max": 2},
            ],
        } for model in models]

    def do_GET(self):
        if self.path != "/api/stdhttp/v1/studio/workspaces/100/messages/202/events?last_seq=0":
            self.send_error(404)
            return
        events = [
            ("message_start", {"message_id": "202"}),
            ("tool_call_start", {"block_index": 1, "tool_name": "remote_bash", "arguments_json": "{}"}),
            ("tool_call_end", {"block_index": 1}),
            ("text_delta", {"delta": "workspace fixture"}),
            ("final", {"usage": {"tokens_in": 81, "tokens_out": 12, "cached_tokens": 42}}),
            ("done", {}),
        ]
        self.reply(b"".join(b"data: " + json.dumps({"type": kind, "data": value}).encode() + b"\n\n"
                            for kind, value in events), "text/event-stream")

    def log_message(self, *args):
        pass

    def reply(self, data, content_type="application/json"):
        self.send_response(200)
        self.send_header("Content-Type", content_type)
        self.end_headers()
        self.wfile.write(data)

    def do_POST(self):
        raw = self.rfile.read(int(self.headers.get("Content-Length", "0")))
        if self.path == "/api/stdhttp/v1/studio/workspaces/100/files":
            assert self.headers.get("Content-Type", "").startswith("multipart/form-data; boundary=")
            message = BytesParser(policy=policy.default).parsebytes(
                f"Content-Type: {self.headers['Content-Type']}\r\n\r\n".encode() + raw
            )
            parts = list(message.iter_parts())
            assert len(parts) == 1 and parts[0].get_param("name", header="content-disposition") == "file"
            assert parts[0].get_content_type() == "image/png" and parts[0].get_payload(decode=True).startswith(bytes.fromhex("89504e47"))
            self.reply(b'{"data":{"file":{"path":"uploads/fixture.png","name":"fixture.png"}}}')
            return
        body = json.loads(raw or b"{}")
        if self.path.endswith("/RefreshToken"):
            self.refreshes.append((self.headers.get("Oasis-Webid"), self.headers.get("Cookie")))
            self.reply(json.dumps({"token": self.updated_token}).encode())
        elif self.path.endswith("/QueryStudioRateLimit"):
            self.reply(json.dumps({
                "free_rate": 0.62,
                "five_hour_usage_left_rate": 0.5,
                "five_hour_usage_reset_time": "1798282800",
                "weekly_usage_left_rate": 0.7,
                "weekly_usage_reset_time": "1798582800",
                "credit_rate_limit": {
                    "subscription_credit_left_rate": 0.8,
                    "subscription_credit_reset_time": "1798282800",
                },
            }).encode())
        elif self.path.endswith("/GetStepPlanStatus"):
            self.reply(json.dumps({
                "status": 0,
                "subscription": {"name": "Plus", "auto_renew": True, "expired_at": "1798286035"},
                "next_renew": {"next_deduct_at": "1798286035"},
            }).encode())
        elif self.path.endswith("/GetStudioPlaygroundConfig"):
            models = self.catalog_rows(["step-5", "step-5-preview", "step-3.7-flash", "step-3.5-flash-2603"])
            self.reply(json.dumps({"chat": {"models": models}, "asr": {"models": [{"model": "fixture-asr"}]}}).encode())
        elif self.path.endswith("/ListStudioModelConfigs"):
            models = self.catalog_rows(["step-5", "step-5-preview", "step-3.7-flash", "step-fixture-task-only"])
            self.reply(json.dumps({"models": models}).encode())
        elif self.path.endswith("/CreateStudioWorkspace"):
            self.reply(b'{"workspace":{"workspace_id":"100"}}')
        elif self.path.endswith("/CreateConversation"):
            if "workspaceId" in body:
                assert body["workspaceId"] == "100"
                self.reply(b'{"conversation":{"conversation_id":201}}')
            else:
                self.reply(b'{"conversation":{"conversation_id":"201"}}')
        elif self.path.endswith("/StartStudioWorkspaceRun"):
            assert body["workspaceId"] == "100" and body["conversationId"] == "201"
            self.tasks.append(body)
            self.reply(b'{"assistant_message_id":202}')
        elif self.path == "/api/stdhttp/v1/studio/stream":
            self.chats.append(body["chat"])
            events = [("text_delta", {"delta": "fixture response"})]
            if "trigger_fixture_tool" in body["chat"]["content"]:
                events = [
                    ("tool_call_start", {
                        "block_index": 0, "tool_call_id": "fixture-id",
                        "tool_name": "echo_tool", "arguments_json": "{}",
                    }),
                    ("content_block_stop", {"block_index": 0}),
                ]
            events += [
                ("message_delta", {"finish_reason": "stop"}),
                ("message_stop", {}),
                ("final", {"usage": {"tokens_in": 20, "tokens_out": 4, "cached_tokens": 7}}),
                ("done", {}),
            ]
            delayed_tool = "trigger_delayed_fixture_tool" in body["chat"]["content"]
            if delayed_tool:
                events = [
                    ("tool_call_start", {
                        "block_index": 0, "tool_call_id": "late-fixture-id",
                        "tool_name": "echo_tool", "arguments_json": "{}",
                    }),
                    ("content_block_stop", {"block_index": 0}),
                    ("text_delta", {"delta": "Studio internal continuation"}),
                    ("final", {"usage": {"tokens_in": 0, "tokens_out": 0}}),
                    ("final", {"usage": {"tokens_in": 41, "tokens_out": 8, "cached_tokens": 9}}),
                    ("done", {}),
                ]
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            for event, data in events:
                if delayed_tool and event == "final" and data["usage"]["tokens_in"] != 0:
                    time.sleep(22)
                self.wfile.write(b"data: " + json.dumps({"type": event, "data": data}).encode() + b"\n\n")
                self.wfile.flush()
        else:
            self.send_error(404)


def wait_for(description, predicate, timeout=35):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            result = predicate()
            if result:
                return result
        except (FileNotFoundError, TimeoutError, URLError):
            pass
        time.sleep(0.25)
    raise AssertionError(f"timed out waiting for {description}")


def main(core, plugin, browser):
    browser_token = oasis(1800, oasis_id=9007199254740993, mode=2, activated=True)
    guest_token = oasis(1800, oasis_id=9007199254740994, mode=1, activated=False)
    with tempfile.TemporaryDirectory(prefix="step2api-e2e-") as temp, ThreadingHTTPServer(("127.0.0.1", 0), StudioStub) as studio:
        work = Path(temp)
        plugin_dir = work / "plugins/linux/amd64"
        plugin_dir.mkdir(parents=True)
        shutil.copy2(plugin, plugin_dir / "step-studio-oauth.so")
        auth_dir = work / "oauth"
        auth_dir.mkdir()
        old = auth_dir / "step2api-legacy.json"
        old.write_text(json.dumps({
            "type": "step2api", "account_id": "legacy", "web_id": "legacy-web",
            "oasis_token": StudioStub.old_token, "note": "retain old credential settings",
        }))
        with socket.socket() as reserve:
            reserve.bind(("127.0.0.1", 0))
            port = reserve.getsockname()[1]
        url = f"http://127.0.0.1:{port}"
        config = work / "config.yaml"
        config.write_text(f"""server:
  host: 127.0.0.1
  port: {port}
management:
  allow-remote: false
  secret-key: fixture-management
  disable-control-panel: true
access:
  api-keys:
    - fixture-api
oauth:
  auth-dir: {json.dumps(str(auth_dir))}
observability:
  usage:
    usage-statistics-enabled: true
plugins:
  enabled: true
  dir: plugins
  configs:
    step-studio-oauth:
      enabled: true
      base_url: http://127.0.0.1:{studio.server_port}
      browser_path: {json.dumps(str(browser))}
      default_thinking: false
""")
        threading.Thread(target=studio.serve_forever, daemon=True).start()
        log = work / "host.log"
        with log.open("w") as log_stream, subprocess.Popen(
            [core, "-config", str(config)], cwd=work, stdout=log_stream, stderr=subprocess.STDOUT,
            env={**os.environ, "STEP2API_TEST_BROWSER_TOKEN": browser_token,
                 "STEP2API_TEST_BROWSER_GUEST": guest_token},
        ) as host:
            def request(path, *, management=False, data=None):
                credential = "fixture-management" if management else "fixture-api"
                req = Request(url + path, headers={
                    "Authorization": f"Bearer {credential}", "Content-Type": "application/json",
                }, data=json.dumps(data).encode() if data is not None else None)
                with urlopen(req, timeout=3) as response:
                    return json.load(response)

            def check_old_auth():
                old_data = json.loads(old.read_text())
                return old_data if old_data["oasis_token"] == StudioStub.updated_token else None

            try:
                # No status, model, or quota request is made before this file changes.
                refreshed = wait_for("idle host refresh and persisted credential", check_old_auth)
                assert refreshed["note"] == "retain old credential settings"
                assert refreshed["type"] == "step-studio" and refreshed["oauth_provider"] == "step-studio"
                assert StudioStub.refreshes == [("legacy-web", "Oasis-Token=" + StudioStub.old_token)]
                print("PASS: existing credential renewed in the idle CPA host and retained its note", flush=True)

                start = request("/v8/management/oauth/auth-url?provider=step-studio&browser=none&auto_open=false", management=True)
                query = urlencode({"state": start["state"]})
                status_path = "/v8/management/oauth/status?" + query
                assert request(status_path, management=True)["status"] == "wait"
                with urlopen(start["url"], timeout=5) as launch:
                    assert launch.status == 200
                def login_complete():
                    status = request(status_path, management=True)
                    assert status["status"] != "error", status
                    return status["status"] == "ok"
                time.sleep(0.8)
                assert request(status_path, management=True)["status"] == "wait", "guest session was accepted"
                assert list(auth_dir.glob("*.json")) == [old]
                wait_for("standard ECPA login completion", login_complete)
                credentials = list(auth_dir.glob("*.json"))
                assert len(credentials) == 2, [file.name for file in credentials]
                new = next(file for file in credentials if file != old)
                persisted = json.loads(new.read_text())
                assert persisted["oasis_token"] == browser_token
                assert persisted["type"] == "step-studio" and persisted["oauth_provider"] == "step-studio"
                auth_rows = request("/v8/management/credentials", management=True)["files"]
                studio_rows = [row for row in auth_rows if row.get("name") in {file.name for file in credentials}]
                assert len(studio_rows) == 2
                assert all(row.get("provider") == "step-studio" and row.get("supports_quota") for row in studio_rows)
                print("PASS: existing and new credentials expose the renamed provider and still support quota", flush=True)
                try:
                    urlopen(url + "/v0/resource/plugins/step-studio-oauth/accounts", timeout=3)
                    raise AssertionError("old account page is still served")
                except HTTPError as err:
                    assert err.code == 404
                print("PASS: manual browser launch ignores the guest session and persists one signed-in credential", flush=True)

                persisted["note"] = "preserve this account note"
                new.write_text(json.dumps(persisted))
                previous_webid = persisted["web_id"]
                start = request("/v8/management/oauth/auth-url?provider=step-studio&browser=default", management=True)
                assert "/v0/resource/plugins/step-studio-oauth/login/" in start["url"]
                status_path = "/v8/management/oauth/status?" + urlencode({"state": start["state"]})
                wait_for("automatic ECPA login without visiting the loopback URL", login_complete)
                assert set(auth_dir.glob("*.json")) == {old, new}, "same account created a duplicate"
                after_login = json.loads(new.read_text())
                assert after_login["note"] == "preserve this account note" and after_login["web_id"] != previous_webid
                print("PASS: automatic login opens only Studio and relogin updates the existing credential", flush=True)

                row = next(row for row in request("/v8/management/credentials", management=True)["files"]
                           if row.get("name") == new.name)
                quota = request("/v8/management/plugins/step-studio-oauth/quota", management=True,
                                data={"auth_index": row["auth_index"]})
                windows = quota["groups"][0]["buckets"]
                assert len(windows) == 4 and all(window.get("resetTime") for window in windows)
                assert quota["subscription"]["plan"] == "Plus"
                assert "有效期至" in windows[-1]["description"] and "下次扣费" in windows[-1]["description"]
                print("PASS: real quota response retains all fixture windows, reset dates, plan and expiration", flush=True)

                advertised = {model["id"] for model in request("/v1/models")["data"] if model["id"].startswith("step2api/")}
                expected = {"step2api/" + model + "-" + mode for mode, models in (
                    ("playground", ("step-5", "step-5-preview", "step-3.7-flash", "step-3.5-flash-2603")),
                    ("task", ("step-5", "step-5-preview", "step-3.7-flash", "step-fixture-task-only")),
                ) for model in models}
                assert advertised == expected, advertised
                pg = request("/v1/chat/completions", data={
                    "model": "step2api/step-5-playground",
                    "messages": [{"role": "user", "content": "exercise sliders"}],
                    "reasoning_effort": "max", "temperature": 0,
                    "max_tokens": 12, "top_p": 0.41, "frequency_penalty": 1.25,
                })
                assert pg["choices"][0]["message"]["content"] == "fixture response"
                assert StudioStub.chats[-1]["model"] == {
                    "model_id": "step-5", "config": {"thinking": True, "effort": "max", "max_tokens": 12,
                                                 "temperature": 0, "top_p": 0.41, "frequency_penalty": 1.25},
                }, StudioStub.chats[-1]["model"]
                task = {
                    "model": "step2api/step-5-task", "reasoning_effort": "max",
                    "messages": [{"role": "system", "content": "task instruction"},
                                 {"role": "user", "content": "exercise native workspace"}],
                }
                out_task = request("/v1/chat/completions", data=task)
                assert out_task["choices"][0]["message"]["content"] == "workspace fixture", out_task
                assert not out_task["choices"][0]["message"].get("tool_calls")
                assert out_task["usage"]["total_tokens"] == 93
                assert "task instruction" in StudioStub.tasks[-1]["text"]
                assert StudioStub.tasks[-1]["model"] == {"modelId": "step-5", "config": {"thinking": True, "effort": "max"}}
                image_data = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMBAAZ/J6sAAAAASUVORK5CYII="
                task_stream = Request(url + "/v1/responses", headers={
                    "Authorization": "Bearer fixture-api", "Content-Type": "application/json",
                }, data=json.dumps({
                    "model": task["model"], "stream": True, "reasoning": {"effort": "max"},
                    "input": [{"role": "user", "content": [
                        {"type": "input_text", "text": "inspect the workspace attachment"},
                        {"type": "input_image", "image_url": image_data}
                    ]}],
                }).encode())
                with urlopen(task_stream, timeout=15) as response:
                    task_frames = [json.loads(line[6:]) for line in response.read().decode().splitlines() if line.startswith("data: {")]
                task_completed = [frame["response"] for frame in task_frames if frame.get("type") == "response.completed"]
                assert len(task_completed) == 1 and task_completed[0]["usage"]["total_tokens"] == 93, task_frames
                assert "remote_bash" not in json.dumps(task_frames)
                assert StudioStub.tasks[-1]["filePaths"] == ["uploads/fixture.png"]
                request("/v8/management/observability/usage/queue?count=200", management=True)

                try:
                    request("/v1/chat/completions", data={**task, "temperature": 0})
                    raise AssertionError("Task accepted a Playground sampling control")
                except HTTPError as err:
                    assert err.code == 400
                print("PASS: two independent upstream model lists, aliases, slider parameters, Task transport and tool isolation", flush=True)


                payload = {
                    "model": "step2api/step-5-preview",
                    "messages": [{"role": "user", "content": "exercise tools"}],
                    "tools": [{"type": "function", "function": {"name": "echo_tool", "parameters": {"type": "object"}}}],
                }
                out = request("/v1/chat/completions", data=payload)
                assert out["choices"][0]["message"]["content"] == "fixture response"
                seen = StudioStub.chats[-1]
                assert seen["enable_web_search"] and not seen["model"]["config"].get("thinking", False)
                assert "echo_tool" in json.dumps(seen)
                request("/v1/chat/completions", data={**payload, "web_search": False, "reasoning_effort": "high"})
                override = StudioStub.chats[-1]
                assert not override["enable_web_search"], override["enable_web_search"]
                assert override["model"]["config"].get("thinking") and override["model"]["config"].get("effort") == "high", override["model"]["config"]
                tool_output = request("/v1/chat/completions", data={
                    **payload, "messages": [{"role": "user", "content": "trigger_fixture_tool"}],
                })
                tool_calls = tool_output["choices"][0]["message"]["tool_calls"]
                assert len(tool_calls) == 1 and tool_calls[0]["function"]["name"] == "echo_tool"
                updated_config = config.read_text() + """
      playground_thinking: true
      playground_effort: auto
      playground_web_search: "false"
      playground_temperature: 0
      playground_top_p: 0.45
      playground_max_tokens: 321
      playground_frequency_penalty: 1.2
      task_thinking: false
      task_effort: low
"""
                config.write_text(updated_config)
                def settings_reloaded():
                    request("/v1/chat/completions", data=payload)
                    chat = StudioStub.chats[-1]
                    settings = chat["model"]["config"]
                    return not chat["enable_web_search"] and settings == {
                        "max_tokens": 321, "temperature": 0, "top_p": 0.45, "frequency_penalty": 1.2,
                        "thinking": True, "effort": "medium",
                    }
                wait_for("updated plugin defaults", settings_reloaded, timeout=15)
                request("/v1/chat/completions", data={
                    **payload, "temperature": 0.21, "top_p": 0.62, "max_tokens": 12,
                    "frequency_penalty": 0, "web_search": True, "reasoning_effort": "high",
                })
                seen = StudioStub.chats[-1]
                assert seen["enable_web_search"] and seen["model"]["config"] == {
                    "max_tokens": 12, "temperature": 0.21, "top_p": 0.62, "frequency_penalty": 0, "thinking": True, "effort": "high",
                }
                request("/v1/chat/completions", data={k: v for k, v in task.items() if k != "reasoning_effort"})
                assert StudioStub.tasks[-1]["model"]["config"] == {"thinking": False}
                request("/v1/chat/completions", data=task)
                assert StudioStub.tasks[-1]["model"]["config"] == {"thinking": True, "effort": "max"}
                info = next(p for p in request("/v8/management/plugins", management=True)["plugins"] if p["id"] == "step-studio-oauth")
                assert info["metadata"]["name"] == "Step Studio OAuth", info["metadata"]["name"]
                portals = {entry["identifier"]: entry["name"] for entry in info["oauth_provider_entries"]}
                assert portals["step-studio"] == "Step Studio", portals
                fields = {field["name"]: field for field in info["metadata"]["config_fields"]}
                assert {k for k in fields if k.startswith("playground_")} == {
                    "playground_thinking", "playground_effort", "playground_web_search", "playground_temperature",
                    "playground_top_p", "playground_max_tokens", "playground_frequency_penalty",
                }
                assert {k for k in fields if k.startswith("task_")} == {"task_thinking", "task_effort"}
                assert "auto" in fields["playground_effort"]["enum_values"]
                for name in ("playground_thinking", "playground_web_search", "task_thinking"):
                    assert fields[name]["type"] == "enum" and fields[name]["enum_values"] == ["inherit", "true", "false"]
                if schema_output := os.environ.get("STEP2API_SCHEMA_OUTPUT"):
                    Path(schema_output).write_text(json.dumps(info, ensure_ascii=False), encoding="utf-8")
                options_url = "/v8/management/config/plugins/configs/step-studio-oauth"
                old_config = request(options_url, management=True)
                changed = dict(old_config, task_thinking="inherit", task_effort="low", default_thinking=True)
                raw_options = Request(url + options_url, method="PUT", headers={
                    "Authorization": "Bearer fixture-management", "Content-Type": "application/json",
                }, data=json.dumps(changed).encode())
                with urlopen(raw_options, timeout=5) as response:
                    assert response.status == 200
                def task_inherits():
                    request("/v1/chat/completions", data={k: v for k, v in task.items() if k != "reasoning_effort"})
                    return StudioStub.tasks[-1]["model"]["config"] == {"thinking": True, "effort": "low"}
                wait_for("Task from stock ECPA preference", task_inherits, timeout=15)

                print("PASS: Playground and Task defaults are exposed separately and explicit requests override them", flush=True)

                response_request = Request(url + "/v1/responses", headers={
                    "Authorization": "Bearer fixture-api",
                    "Content-Type": "application/json",
                }, data=json.dumps({
                    "model": payload["model"], "input": "test streaming accounting",
                    "stream": True, "reasoning": {"effort": "max"},
                }).encode())
                with urlopen(response_request, timeout=5) as response:
                    frames = [
                        json.loads(line[6:]) for line in response.read().decode().splitlines()
                        if line.startswith("data: {")
                    ]
                completed = [frame["response"] for frame in frames if frame.get("type") == "response.completed"]
                assert len(completed) == 1, [frame.get("type") for frame in frames]
                assert StudioStub.chats[-1]["model"]["config"]["effort"] == "high"
                count = completed[0]["usage"]
                assert (count["input_tokens"], count["output_tokens"], count["total_tokens"]) == (20, 4, 24), count

                def find_stream_usage():
                    records = request("/v8/management/observability/usage/queue?count=200", management=True)
                    return next((rec for rec in records if rec.get("endpoint") == "POST /v1/responses"
                                 and rec.get("provider") == "step-studio"
                                 and rec.get("tokens", {}).get("total_tokens") != 93), None)
                usage = wait_for("CPA usage queue record", find_stream_usage, timeout=8)["tokens"]
                assert (usage["input_tokens"], usage["output_tokens"], usage["total_tokens"]) == (20, 4, 24), usage
                assert (usage.get("cached_tokens") or usage.get("cache_read_tokens")) == 7, usage
                print("PASS: streaming Responses records 20 input, 4 output, 7 cached and 24 total tokens after a late Studio final event", flush=True)

                tool_request = Request(url + "/v1/responses", headers={
                    "Authorization": "Bearer fixture-api",
                    "Content-Type": "application/json",
                }, data=json.dumps({
                    "model": payload["model"], "input": "trigger_delayed_fixture_tool",
                    "stream": True, "reasoning": {"effort": "xhigh"}, "service_tier": "priority",
                    "tools": [{"type": "function", **payload["tools"][0]["function"]}],
                }).encode())
                with urlopen(tool_request, timeout=35) as response:
                    tool_frames = [
                        json.loads(line[6:]) for line in response.read().decode().splitlines()
                        if line.startswith("data: {")
                    ]
                tool_completed = [frame["response"] for frame in tool_frames if frame.get("type") == "response.completed"]
                assert len(tool_completed) == 1, [frame.get("type") for frame in tool_frames]
                assert any(item.get("type") == "function_call" and item.get("name") == "echo_tool"
                           for item in tool_completed[0]["output"])
                assert "Studio internal continuation" not in json.dumps(tool_frames)
                tool_count = tool_completed[0]["usage"]
                assert (tool_count["input_tokens"], tool_count["output_tokens"], tool_count["total_tokens"]) == (41, 8, 49), tool_count
                tool_usage = wait_for("CPA usage queue record for tool call", find_stream_usage, timeout=8)["tokens"]
                assert (tool_usage["input_tokens"], tool_usage["output_tokens"], tool_usage["total_tokens"]) == (41, 8, 49), tool_usage
                assert (tool_usage.get("cached_tokens") or tool_usage.get("cache_read_tokens")) == 9, tool_usage
                print("PASS: Codex-style tool call records 41 input, 8 output, 9 cached and 49 total tokens after the old twenty-second cutoff", flush=True)


            except Exception:
                print(log.read_text(errors="replace")[-12000:], file=sys.stderr)
                raise
            finally:
                host.terminate()
                try:
                    host.wait(timeout=8)
                except subprocess.TimeoutExpired:
                    host.kill()
                studio.shutdown()


if __name__ == "__main__":
    main(*(str(Path(argument).resolve()) for argument in sys.argv[1:]))
