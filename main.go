// hcwebhook-ohs-bridge は HC Webhook（Android の Health Connect を webhook に送るアプリ）の JSON を受け、
// Open Health Sync の Health Connect 取り込み（POST /v1/ingest/health-connect）に変えて送る。
//
// 認証はこの手前（リバースプロキシや Cloudflare Access など）で行う前提で、ここでは確かめない。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	cfg, err := loadConfig()
	if err != nil {
		logger.Error("config", "error", err)
		os.Exit(2)
	}

	client := &ohsClient{
		baseURL:   strings.TrimRight(cfg.ohsURL, "/"),
		tenantKey: cfg.ohsKey,
		userID:    cfg.ohsUser,
		http:      &http.Client{Timeout: 60 * time.Second},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.Handle("POST "+cfg.path, ingestHandler(client, cfg.maxBody, logger))

	srv := &http.Server{
		Addr:              cfg.listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      5 * time.Minute,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()

	logger.Info("listening", "addr", cfg.listen, "path", cfg.path, "ohs", client.baseURL)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("serve", "error", err)
		os.Exit(1)
	}
}

type config struct {
	listen  string
	path    string
	ohsURL  string
	ohsKey  string
	ohsUser string
	maxBody int64
}

func loadConfig() (config, error) {
	c := config{
		listen:  getenv("LISTEN", ":8080"),
		path:    getenv("INGEST_PATH", "/ingest"),
		ohsURL:  os.Getenv("OHS_URL"),
		ohsKey:  os.Getenv("OHS_KEY"),
		ohsUser: os.Getenv("OHS_USER"),
		maxBody: 32 << 20,
	}
	if v := os.Getenv("MAX_BODY_BYTES"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return c, errors.New("MAX_BODY_BYTES must be a positive integer")
		}
		c.maxBody = n
	}
	for name, v := range map[string]string{"OHS_URL": c.ohsURL, "OHS_KEY": c.ohsKey, "OHS_USER": c.ohsUser} {
		if v == "" {
			return c, errors.New(name + " is required")
		}
	}
	return c, nil
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

type ingestResult struct {
	Test    bool           `json:"test,omitempty"`
	Records int            `json:"records"`
	Parts   int            `json:"parts"`
	Skipped map[string]int `json:"skipped,omitempty"`
	Error   string         `json:"error,omitempty"`
}

// ingestHandler は 1 回分の HC Webhook の送信を変換して、全パートを OHS に送る。
// 1 つでも失敗したら 502 を返す。HC Webhook はそれを端末に残して次の同期で送り直し、
// 同じ本文は同じバッチ ID になるので、送れていたパートは OHS 側で重複として扱われる。
func ingestHandler(client *ohsClient, maxBody int64, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, ingestResult{Error: err.Error()})
			return
		}

		lines, skipped, err := convert(body)
		if err != nil {
			logger.Warn("convert", "error", err)
			writeJSON(w, http.StatusBadRequest, ingestResult{Error: err.Error()})
			return
		}
		parts, err := buildParts(lines)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, ingestResult{Error: err.Error()})
			return
		}

		// HC Webhook の「Webhook をテスト」は、作り物のデータに "test": true を付けて送る（MockPayloadBuilder.kt）。
		// 変換できることだけ確かめて、OHS には送らない。
		if isTestPayload(body) {
			logger.Info("test payload", "records", len(lines), "parts", len(parts), "skipped", skipped)
			writeJSON(w, http.StatusOK, ingestResult{Test: true, Records: len(lines), Parts: len(parts), Skipped: skipped})
			return
		}

		batch := batchID(body)
		for _, p := range parts {
			if err := client.upload(r.Context(), batch, p); err != nil {
				logger.Error("upload", "batch", batch, "day", p.day, "type", p.recordType, "part", p.number, "error", err)
				writeJSON(w, http.StatusBadGateway, ingestResult{Records: len(lines), Parts: len(parts), Error: err.Error()})
				return
			}
		}

		logger.Info("ingested", "batch", batch, "records", len(lines), "parts", len(parts), "skipped", skipped)
		writeJSON(w, http.StatusOK, ingestResult{Records: len(lines), Parts: len(parts), Skipped: skipped})
	})
}

func isTestPayload(body []byte) bool {
	var p struct {
		Test bool `json:"test"`
	}
	return json.Unmarshal(body, &p) == nil && p.Test
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
