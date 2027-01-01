package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"
)

const (
	defaultWikiOrigin = "https://baike.xauat.site"
	internalChatHost  = "xauat-data-ai:8080"
	eduAPIHostPath    = "xauat-eduapi:8080/v1"
)

type config struct {
	addr, cert, key                   string
	sample, internalHTTP              bool
	service                           string
	timeout                           time.Duration
	concurrency                       int
	callbackKey                       string
	wikiMCPURL, wikiToken, wikiOrigin string
	modelURL, modelKey, model         string
}

func loadConfig(get func(string) string) (config, error) {
	c := config{
		addr: valueOr(get("LISTEN_ADDR"), "127.0.0.1:8080"),
		cert: get("TLS_CERT_FILE"),
		key:  get("TLS_KEY_FILE"),
	}
	host, port, err := net.SplitHostPort(c.addr)
	if err != nil {
		return c, errors.New("invalid LISTEN_ADDR")
	}
	if (c.cert == "") != (c.key == "") {
		return c, errors.New("TLS_CERT_FILE and TLS_KEY_FILE must be set together")
	}
	c.timeout, err = time.ParseDuration(valueOr(get("CHAT_TIMEOUT"), "20s"))
	if err != nil || c.timeout < time.Millisecond || c.timeout > time.Minute {
		return c, errors.New("CHAT_TIMEOUT must be between 1ms and 1m")
	}
	c.concurrency, err = strconv.Atoi(valueOr(get("CHAT_MAX_CONCURRENT"), "16"))
	if err != nil || c.concurrency < 1 || c.concurrency > 256 {
		return c, errors.New("CHAT_MAX_CONCURRENT must be between 1 and 256")
	}

	switch valueOr(get("APP_MODE"), "sample") {
	case "sample":
		c.sample = true
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		scheme := "http"
		if c.cert != "" {
			scheme = "https"
		}
		c.wikiOrigin = (&url.URL{Scheme: scheme, Host: net.JoinHostPort(host, port)}).String()
		return c, nil
	case "live":
	default:
		return c, errors.New("APP_MODE must be sample or live")
	}

	switch get("ALLOW_INTERNAL_HTTP") {
	case "true":
		c.internalHTTP = true
		if c.cert != "" {
			return c, errors.New("internal HTTP requires no TLS files")
		}
	case "", "false":
		if c.cert == "" {
			return c, errors.New("live requires TLS unless ALLOW_INTERNAL_HTTP=true")
		}
	default:
		return c, errors.New("ALLOW_INTERNAL_HTTP must be true or false")
	}

	for _, name := range []string{"WIKI_MCP_URL", "WIKI_ORIGIN", "MODEL_BASE_URL"} {
		var value string
		switch name {
		case "WIKI_MCP_URL":
			value = valueOr(get(name), defaultWikiOrigin+"/api/mcp")
		case "WIKI_ORIGIN":
			value = valueOr(get(name), defaultWikiOrigin)
		case "MODEL_BASE_URL":
			value = get(name)
		}
		parsed, err := url.Parse(value)
		if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
			parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
			return c, fmt.Errorf("%s must be an HTTPS URL without credentials, query or fragment", name)
		}
		switch name {
		case "WIKI_MCP_URL":
			c.wikiMCPURL = parsed.String()
		case "WIKI_ORIGIN":
			if parsed.Path != "" && parsed.Path != "/" {
				return c, errors.New("WIKI_ORIGIN must contain only scheme and host")
			}
			c.wikiOrigin = "https://" + parsed.Host
		case "MODEL_BASE_URL":
			c.modelURL = strings.TrimRight(parsed.String(), "/") + "/chat/completions"
		}
	}
	c.wikiToken = strings.TrimSpace(get("WIKI_MCP_TOKEN"))
	c.callbackKey = strings.TrimSpace(get("CALLBACK_SERVICE_KEY"))
	c.modelKey = strings.TrimSpace(get("MODEL_API_KEY"))
	c.model = strings.TrimSpace(get("MODEL_NAME"))
	if c.wikiToken == "" || c.modelKey == "" || c.model == "" {
		return c, errors.New("live mode requires WIKI_MCP_TOKEN, MODEL_API_KEY and MODEL_NAME")
	}
	c.service = strings.TrimSpace(get("CHAT_SERVICE_KEY"))
	if c.service == "" || c.callbackKey == "" || c.service == c.callbackKey || c.wikiOrigin != defaultWikiOrigin {
		return c, errors.New("live requires distinct chat and callback credentials and trusted wiki origin")
	}
	return c, nil
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func (c config) server(logger *slog.Logger) *chatServer {
	a := &assistant{now: time.Now, wikiBase: c.wikiOrigin}
	if c.sample {
		sample := sampleData{now: a.now}
		a.model, a.exams, a.wiki = sample, sample, sample
	} else {
		a.secrets = []string{c.service, c.callbackKey, c.wikiToken, c.modelKey}
		a.model = &openAIModel{endpoint: c.modelURL, name: c.model, http: upstreamHTTP(c.modelKey, 8*time.Second)}
		callback := upstreamHTTP("", 8*time.Second)
		// Keep both service credentials and the one-use grant off system proxies.
		callback.Transport = upstreamTransport{base: &http.Transport{Proxy: nil}}
		scheme := "https"
		if c.internalHTTP {
			scheme = "http"
		}
		a.exams = &eduClient{baseURL: scheme + "://" + eduAPIHostPath, service: c.callbackKey, http: callback, logger: logger}
		a.wiki = &luckyWikiClient{endpoint: c.wikiMCPURL, http: upstreamHTTP(c.wikiToken, 5*time.Second), logger: logger}
	}
	return &chatServer{assistant: a, sample: c.sample, internalHTTP: c.internalHTTP, service: c.service, timeout: c.timeout, inFlight: make(chan struct{}, c.concurrency)}
}

func run() error {
	c, err := loadConfig(os.Getenv)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	mux := http.NewServeMux()
	mux.Handle("/", c.server(logger).routes())
	if c.sample {
		mux.HandleFunc("GET /zh/wiki/", serveSampleArticle)
	}
	server := &http.Server{
		Addr: c.addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: c.timeout + 15*time.Second,
		IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
		ErrorLog: log.New(safeServerLog{logger: logger}, "", 0),
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	server.BaseContext = func(net.Listener) context.Context { return ctx }
	errs := make(chan error, 1)
	go func() {
		if c.cert != "" {
			errs <- server.ListenAndServeTLS(c.cert, c.key)
			return
		}
		errs <- server.ListenAndServe()
	}()
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(shutdown)
	}
}

type safeServerLog struct {
	logger *slog.Logger
}

func (s safeServerLog) Write(p []byte) (int, error) {
	s.logger.Warn("http_server_error")
	return len(p), nil
}

func serveSampleArticle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/zh/wiki/"+sampleArticlePath {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprintln(w, sampleArticleSummary)
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
