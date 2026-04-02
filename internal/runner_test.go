package httpping

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeTarget(t *testing.T) {
	t.Run("默认补 https 和路径", func(t *testing.T) {
		parsedURL, explicitScheme, err := normalizeTarget("1.2.3.4")
		if err != nil {
			t.Fatalf("normalizeTarget 返回错误: %v", err)
		}
		if explicitScheme {
			t.Fatalf("explicitScheme 不符合预期: got=%v want=false", explicitScheme)
		}
		if got, want := parsedURL.String(), "https://1.2.3.4/"; got != want {
			t.Fatalf("target 不符合预期: got=%q want=%q", got, want)
		}
	})

	t.Run("保留已有 scheme", func(t *testing.T) {
		parsedURL, explicitScheme, err := normalizeTarget("http://example.com/test")
		if err != nil {
			t.Fatalf("normalizeTarget 返回错误: %v", err)
		}
		if !explicitScheme {
			t.Fatalf("explicitScheme 不符合预期: got=%v want=true", explicitScheme)
		}
		if got, want := parsedURL.String(), "http://example.com/test"; got != want {
			t.Fatalf("target 不符合预期: got=%q want=%q", got, want)
		}
	})

	t.Run("显式 80 端口默认走 http", func(t *testing.T) {
		parsedURL, explicitScheme, err := normalizeTarget("203.0.113.10:80")
		if err != nil {
			t.Fatalf("normalizeTarget 返回错误: %v", err)
		}
		if explicitScheme {
			t.Fatalf("explicitScheme 不符合预期: got=%v want=false", explicitScheme)
		}
		if got, want := parsedURL.String(), "http://203.0.113.10:80/"; got != want {
			t.Fatalf("target 不符合预期: got=%q want=%q", got, want)
		}
	})
}

func TestResolveNames(t *testing.T) {
	parsedURL, _, err := normalizeTarget("https://203.0.113.10/")
	if err != nil {
		t.Fatalf("normalizeTarget 返回错误: %v", err)
	}

	tests := []struct {
		name     string
		host     string
		sni      string
		wantHost string
		wantSNI  string
	}{
		{
			name:     "都为空时按 target 主机补全",
			wantHost: "203.0.113.10",
			wantSNI:  "203.0.113.10",
		},
		{
			name:     "只给 host 时同时补 sni",
			host:     "cdn.example.com",
			wantHost: "cdn.example.com",
			wantSNI:  "cdn.example.com",
		},
		{
			name:     "只给 sni 时同时补 host",
			sni:      "static.example.com",
			wantHost: "static.example.com",
			wantSNI:  "static.example.com",
		},
		{
			name:     "都给时保持原值",
			host:     "a.example.com",
			sni:      "b.example.com",
			wantHost: "a.example.com",
			wantSNI:  "b.example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host, sni := resolveNames(parsedURL, tt.host, tt.sni)
			if host != tt.wantHost || sni != tt.wantSNI {
				t.Fatalf("resolveNames 不符合预期: host=%q sni=%q wantHost=%q wantSNI=%q", host, sni, tt.wantHost, tt.wantSNI)
			}
		})
	}
}

func TestBuildConfigWarmup(t *testing.T) {
	tests := []struct {
		name       string
		options    options
		wantWarmup int
	}{
		{
			name: "默认不开启 warm up",
			options: options{
				target: "https://example.com",
				count:  1,
			},
			wantWarmup: 0,
		},
		{
			name: "仅开启 warmup 时默认一次",
			options: options{
				target: "https://example.com",
				count:  1,
				warmup: true,
			},
			wantWarmup: 1,
		},
		{
			name: "显式指定 warmup-count",
			options: options{
				target:      "https://example.com",
				count:       1,
				warmupCount: 3,
			},
			wantWarmup: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := buildConfig(tt.options)
			if err != nil {
				t.Fatalf("buildConfig 返回错误: %v", err)
			}
			if cfg.warmupCount != tt.wantWarmup {
				t.Fatalf("warmupCount 不符合预期: got=%d want=%d", cfg.warmupCount, tt.wantWarmup)
			}
		})
	}
}

func TestParseOptionsAllowsFlagsAroundTarget(t *testing.T) {
	opts, err := parseOptions([]string{"203.0.113.10", "-host", "cdn.example.com", "-n", "3"}, io.Discard)
	if err != nil {
		t.Fatalf("parseOptions 返回错误: %v", err)
	}
	if got, want := opts.target, "203.0.113.10"; got != want {
		t.Fatalf("target 不符合预期: got=%q want=%q", got, want)
	}
	if got, want := opts.host, "cdn.example.com"; got != want {
		t.Fatalf("host 不符合预期: got=%q want=%q", got, want)
	}
	if got, want := opts.count, 3; got != want {
		t.Fatalf("count 不符合预期: got=%d want=%d", got, want)
	}
}

func TestParseOptionsInterval(t *testing.T) {
	t.Run("默认间隔为 1s", func(t *testing.T) {
		opts, err := parseOptions([]string{"203.0.113.10"}, io.Discard)
		if err != nil {
			t.Fatalf("parseOptions 返回错误: %v", err)
		}
		if got, want := opts.interval, time.Second; got != want {
			t.Fatalf("interval 不符合预期: got=%s want=%s", got, want)
		}
	})

	t.Run("支持短参数 i", func(t *testing.T) {
		opts, err := parseOptions([]string{"203.0.113.10", "-i", "250ms"}, io.Discard)
		if err != nil {
			t.Fatalf("parseOptions 返回错误: %v", err)
		}
		if got, want := opts.interval, 250*time.Millisecond; got != want {
			t.Fatalf("interval 不符合预期: got=%s want=%s", got, want)
		}
	})

	t.Run("支持负值串行模式", func(t *testing.T) {
		opts, err := parseOptions([]string{"203.0.113.10", "--interval", "-1ms"}, io.Discard)
		if err != nil {
			t.Fatalf("parseOptions 返回错误: %v", err)
		}
		if got, want := opts.interval, -1*time.Millisecond; got != want {
			t.Fatalf("interval 不符合预期: got=%s want=%s", got, want)
		}
	})
}

func TestParseOptionsFormat(t *testing.T) {
	t.Run("默认是 simple", func(t *testing.T) {
		opts, err := parseOptions([]string{"203.0.113.10"}, io.Discard)
		if err != nil {
			t.Fatalf("parseOptions 返回错误: %v", err)
		}
		if got, want := opts.format, "simple"; got != want {
			t.Fatalf("format 不符合预期: got=%q want=%q", got, want)
		}
	})

	t.Run("支持 short flag", func(t *testing.T) {
		opts, err := parseOptions([]string{"-f", "json", "203.0.113.10"}, io.Discard)
		if err != nil {
			t.Fatalf("parseOptions 返回错误: %v", err)
		}
		if got, want := opts.format, "json"; got != want {
			t.Fatalf("format 不符合预期: got=%q want=%q", got, want)
		}
	})

	t.Run("不合法 format 会报错", func(t *testing.T) {
		_, err := parseOptions([]string{"-f", "yaml", "203.0.113.10"}, io.Discard)
		if err == nil {
			t.Fatal("parseOptions 预期返回错误，但得到 nil")
		}
	})
}

func TestBuildConfigTLSMode(t *testing.T) {
	tests := []struct {
		name         string
		options      options
		wantURL      string
		wantUseTLS   bool
		wantInsecure bool
	}{
		{
			name: "显式 80 端口默认不使用 tls",
			options: options{
				target: "203.0.113.10:80",
				count:  1,
			},
			wantURL:    "http://203.0.113.10:80/",
			wantUseTLS: false,
		},
		{
			name: "insecure 保留 tls 但跳过校验",
			options: options{
				target:   "https://203.0.113.10/",
				count:    1,
				insecure: true,
			},
			wantURL:      "https://203.0.113.10/",
			wantUseTLS:   true,
			wantInsecure: true,
		},
		{
			name: "notls 强制关闭 tls",
			options: options{
				target: "https://203.0.113.10/",
				count:  1,
				noTLS:  true,
			},
			wantURL:    "http://203.0.113.10/",
			wantUseTLS: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := buildConfig(tt.options)
			if err != nil {
				t.Fatalf("buildConfig 返回错误: %v", err)
			}
			if got := cfg.url.String(); got != tt.wantURL {
				t.Fatalf("url 不符合预期: got=%q want=%q", got, tt.wantURL)
			}
			if cfg.useTLS != tt.wantUseTLS {
				t.Fatalf("useTLS 不符合预期: got=%v want=%v", cfg.useTLS, tt.wantUseTLS)
			}
			if cfg.insecure != tt.wantInsecure {
				t.Fatalf("insecure 不符合预期: got=%v want=%v", cfg.insecure, tt.wantInsecure)
			}
		})
	}
}

func TestRunAttemptsInterval(t *testing.T) {
	t.Run("正间隔会并发发起请求", func(t *testing.T) {
		cfg := config{
			count:    3,
			interval: 40 * time.Millisecond,
		}
		startTimes := make([]time.Time, cfg.count)
		var mu sync.Mutex
		var current int32
		var maxConcurrent int32

		outcomes := runAttempts(cfg, func(index int) (attemptResult, error) {
			now := time.Now()
			mu.Lock()
			startTimes[index] = now
			mu.Unlock()

			working := atomic.AddInt32(&current, 1)
			for {
				maxSeen := atomic.LoadInt32(&maxConcurrent)
				if working <= maxSeen || atomic.CompareAndSwapInt32(&maxConcurrent, maxSeen, working) {
					break
				}
			}

			time.Sleep(120 * time.Millisecond)
			atomic.AddInt32(&current, -1)
			return attemptResult{statusCode: 200}, nil
		})

		for i, outcome := range outcomes {
			if outcome.err != nil {
				t.Fatalf("outcome[%d] 返回错误: %v", i, outcome.err)
			}
		}
		if got := atomic.LoadInt32(&maxConcurrent); got < 2 {
			t.Fatalf("并发度不符合预期: got=%d want>=2", got)
		}
		if diff := startTimes[1].Sub(startTimes[0]); diff < 25*time.Millisecond {
			t.Fatalf("第 2 个请求发起过早: got=%s want>=25ms", diff)
		}
		if diff := startTimes[2].Sub(startTimes[1]); diff < 25*time.Millisecond {
			t.Fatalf("第 3 个请求发起过早: got=%s want>=25ms", diff)
		}
	})

	t.Run("负间隔会严格串行", func(t *testing.T) {
		cfg := config{
			count:    3,
			interval: -1 * time.Millisecond,
		}
		var current int32
		var maxConcurrent int32

		outcomes := runAttempts(cfg, func(index int) (attemptResult, error) {
			working := atomic.AddInt32(&current, 1)
			for {
				maxSeen := atomic.LoadInt32(&maxConcurrent)
				if working <= maxSeen || atomic.CompareAndSwapInt32(&maxConcurrent, maxSeen, working) {
					break
				}
			}

			time.Sleep(30 * time.Millisecond)
			atomic.AddInt32(&current, -1)
			return attemptResult{statusCode: 200}, nil
		})

		for i, outcome := range outcomes {
			if outcome.err != nil {
				t.Fatalf("outcome[%d] 返回错误: %v", i, outcome.err)
			}
		}
		if got, want := atomic.LoadInt32(&maxConcurrent), int32(1); got != want {
			t.Fatalf("并发度不符合预期: got=%d want=%d", got, want)
		}
	})
}

func TestRunJSONOutput(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	exitCode := Run([]string{"-f", "json", "-n", "2", server.URL}, &stdout, &stderr)
	if exitCode != 0 {
		t.Fatalf("Run 退出码不符合预期: got=%d stderr=%q", exitCode, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr 不符合预期: %q", stderr.String())
	}

	var output map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatalf("json 输出无法解析: %v\n原始输出: %s", err, stdout.String())
	}

	if _, ok := output["config"]; !ok {
		t.Fatalf("json 输出缺少 config 字段: %s", stdout.String())
	}
	attempts, ok := output["attempts"].([]any)
	if !ok {
		t.Fatalf("json 输出 attempts 类型不符合预期: %T", output["attempts"])
	}
	if got, want := len(attempts), 2; got != want {
		t.Fatalf("attempts 长度不符合预期: got=%d want=%d", got, want)
	}
}
