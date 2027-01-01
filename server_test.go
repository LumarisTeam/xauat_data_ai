package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func sampleServer() *chatServer {
	sample := sampleData{now: fixedTime}
	return &chatServer{
		assistant: &assistant{model: sample, edu: sample, wiki: sample, now: fixedTime, wikiBase: "http://127.0.0.1:8080"},
		sample:    true, timeout: time.Second, inFlight: make(chan struct{}, 2),
	}
}

func newChatRequest(ctx context.Context, base, message, topic, session string) *http.Request {
	var input chatInput
	input.Message = message
	input.Context.WikiTopic = topic
	body, _ := json.Marshal(input)
	r, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/chat", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if session != "" {
		r.Header.Set(grantHeader, "Bearer "+session)
	}
	return r
}

func checkEvents(t *testing.T, body, code, componentType string) {
	t.Helper()
	want := []string{"event: text"}
	if componentType != "" {
		want = append(want, "event: component")
		if !strings.Contains(body, fmt.Sprintf("\"version\":1,\"type\":%q", componentType)) {
			t.Fatalf("missing component %s:\n%s", componentType, body)
		}
	}
	want = append(want, "event: done")
	var received []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "event: ") {
			received = append(received, line)
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok && !json.Valid([]byte(data)) {
			t.Fatalf("invalid event JSON %q", data)
		}
	}
	if !reflect.DeepEqual(received, want) || !strings.Contains(body, fmt.Sprintf("\"code\":%q", code)) {
		t.Fatalf("unexpected events:\n%s", body)
	}
}

func TestSampleChat(t *testing.T) {
	router := sampleServer().routes()
	tests := []struct {
		message, topic, session, code, component, text string
	}{
		{"我下一场考试是什么时候", "", "sample-session", "ok", "exam_card", "高等数学"},
		{"校园卡丢了怎么补办", "", "", "ok", "wiki_source_card", "http://127.0.0.1:8080/zh/wiki/"},
		{"需要去哪里呢", "校园卡", "", "ok", "wiki_source_card", "样例服务窗口"},
		{"我下一场考试是什么时候", "", "sample-expired", "login_required", "", "重新登录"},
		{"我下一场考试是什么时候", "", "", "login_required", "", "授权本次对话"},
		{"我下一场考试是什么时候", "", "sample-empty", "no_upcoming_exam", "", "没有尚未开始"},
		{"我下一场考试是什么时候", "", "sample-error", "exam_unavailable", "", "暂时无法"},
		{"校园停车怎么办理", "", "", "wiki_not_found", "", "暂未找到"},
		{"今天课表", "", "sample-session", "ok", "schedule_card", "A101"},
		{"成绩", "", "sample-session", "ok", "scores_card", "90"},
		{"绩点", "", "sample-session", "ok", "gpa_card", "4.00"},
		{"培养方案", "", "sample-session", "ok", "program_card", "第一学期"},
		{"草堂今天第1-2节有哪些空教室？", "", "sample-session", "ok", "classroom_card", "40 座"},
		{"校车", "", "", "ok", "bus_card", "08:00"},
		{"校园地图", "", "", "ok", "campus_map_card", "图书馆"},
		{"成绩", "", "", "login_required", "", "授权"},
		{"成绩", "", "sample-expired", "login_required", "", "重新登录"},
		{"成绩", "", "sample-error", "academic_unavailable", "", "暂时无法"},
		{"成绩", "", "sample-empty", "no_results", "", "暂无"},
		{"空教室", "", "sample-session", "clarify", "", "校区"},
		{"帮我写诗", "", "", "unsupported", "", "校园办事资料"},
	}
	for _, tc := range tests {
		t.Run(tc.message+"/"+tc.session, func(t *testing.T) {
			req := newChatRequest(context.Background(), "", tc.message, tc.topic, tc.session)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || !rec.Flushed || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
				t.Fatalf("unexpected response %d, %v", rec.Code, rec.Header())
			}
			checkEvents(t, rec.Body.String(), tc.code, tc.component)
			if !strings.Contains(rec.Body.String(), tc.text) {
				t.Fatalf("missing %q in %s", tc.text, rec.Body)
			}
		})
	}
}

func TestChatValidation(t *testing.T) {
	router := sampleServer().routes()
	tests := []struct {
		body, contentType, code string
		status                  int
	}{
		{"{}", "text/plain", "unsupported_media_type", 415},
		{"{}", "application/json", "invalid_request", 400},
		{`{"message":"abc","student_id":"20261234"}`, "application/json", "invalid_request", 400},
		{`{"message":"abc"} {}`, "application/json", "invalid_request", 400},
		{`{"message":"abc"}` + strings.Repeat(" ", maxRequestBody), "application/json", "request_too_large", 413},
	}
	for _, tc := range tests {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.contentType)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) ||
			!strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("unexpected validation response: %d %s", rec.Code, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"ok"}` {
		t.Fatalf("healthz: %d %s", rec.Code, rec.Body)
	}
}

func TestLiveAdaptersThroughChat(t *testing.T) {
	const (
		modelKey    = "model-secret"
		wikiKey     = "wiki-secret"
		callbackKey = "luminous-secret"
		studentID   = "20261234"
		grantA      = "alpha-secret"
		grantB      = "bravo-secret"
	)
	secrets := []string{modelKey, wikiKey, callbackKey, studentID, "alpha-secret", "interior-secret", "bravo-secret"}
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	var toolCalls atomic.Int32
	lum := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		toolCalls.Add(1)
		if r.Method != "GET" || r.URL.RequestURI() != "/v1/exam" || r.Header.Get("X-Assistant-Service") != callbackKey || r.Header.Get("Cookie") != "" {
			t.Error("bad callback")
		}
		var name, loc string
		switch r.Header.Get("Authorization") {
		case "Bearer " + grantA:
			name, loc = "学生 A 的数学", "A101"
		case "Bearer " + grantB:
			name, loc = "学生 B 的英语", "B202"
		case "Bearer expired":
			writeJSON(w, 401, map[string]any{"code": 20001})
			return
		case "Bearer empty":
			writeJSON(w, 200, map[string]any{"code": 0, "total": 0, "data": []exam{}})
			return
		default:
			writeError(w, 401, "invalid_grant")
			return
		}
		writeJSON(w, 200, map[string]any{"code": 0, "total": 1, "data": []exam{{Name: name, Location: loc, Time: "2026-11-24 10:00-11:00"}}})
	}))
	defer lum.Close()

	verifyRequest := func(r *http.Request, key, path string) string {
		t.Helper()
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || r.URL.Path != path ||
			r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("Cookie") != "" || r.Header.Get("X-Assistant-Service") != "" {
			t.Error("unexpected upstream HTTP request")
		}
		for _, secret := range secrets {
			if strings.Contains(string(body), secret) {
				t.Error("unexpected credential in upstream body")
			}
		}
		return string(body)
	}
	var wikiCalls atomic.Int32
	wiki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wikiCalls.Add(1)
		body := verifyRequest(r, wikiKey, "/api/mcp")
		var rpc struct {
			ID     int `json:"id"`
			Method string
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		if json.Unmarshal([]byte(body), &rpc) != nil || rpc.Method != "tools/call" {
			t.Error("invalid wiki JSON-RPC envelope")
		}
		var result any
		switch rpc.Params.Name {
		case "search_wiki":
			want := map[string]any{"query": "校园卡", "page": float64(1), "pageSize": float64(3)}
			if !reflect.DeepEqual(rpc.Params.Arguments, want) {
				t.Error("wiki search received unexpected arguments")
			}
			result = map[string]any{"_raw": map[string]any{"articles": []map[string]string{
				{"path": "生活/校园卡"}, {"path": "已撤回"}, {"path": "另一个主题"}, {"path": "第四条"},
			}}}
		case "get_article":
			path, _ := rpc.Params.Arguments["path"].(string)
			var articlePayload any
			switch path {
			case "生活/校园卡":
				articlePayload = article{Path: path, Title: "校园卡办事指南", Markdown: "挂失后到服务窗口补办。\n学号：" + studentID}
			case "已撤回":
				articlePayload = nil
			case "另一个主题":
				articlePayload = article{Path: path, Title: "图书借阅", Markdown: "可在图书馆借阅。"}
			default:
				t.Error("attempted to read more than the top three results")
			}
			raw, _ := json.Marshal(map[string]any{"article": articlePayload})
			result = map[string]any{"content": []map[string]string{{"type": "text", "text": string(raw)}}}
		default:
			t.Error("unexpected wiki tool")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result})
	}))
	defer wiki.Close()

	var modelCalls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		body := verifyRequest(r, modelKey, "/v1/chat/completions")
		if strings.Contains(body, "学生 A 的数学") || strings.Contains(body, "学生 B 的英语") ||
			strings.Contains(body, "\"tools\"") || !strings.Contains(body, "\"model\":\"test-model\"") {
			t.Error("unexpected model request")
		}
		var request struct {
			Messages []struct {
				Role    string
				Content string
			}
		}
		if json.Unmarshal([]byte(body), &request) != nil || len(request.Messages) != 2 || request.Messages[1].Role != "user" {
			t.Error("invalid model message shape")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		input := request.Messages[1].Content
		var out any
		switch {
		case strings.Contains(input, "模型故障"):
			http.Error(w, modelKey, http.StatusBadGateway)
			return
		case strings.Contains(input, "articles_in_order"):
			if !strings.Contains(input, "挂失后到服务窗口补办") || strings.Contains(input, "第四条") {
				t.Error("model did not receive expected published article text")
			}
			if strings.Contains(input, "来源错误测试") {
				out = wikiAnswer{Source: 9, Summary: "来源不存在"}
			} else {
				out = wikiAnswer{Source: 1, Summary: "挂失后到服务窗口补办。"}
			}
		case strings.Contains(input, "考试"):
			out = classification{Intent: "next_exam"}
		default:
			out = classification{Intent: "wiki", Query: "校园卡"}
		}
		raw, _ := json.Marshal(out)
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{
			map[string]any{"finish_reason": "stop", "message": map[string]string{"content": string(raw)}},
		}})
	}))
	defer model.Close()

	s := &chatServer{
		assistant: &assistant{
			model: &openAIModel{endpoint: model.URL + "/v1/chat/completions", name: "test-model", http: upstreamHTTP(modelKey, time.Second)},
			edu:   &eduClient{baseURL: lum.URL + "/v1", service: callbackKey, http: upstreamHTTP("", time.Second), logger: logger},
			wiki:  &luckyWikiClient{endpoint: wiki.URL + "/api/mcp", http: upstreamHTTP(wikiKey, time.Second), logger: logger},
			now:   fixedTime, wikiBase: defaultWikiOrigin, secrets: []string{modelKey, wikiKey, callbackKey},
		},
		service: "chat-key", timeout: 3 * time.Second, inFlight: make(chan struct{}, 2),
	}
	server := httptest.NewTLSServer(s.routes())
	defer server.Close()

	call := func(message, session, mode, code, card string) string {
		t.Helper()
		r := newChatRequest(context.Background(), server.URL, message, "", session)
		r.Header.Set("X-Assistant-Service", "chat-key")
		if session == "" {
			r.Header.Set(accessHeader, "login_required")
		} else if mode == "0" {
			r.Header.Set(accessHeader, "granted")
		} else {
			r.Header.Del(grantHeader)
			r.Header.Set(accessHeader, "exam_disabled")
		}
		response, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("chat HTTP %d: %v", response.StatusCode, err)
		}
		checkEvents(t, string(body), code, card)
		for _, secret := range secrets {
			if strings.Contains(string(body), secret) {
				t.Fatal("credential exposed in response")
			}
		}
		return string(body)
	}

	a := call("考试 "+studentID+" "+grantA, grantA, "0", "ok", "exam_card")
	b := call("下一场考试", grantB, "0", "ok", "exam_card")
	if !strings.Contains(a, "A101") || strings.Contains(a, "B202") || !strings.Contains(b, "B202") || strings.Contains(b, "A101") {
		t.Error("fixture sessions returned incorrect personal data")
	}
	call("考试", grantA, "1", "exam_disabled", "")
	call("考试", grantA, "", "exam_disabled", "")
	call("考试", "", "0", "login_required", "")
	call("考试", "", "", "login_required", "")
	call("考试", "expired", "0", "login_required", "")
	call("考试", "empty", "0", "no_upcoming_exam", "")
	call("考试", "failure", "0", "exam_unavailable", "")
	if got := toolCalls.Load(); got != 5 {
		t.Errorf("unexpected EduApi tool call count %d", got)
	}
	answer := call("校园卡怎么补办，学号 "+studentID+"，SID=interior-secret "+modelKey, grantA, "", "ok", "wiki_source_card")
	if !strings.Contains(answer, articleURL(defaultWikiOrigin, "生活/校园卡")) {
		t.Fatal("response omitted source URL")
	}
	call("校园卡来源错误测试", "", "", "wiki_unavailable", "")
	call("模型故障", "", "", "model_unavailable", "")
	if wikiCalls.Load() != 8 || modelCalls.Load() != 14 {
		t.Errorf("unexpected upstream call count: wiki %d, model %d", wikiCalls.Load(), modelCalls.Load())
	}

	req := newChatRequest(context.Background(), "", "考试", "", grantA)
	req.Header.Set(accessHeader, "granted")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "secure_transport_required") {
		t.Fatal("accepted live grant over cleartext")
	}
	for _, secret := range secrets {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("credential exposed in logs")
		}
	}
	for _, want := range []string{"search_wiki", "get_article", "get_exam_arrangements", "duration_ms", "upstream_error", "login_required"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing %q in tool logs", want)
		}
	}
}

func TestChatTimeoutAndClientCancellationReachUpstream(t *testing.T) {
	for _, cancelClient := range []bool{false, true} {
		t.Run(fmt.Sprintf("client_cancel_%t", cancelClient), func(t *testing.T) {
			started := make(chan struct{})
			upstreamDone := make(chan struct{})
			model := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				close(started)
				<-r.Context().Done()
				close(upstreamDone)
			}))
			defer model.Close()
			s := sampleServer()
			s.assistant.model = &openAIModel{endpoint: model.URL, name: "test-model", http: upstreamHTTP("", time.Second)}
			s.inFlight = make(chan struct{}, 1)
			if !cancelClient {
				s.timeout = 400 * time.Millisecond
			}
			server := httptest.NewServer(s.routes())
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			type result struct {
				body string
				err  error
			}
			done := make(chan result, 1)
			go func() {
				req := newChatRequest(ctx, server.URL, "等待上游响应", "", "")
				resp, err := server.Client().Do(req)
				if err != nil {
					done <- result{err: err}
					return
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				done <- result{body: string(body), err: err}
			}()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("model request did not start")
			}

			if cancelClient {
				req := newChatRequest(context.Background(), server.URL, "并发请求", "", "")
				resp, err := server.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
					t.Fatalf("concurrency limit response %d", resp.StatusCode)
				}
				cancel()
			}

			select {
			case <-upstreamDone:
			case <-time.After(2 * time.Second):
				t.Fatal("cancellation did not reach model HTTP request")
			}
			select {
			case result := <-done:
				if cancelClient {
					if result.err == nil {
						t.Fatal("aborted client unexpectedly received a response")
					}
				} else {
					if result.err != nil {
						t.Fatal(result.err)
					}
					checkEvents(t, result.body, "timeout", "")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("chat request did not complete")
			}
		})
	}
}

func TestUpstreamHTTPKeepsCredentialsOnConfiguredOrigin(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("credential-bearing request followed a redirect")
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("authorization missing from configured origin")
		}
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()

	err := postJSON(context.Background(), upstreamHTTP("test-key", time.Second), redirect.URL, map[string]string{"secret": "test-cookie"}, new(map[string]any))
	if err == nil {
		t.Fatal("redirect accepted as an upstream response")
	}
}

func TestPublishedSSEExamplesMatchService(t *testing.T) {
	router := sampleServer().routes()
	for _, example := range []struct{ file, message, session string }{
		{"examples/login.sse", "考试", ""},
		{"examples/next-exam.sse", "我下一场考试是什么时候", "sample-session"},
		{"examples/wiki-source.sse", "校园卡丢了怎么补办", ""},
	} {
		t.Run(example.file, func(t *testing.T) {
			expected, err := os.ReadFile(example.file)
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, newChatRequest(context.Background(), "", example.message, "", example.session))
			if !bytes.Equal(expected, rec.Body.Bytes()) {
				t.Fatalf("published example differs from current contract:\n%s", rec.Body)
			}
		})
	}
}

func TestSampleModeWiringAndArticle(t *testing.T) {
	cfg, err := loadConfig(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.server(slog.New(slog.DiscardHandler))
	chat := httptest.NewRecorder()
	s.routes().ServeHTTP(chat, newChatRequest(context.Background(), "", "校园卡怎么补办", "", ""))
	checkEvents(t, chat.Body.String(), "ok", "wiki_source_card")
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/zh/wiki/联调样例/校园卡", http.StatusOK},
		{"/zh/wiki/无此文章", http.StatusNotFound},
	} {
		page := httptest.NewRecorder()
		serveSampleArticle(page, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if page.Code != tc.status || (tc.status == http.StatusOK && strings.TrimSpace(page.Body.String()) != sampleArticleSummary) {
			t.Fatalf("unexpected article response: %d %s", page.Code, page.Body)
		}
	}
}

func TestPRDContracts(t *testing.T) {
	for _, tc := range []struct{ file, code, card string }{{"exam", "ok", "exam_card"}, {"wiki", "ok", "wiki_source_card"}, {"login", "login_required", ""}} {
		raw, err := os.ReadFile("testdata/" + tc.file + ".sse")
		if err != nil {
			t.Fatal(err)
		}
		checkEvents(t, string(raw), tc.code, tc.card)
		rec := httptest.NewRecorder()
		for _, block := range strings.Split(strings.TrimSuffix(string(raw), "\n\n"), "\n\n") {
			event, payload, ok := strings.Cut(block, "\ndata: ")
			if !ok {
				t.Fatal("incomplete event")
			}
			name := strings.TrimPrefix(event, "event: ")
			var target any
			switch name {
			case "text":
				target = &struct {
					Text string `json:"text"`
				}{}
			case "done":
				target = &struct {
					Code  string `json:"code"`
					Topic string `json:"wikiTopic,omitempty"`
				}{}
			case "component":
				var data any = &exam{}
				if tc.card == "wiki_source_card" {
					data = &wikiSource{}
				}
				target = &component{Data: data}
			}
			if err := decodeJSON(strings.NewReader(payload), target, true); err != nil {
				t.Fatal(err)
			}
			if err := writeEvent(rec, name, target); err != nil {
				t.Fatal(err)
			}
		}
		if !bytes.Equal(rec.Body.Bytes(), raw) {
			t.Fatal("contract drift", tc.file)
		}
	}
}

func TestServiceAccessBoundary(t *testing.T) {
	s := sampleServer()
	s.sample = false
	s.service = "fixture"
	for _, tc := range []struct {
		service, access, grant string
		status                 int
		code                   string
	}{
		{"", "login_required", "", 403, "forbidden"},
		{"fixture", "granted", "", 400, "invalid_request"},
		{"fixture", "login_required", "forged", 400, "invalid_request"},
		{"fixture", "exam_unavailable", "", 200, "exam_unavailable"},
		{"fixture", "exam_disabled", "", 200, "exam_disabled"},
	} {
		r := newChatRequest(context.Background(), "https://internal", "考试", "", tc.grant)
		r.TLS = &tls.ConnectionState{}
		r.Header.Set("X-Assistant-Service", tc.service)
		r.Header.Set(accessHeader, tc.access)
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, r)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
			t.Fatalf("unexpected status %d", rec.Code)
		}
	}
}

func TestInternalHTTPRequiresExactPairAndCredentials(t *testing.T) {
	const callback = "http://xauat-eduapi:8080/v1/exam"
	env := map[string]string{"APP_MODE": "live", "MODEL_BASE_URL": "https://model.example/v1", "MODEL_NAME": "fixture", "MODEL_API_KEY": "model", "WIKI_MCP_TOKEN": "wiki", "CHAT_SERVICE_KEY": "inbound", "CALLBACK_SERVICE_KEY": "outbound"}
	get := func(key string) string { return env[key] }
	if _, err := loadConfig(get); err == nil {
		t.Fatal("missing opt-in")
	}
	env["ALLOW_INTERNAL_HTTP"] = "true"
	cfg, err := loadConfig(get)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct{ key, value string }{
		{"MODEL_BASE_URL", "http://model.example/v1"}, {"WIKI_MCP_URL", "http://baike.xauat.site/api/mcp"},
		{"CALLBACK_SERVICE_KEY", "inbound"}, {"ALLOW_INTERNAL_HTTP", "typo"},
	} {
		previous := env[bad.key]
		env[bad.key] = bad.value
		if _, err := loadConfig(get); err == nil {
			t.Errorf("accepted invalid %s", bad.key)
		}
		env[bad.key] = previous
	}
	s := cfg.server(slog.New(slog.DiscardHandler))
	if got := s.assistant.edu.(*eduClient).baseURL + "/exam"; got != callback {
		t.Fatalf("unexpected route %s", got)
	}
	s.assistant.model = sampleData{now: fixedTime}
	for _, tc := range []struct {
		host, service string
		status        int
	}{
		{"xauat-data-ai:8080", "inbound", 200}, {"xauat-data-ai:8080", "", 403}, {"xauat-data-ai:8080", "incorrect", 403}, {"other:8080", "inbound", 400},
	} {
		r := newChatRequest(context.Background(), "http://"+tc.host, "考试", "", "")
		r.Header.Set(accessHeader, "login_required")
		r.Header.Set("X-Assistant-Service", tc.service)
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("status %d, want %d", w.Code, tc.status)
		}
	}
}

func TestExamRESTRejectsIncompleteOrFailedResponses(t *testing.T) {
	for _, body := range []string{
		`{"code":0,"total":1,"data":[]}`,
		`{"code":0,"total":0,"data":null}`,
		`{"code":0,"data":[]}`,
		`{"total":0,"data":[]}`,
		`{"code":30001,"total":0,"data":[]}`,
		`{"code":0,"total":1,"data":[{"name":"Math"}]}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, body)
		}))
		client := eduClient{baseURL: server.URL + "/v1", service: "fixture", http: server.Client(), logger: slog.New(slog.DiscardHandler)}
		_, err := client.Exams(context.Background(), "fixture")
		server.Close()
		if err != errUpstream {
			t.Errorf("accepted %s", body)
		}
	}
}

func TestAgentToolsEnforceRegistrationAndAccess(t *testing.T) {
	seen := map[string]bool{}
	for _, tool := range agentTools {
		if seen[tool.intent] || tool.intent == "" || !strings.Contains(classificationPrompt(), tool.intent) ||
			(tool.public != nil) == (tool.personal != nil) || (tool.scope != "") != (tool.personal != nil) {
			t.Fatalf("invalid registration %q", tool.intent)
		}
		seen[tool.intent] = true
	}
	// No providers are installed. Any unexpected tool invocation fails the test.
	a := assistant{}
	for _, tc := range []struct{ intent, access, want string }{
		{"unregistered_scores", "granted", "model_unavailable"},
		{"/v1/exam", "granted", "model_unavailable"},
		{"next_exam", "exam_disabled", "exam_disabled"},
		{"next_exam", "login_required", "login_required"},
	} {
		out := a.dispatch(context.Background(), classification{Intent: tc.intent}, "", "fixture", tc.access, nil)
		if out.Code != tc.want {
			t.Errorf("%s: got %s", tc.intent, out.Code)
		}
	}
}

func TestExamDiagnosticsExcludeResponseAndCredentials(t *testing.T) {
	for _, tc := range []struct {
		status int
		stage  string
	}{{403, "http"}, {503, "http"}, {200, "response"}} {
		var logs bytes.Buffer
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			io.WriteString(w, "sensitive-body")
		}))
		client := eduClient{baseURL: server.URL + "/v1", service: "fixture-service", http: server.Client(), logger: slog.New(slog.NewJSONHandler(&logs, nil))}
		_, err := client.Exams(context.Background(), "fixture-grant")
		server.Close()
		var entry struct {
			Status int    `json:"http_status"`
			Stage  string `json:"stage"`
		}
		if err == nil || json.Unmarshal(logs.Bytes(), &entry) != nil || entry.Status != tc.status || entry.Stage != tc.stage {
			t.Fatal("missing diagnostic category")
		}
		if strings.Contains(logs.String(), "fixture") || strings.Contains(logs.String(), "sensitive-body") {
			t.Fatal("unexpected diagnostic payload")
		}
	}
}
