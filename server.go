package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	grantHeader    = "Authorization"
	accessHeader   = "X-Assistant-Access"
	maxRequestBody = 8 << 10
)

type chatServer struct {
	assistant            *assistant
	sample, internalHTTP bool
	service              string
	timeout              time.Duration
	inFlight             chan struct{}
}

func (s *chatServer) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /v1/chat", s.chat)
	mux.HandleFunc("/v1/chat", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
	})
	return mux
}

func (s *chatServer) chat(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type")
		return
	}
	select {
	case s.inFlight <- struct{}{}:
		defer func() { <-s.inFlight }()
	default:
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, "busy")
		return
	}

	var input chatInput
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	raw, err := io.ReadAll(r.Body)
	if err == nil {
		err = decodeJSON(bytes.NewReader(raw), &input, true)
	}
	if err != nil || !utf8.Valid(raw) {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	var topic map[string]json.RawMessage
	if fields["context"] != nil && (json.Unmarshal(fields["context"], &topic) != nil || topic == nil || (len(topic) > 0 && !validText(input.Context.WikiTopic, 64))) {
		writeError(w, 400, "invalid_request")
		return
	}
	input.Message = strings.TrimSpace(input.Message)
	if !validText(input.Message, 1000) ||
		(strings.TrimSpace(input.Context.WikiTopic) != "" && !validText(input.Context.WikiTopic, 64)) {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}

	grant, ok := strings.CutPrefix(r.Header.Get(grantHeader), "Bearer ")
	access := r.Header.Get(accessHeader)
	if s.sample && access == "" {
		access = "login_required"
		if ok {
			access = "granted"
		}
	}
	if !s.sample {
		if r.TLS == nil && (!s.internalHTTP || r.Host != internalChatHost) {
			writeError(w, 400, "secure_transport_required")
			return
		}
		if s.service == "" || len(r.Header.Values("X-Assistant-Service")) != 1 || subtle.ConstantTimeCompare([]byte(s.service), []byte(r.Header.Get("X-Assistant-Service"))) != 1 {
			writeError(w, 403, "forbidden")
			return
		}
	}
	validAccess := false
	switch access {
	case "granted":
		validAccess = ok && grant != "" && len(r.Header.Values(grantHeader)) == 1
	case "login_required", "exam_disabled", "exam_unavailable":
		validAccess = len(r.Header.Values(grantHeader)) == 0
	}
	if !validAccess || len(r.Header.Values(accessHeader)) > 1 || r.URL.RawQuery != "" ||
		r.Header.Get("Cookie") != "" || r.Header.Get("X-Edu-Session") != "" || r.Header.Get("xauat") != "" {
		writeError(w, 400, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.timeout)
	defer cancel()
	out := s.assistant.respond(ctx, input, grant, access)
	if r.Context().Err() != nil {
		return
	}
	if ctx.Err() != nil {
		out = reply{Code: "timeout", Text: "校园助手响应超时，请稍后重试。"}
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	if err := writeEvent(w, "text", map[string]string{"text": out.Text}); err != nil {
		return
	}
	if out.Component != nil {
		if err := writeEvent(w, "component", out.Component); err != nil {
			return
		}
	}
	_ = writeEvent(w, "done", struct {
		Code      string `json:"code"`
		WikiTopic string `json:"wikiTopic,omitempty"`
	}{Code: out.Code, WikiTopic: out.WikiTopic})
}

func writeEvent(w http.ResponseWriter, event string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return err
	}
	return http.NewResponseController(w).Flush()
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"code": code})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
