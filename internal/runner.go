package httpping

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type options struct {
	target      string
	host        string
	sni         string
	format      string
	insecure    bool
	noTLS       bool
	count       int
	interval    time.Duration
	warmup      bool
	warmupCount int
	timeout     time.Duration
}

type config struct {
	url         *url.URL
	dialAddress string
	hostHeader  string
	sni         string
	format      string
	useTLS      bool
	insecure    bool
	count       int
	interval    time.Duration
	warmupCount int
	timeout     time.Duration
}

type timings struct {
	DNSLookup    time.Duration
	TCPConnect   time.Duration
	TLSHandshake time.Duration
	ToFirstByte  time.Duration
	Total        time.Duration
}

type attemptResult struct {
	statusCode int
	bytesRead  int64
	warning    string
	timings    timings
}

type attemptOutcome struct {
	result attemptResult
	err    error
}

type outputSummary struct {
	FirstByteAvg time.Duration
	FirstByteMin time.Duration
	FirstByteMax time.Duration
	TotalAvg     time.Duration
	TotalMin     time.Duration
	TotalMax     time.Duration
}

type jsonOutput struct {
	Config   jsonConfig    `json:"config"`
	Attempts []jsonAttempt `json:"attempts"`
	Summary  jsonSummary   `json:"summary"`
}

type jsonConfig struct {
	Target     string `json:"target"`
	DialAddr   string `json:"dial_addr"`
	HostHeader string `json:"host_header"`
	TLSSNI     string `json:"tls_sni,omitempty"`
	TLSVerify  string `json:"tls_verify"`
	Count      int    `json:"count"`
	Interval   string `json:"interval"`
	Warmup     int    `json:"warmup"`
	Timeout    string `json:"timeout"`
}

type jsonAttempt struct {
	Index      int         `json:"index"`
	StatusCode int         `json:"status_code"`
	BodyBytes  int64       `json:"body_bytes"`
	Warning    string      `json:"warning,omitempty"`
	Timings    jsonTimings `json:"timings"`
}

type jsonTimings struct {
	DNSLookupNs    int64 `json:"dns_lookup_ns"`
	TCPConnectNs   int64 `json:"tcp_connect_ns"`
	TLSHandshakeNs int64 `json:"tls_handshake_ns"`
	FirstByteNs    int64 `json:"first_byte_ns"`
	TotalNs        int64 `json:"total_ns"`
}

type jsonSummary struct {
	FirstByte jsonDurationStats `json:"first_byte"`
	Total     jsonDurationStats `json:"total"`
}

type jsonDurationStats struct {
	AvgNs int64 `json:"avg_ns"`
	MinNs int64 `json:"min_ns"`
	MaxNs int64 `json:"max_ns"`
}

type traceState struct {
	dnsStart    time.Time
	connStart   time.Time
	tlsStart    time.Time
	wroteAt     time.Time
	firstByteAt time.Time
}

func Run(args []string, stdout io.Writer, stderr io.Writer) int {
	opts, err := parseOptions(args, stderr)
	if err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintf(stderr, "参数错误: %v\n", err)
		return 2
	}

	cfg, err := buildConfig(opts)
	if err != nil {
		fmt.Fprintf(stderr, "配置错误: %v\n", err)
		return 2
	}

	if cfg.format == "simple" {
		printConfig(stdout, cfg)
	}

	for i := 0; i < cfg.warmupCount; i++ {
		if _, err := performRequest(cfg); err != nil {
			fmt.Fprintf(stderr, "warm up #%d 失败: %v\n", i+1, err)
			return 1
		}
		if cfg.format == "simple" {
			fmt.Fprintf(stdout, "warm up #%d 完成\n", i+1)
		}
	}

	outcomes := runAttempts(cfg, func(int) (attemptResult, error) {
		return performRequest(cfg)
	})

	results := make([]attemptResult, 0, cfg.count)
	for i, outcome := range outcomes {
		if outcome.err != nil {
			fmt.Fprintf(stderr, "测速 #%d 失败: %v\n", i+1, outcome.err)
			return 1
		}
		results = append(results, outcome.result)
		if cfg.format == "simple" {
			printAttempt(stdout, i+1, outcome.result)
		}
	}

	summary := computeSummary(results)
	if cfg.format == "json" {
		if err := printJSON(stdout, cfg, results, summary); err != nil {
			fmt.Fprintf(stderr, "输出错误: %v\n", err)
			return 1
		}
		return 0
	}

	printSummary(stdout, summary)
	return 0
}

func parseOptions(args []string, stderr io.Writer) (options, error) {
	var opts options

	fs := flag.NewFlagSet("httpping", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.target, "target", "", "目标地址，支持 http:// 或 https://，不带 scheme 时默认按 https 处理")
	fs.StringVar(&opts.host, "host", "", "HTTP Host 头")
	fs.StringVar(&opts.sni, "sni", "", "TLS SNI")
	fs.StringVar(&opts.format, "f", "simple", "输出格式，支持 simple 或 json")
	fs.StringVar(&opts.format, "format", "simple", "输出格式，支持 simple 或 json")
	fs.BoolVar(&opts.insecure, "insecure", false, "使用 TLS 但跳过证书校验")
	fs.BoolVar(&opts.noTLS, "notls", false, "强制不使用 TLS")
	fs.IntVar(&opts.count, "n", 1, "正式测速次数")
	fs.DurationVar(&opts.interval, "i", time.Second, "多次测速的发起间隔，负值表示严格串行")
	fs.DurationVar(&opts.interval, "interval", time.Second, "多次测速的发起间隔，负值表示严格串行")
	fs.BoolVar(&opts.warmup, "warmup", false, "开启 warm up，未指定次数时默认 1 次")
	fs.IntVar(&opts.warmupCount, "warmup-count", 0, "warm up 次数，>0 时会隐式开启 warm up")
	fs.DurationVar(&opts.timeout, "timeout", 10*time.Second, "单次请求超时时间")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "用法:\n  %s [flags] <target>\n\n", fs.Name())
		fmt.Fprintln(fs.Output(), "示例:")
		fmt.Fprintf(fs.Output(), "  %s https://1.2.3.4/\n", fs.Name())
		fmt.Fprintf(fs.Output(), "  %s -host cdn.example.com https://1.2.3.4/\n", fs.Name())
		fmt.Fprintf(fs.Output(), "  %s -n 5 -i 200ms https://1.2.3.4/\n", fs.Name())
		fmt.Fprintf(fs.Output(), "  %s -f json https://1.2.3.4/\n\n", fs.Name())
		fmt.Fprintln(fs.Output(), "flags:")
		fs.PrintDefaults()
	}

	flagArgs, positionalArgs, err := splitArgs(args)
	if err != nil {
		return options{}, err
	}

	if err := fs.Parse(flagArgs); err != nil {
		return options{}, err
	}

	rest := append(fs.Args(), positionalArgs...)
	if opts.target == "" {
		if len(rest) == 0 {
			return options{}, fmt.Errorf("缺少 target")
		}
		opts.target = rest[0]
		rest = rest[1:]
	}
	if len(rest) > 0 {
		return options{}, fmt.Errorf("存在多余参数: %s", strings.Join(rest, " "))
	}
	if opts.count < 1 {
		return options{}, fmt.Errorf("-n 必须大于等于 1")
	}
	if opts.timeout <= 0 {
		return options{}, fmt.Errorf("-timeout 必须大于 0")
	}
	if opts.warmupCount < 0 {
		return options{}, fmt.Errorf("-warmup-count 不能小于 0")
	}

	opts.format = strings.ToLower(strings.TrimSpace(opts.format))
	if opts.format == "" {
		opts.format = "simple"
	}
	if opts.format != "simple" && opts.format != "json" {
		return options{}, fmt.Errorf("-f/--format 仅支持 simple 或 json")
	}

	return opts, nil
}

func buildConfig(opts options) (config, error) {
	parsedURL, explicitScheme, err := normalizeTarget(opts.target)
	if err != nil {
		return config{}, err
	}

	hostHeader, sni := resolveNames(parsedURL, opts.host, opts.sni)
	useTLS := shouldUseTLS(parsedURL, explicitScheme, opts.noTLS)
	warmupCount := 0
	if opts.warmup || opts.warmupCount > 0 {
		warmupCount = 1
		if opts.warmupCount > 0 {
			warmupCount = opts.warmupCount
		}
	}

	return config{
		url:         parsedURL,
		dialAddress: defaultDialAddress(parsedURL),
		hostHeader:  hostHeader,
		sni:         sni,
		format:      opts.format,
		useTLS:      useTLS,
		insecure:    opts.insecure && useTLS,
		count:       opts.count,
		interval:    opts.interval,
		warmupCount: warmupCount,
		timeout:     opts.timeout,
	}, nil
}

func normalizeTarget(raw string) (*url.URL, bool, error) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return nil, false, fmt.Errorf("target 不能为空")
	}
	explicitScheme := strings.Contains(target, "://")
	if !explicitScheme {
		scheme := "https://"
		if shouldDefaultToHTTP(target) {
			scheme = "http://"
		}
		target = scheme + target
	}

	parsedURL, err := url.Parse(target)
	if err != nil {
		return nil, false, fmt.Errorf("解析 target 失败: %w", err)
	}
	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return nil, false, fmt.Errorf("仅支持 http 和 https")
	}
	if parsedURL.Host == "" {
		return nil, false, fmt.Errorf("target 缺少主机名或地址")
	}
	if parsedURL.Path == "" {
		parsedURL.Path = "/"
	}
	return parsedURL, explicitScheme, nil
}

func resolveNames(parsedURL *url.URL, hostHeader string, sni string) (string, string) {
	defaultName := parsedURL.Hostname()
	hostHeader = strings.TrimSpace(hostHeader)
	sni = strings.TrimSpace(sni)

	switch {
	case hostHeader == "" && sni == "":
		hostHeader = defaultName
		sni = defaultName
	case hostHeader == "":
		hostHeader = sni
	case sni == "":
		sni = hostHeader
	}

	return hostHeader, sni
}

func defaultDialAddress(parsedURL *url.URL) string {
	if _, _, err := net.SplitHostPort(parsedURL.Host); err == nil {
		return parsedURL.Host
	}
	if parsedURL.Scheme == "https" {
		return net.JoinHostPort(parsedURL.Hostname(), "443")
	}
	return net.JoinHostPort(parsedURL.Hostname(), "80")
}

func shouldDefaultToHTTP(target string) bool {
	hostPort := target
	if slash := strings.Index(hostPort, "/"); slash >= 0 {
		hostPort = hostPort[:slash]
	}
	host, port, err := net.SplitHostPort(hostPort)
	if err == nil {
		return host != "" && port == "80"
	}
	return false
}

func shouldUseTLS(parsedURL *url.URL, explicitScheme bool, noTLS bool) bool {
	if noTLS {
		parsedURL.Scheme = "http"
		return false
	}
	if explicitScheme {
		return parsedURL.Scheme == "https"
	}
	if port := parsedURL.Port(); port == "80" {
		parsedURL.Scheme = "http"
		return false
	}
	return parsedURL.Scheme == "https"
}

func splitArgs(args []string) ([]string, []string, error) {
	flagArgs := make([]string, 0, len(args))
	positionals := make([]string, 0, 1)

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positionals = append(positionals, arg)
			continue
		}

		name, hasValueInline := parseFlagName(arg)
		flagArgs = append(flagArgs, arg)

		if flagNeedsValue(name) && !hasValueInline {
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("flag 需要参数: %s", arg)
			}
			i++
			flagArgs = append(flagArgs, args[i])
		}
	}

	return flagArgs, positionals, nil
}

func parseFlagName(arg string) (string, bool) {
	trimmed := strings.TrimLeft(arg, "-")
	if eq := strings.Index(trimmed, "="); eq >= 0 {
		return trimmed[:eq], true
	}
	return trimmed, false
}

func flagNeedsValue(name string) bool {
	switch name {
	case "target", "host", "sni", "f", "format", "n", "i", "interval", "warmup-count", "timeout":
		return true
	default:
		return false
	}
}

func runAttempts(cfg config, requestFn func(int) (attemptResult, error)) []attemptOutcome {
	outcomes := make([]attemptOutcome, cfg.count)
	if cfg.interval < 0 {
		for i := 0; i < cfg.count; i++ {
			outcomes[i].result, outcomes[i].err = requestFn(i)
		}
		return outcomes
	}

	var wg sync.WaitGroup
	for i := 0; i < cfg.count; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			outcomes[index].result, outcomes[index].err = requestFn(index)
		}(i)
		if i < cfg.count-1 && cfg.interval > 0 {
			time.Sleep(cfg.interval)
		}
	}
	wg.Wait()
	return outcomes
}

func performRequest(cfg config) (attemptResult, error) {
	state := &traceState{}
	var result attemptResult

	trace := &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) {
			state.dnsStart = time.Now()
		},
		DNSDone: func(httptrace.DNSDoneInfo) {
			if !state.dnsStart.IsZero() {
				result.timings.DNSLookup = time.Since(state.dnsStart)
			}
		},
		ConnectStart: func(_, _ string) {
			state.connStart = time.Now()
		},
		ConnectDone: func(_, _ string, err error) {
			if err == nil && !state.connStart.IsZero() {
				result.timings.TCPConnect = time.Since(state.connStart)
			}
		},
		TLSHandshakeStart: func() {
			state.tlsStart = time.Now()
		},
		TLSHandshakeDone: func(tls.ConnectionState, error) {
			if !state.tlsStart.IsZero() {
				result.timings.TLSHandshake = time.Since(state.tlsStart)
			}
		},
		WroteRequest: func(httptrace.WroteRequestInfo) {
			state.wroteAt = time.Now()
		},
		GotFirstResponseByte: func() {
			state.firstByteAt = time.Now()
			if !state.wroteAt.IsZero() {
				result.timings.ToFirstByte = state.firstByteAt.Sub(state.wroteAt)
			}
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), cfg.timeout)
	defer cancel()
	ctx = httptrace.WithClientTrace(ctx, trace)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.url.String(), nil)
	if err != nil {
		return attemptResult{}, err
	}
	req.Host = cfg.hostHeader

	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: cfg.timeout}).DialContext,
		DisableKeepAlives:     true,
		DisableCompression:    true,
		ForceAttemptHTTP2:     cfg.useTLS,
		ResponseHeaderTimeout: cfg.timeout,
		TLSHandshakeTimeout:   cfg.timeout,
	}
	if cfg.useTLS {
		transport.TLSClientConfig = &tls.Config{
			ServerName:         cfg.sni,
			InsecureSkipVerify: cfg.insecure,
		}
	}

	client := &http.Client{
		Transport: transport,
	}

	startedAt := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return attemptResult{}, err
	}
	defer resp.Body.Close()

	result.statusCode = resp.StatusCode
	result.warning = warningForStatus(resp.StatusCode)
	result.bytesRead, err = io.Copy(io.Discard, resp.Body)
	result.timings.Total = time.Since(startedAt)
	if err != nil {
		return attemptResult{}, err
	}

	return result, nil
}

func warningForStatus(statusCode int) string {
	switch statusCode {
	case http.StatusOK, http.StatusNoContent:
		return ""
	default:
		return "目标返回了非预期状态码，测速数据可参考，但请确认目标配置是否符合预期"
	}
}

func printConfig(stdout io.Writer, cfg config) {
	fmt.Fprintf(stdout, "target:      %s\n", cfg.url.String())
	fmt.Fprintf(stdout, "dial addr:   %s\n", cfg.dialAddress)
	fmt.Fprintf(stdout, "host header: %s\n", cfg.hostHeader)
	if cfg.useTLS {
		fmt.Fprintf(stdout, "tls sni:     %s\n", cfg.sni)
		if cfg.insecure {
			fmt.Fprintln(stdout, "tls verify:  insecure")
		} else {
			fmt.Fprintln(stdout, "tls verify:  strict")
		}
	} else {
		fmt.Fprintln(stdout, "tls sni:     (http 请求，未使用)")
		fmt.Fprintln(stdout, "tls verify:  disabled")
	}
	fmt.Fprintf(stdout, "count:       %d\n", cfg.count)
	fmt.Fprintf(stdout, "interval:    %s\n", formatInterval(cfg.interval))
	fmt.Fprintf(stdout, "warm up:     %d\n", cfg.warmupCount)
	fmt.Fprintf(stdout, "timeout:     %s\n", cfg.timeout)
	fmt.Fprintln(stdout)
}

func printAttempt(stdout io.Writer, index int, result attemptResult) {
	fmt.Fprintf(stdout, "测量 #%d\n", index)
	fmt.Fprintf(stdout, "  status:     %d\n", result.statusCode)
	fmt.Fprintf(stdout, "  dns:        %s\n", formatDuration(result.timings.DNSLookup))
	fmt.Fprintf(stdout, "  tcp:        %s\n", formatDuration(result.timings.TCPConnect))
	fmt.Fprintf(stdout, "  tls:        %s\n", formatDuration(result.timings.TLSHandshake))
	fmt.Fprintf(stdout, "  first byte: %s\n", formatDuration(result.timings.ToFirstByte))
	fmt.Fprintf(stdout, "  total:      %s\n", formatDuration(result.timings.Total))
	fmt.Fprintf(stdout, "  body bytes: %d\n", result.bytesRead)
	if result.warning != "" {
		fmt.Fprintf(stdout, "  warning:    %s\n", result.warning)
	}
	fmt.Fprintln(stdout)
}

func printSummary(stdout io.Writer, summary outputSummary) {

	fmt.Fprintln(stdout, "汇总")
	fmt.Fprintf(stdout, "  first byte avg: %s\n", formatDuration(summary.FirstByteAvg))
	fmt.Fprintf(stdout, "  total avg:      %s\n", formatDuration(summary.TotalAvg))
	fmt.Fprintf(stdout, "  first byte min: %s\n", formatDuration(summary.FirstByteMin))
	fmt.Fprintf(stdout, "  first byte max: %s\n", formatDuration(summary.FirstByteMax))
	fmt.Fprintf(stdout, "  total min:      %s\n", formatDuration(summary.TotalMin))
	fmt.Fprintf(stdout, "  total max:      %s\n", formatDuration(summary.TotalMax))
}

func computeSummary(results []attemptResult) outputSummary {
	if len(results) == 0 {
		return outputSummary{}
	}

	return outputSummary{
		FirstByteAvg: averageDuration(results, func(result attemptResult) time.Duration {
			return result.timings.ToFirstByte
		}),
		FirstByteMin: minDuration(results, func(result attemptResult) time.Duration {
			return result.timings.ToFirstByte
		}),
		FirstByteMax: maxDuration(results, func(result attemptResult) time.Duration {
			return result.timings.ToFirstByte
		}),
		TotalAvg: averageDuration(results, func(result attemptResult) time.Duration {
			return result.timings.Total
		}),
		TotalMin: minDuration(results, func(result attemptResult) time.Duration {
			return result.timings.Total
		}),
		TotalMax: maxDuration(results, func(result attemptResult) time.Duration {
			return result.timings.Total
		}),
	}
}

func printJSON(stdout io.Writer, cfg config, results []attemptResult, summary outputSummary) error {
	verifyMode := "disabled"
	sni := ""
	if cfg.useTLS {
		sni = cfg.sni
		if cfg.insecure {
			verifyMode = "insecure"
		} else {
			verifyMode = "strict"
		}
	}

	attempts := make([]jsonAttempt, 0, len(results))
	for i, result := range results {
		attempts = append(attempts, jsonAttempt{
			Index:      i + 1,
			StatusCode: result.statusCode,
			BodyBytes:  result.bytesRead,
			Warning:    result.warning,
			Timings: jsonTimings{
				DNSLookupNs:    result.timings.DNSLookup.Nanoseconds(),
				TCPConnectNs:   result.timings.TCPConnect.Nanoseconds(),
				TLSHandshakeNs: result.timings.TLSHandshake.Nanoseconds(),
				FirstByteNs:    result.timings.ToFirstByte.Nanoseconds(),
				TotalNs:        result.timings.Total.Nanoseconds(),
			},
		})
	}

	output := jsonOutput{
		Config: jsonConfig{
			Target:     cfg.url.String(),
			DialAddr:   cfg.dialAddress,
			HostHeader: cfg.hostHeader,
			TLSSNI:     sni,
			TLSVerify:  verifyMode,
			Count:      cfg.count,
			Interval:   formatInterval(cfg.interval),
			Warmup:     cfg.warmupCount,
			Timeout:    cfg.timeout.String(),
		},
		Attempts: attempts,
		Summary: jsonSummary{
			FirstByte: jsonDurationStats{
				AvgNs: summary.FirstByteAvg.Nanoseconds(),
				MinNs: summary.FirstByteMin.Nanoseconds(),
				MaxNs: summary.FirstByteMax.Nanoseconds(),
			},
			Total: jsonDurationStats{
				AvgNs: summary.TotalAvg.Nanoseconds(),
				MinNs: summary.TotalMin.Nanoseconds(),
				MaxNs: summary.TotalMax.Nanoseconds(),
			},
		},
	}

	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(output)
}

func averageDuration(results []attemptResult, pick func(attemptResult) time.Duration) time.Duration {
	var total time.Duration
	for _, result := range results {
		total += pick(result)
	}
	return total / time.Duration(len(results))
}

func minDuration(results []attemptResult, pick func(attemptResult) time.Duration) time.Duration {
	best := pick(results[0])
	for _, result := range results[1:] {
		current := pick(result)
		if current < best {
			best = current
		}
	}
	return best
}

func maxDuration(results []attemptResult, pick func(attemptResult) time.Duration) time.Duration {
	best := pick(results[0])
	for _, result := range results[1:] {
		current := pick(result)
		if current > best {
			best = current
		}
	}
	return best
}

func formatDuration(value time.Duration) string {
	if value <= 0 {
		return "-"
	}
	return value.Round(time.Microsecond).String()
}

func formatInterval(value time.Duration) string {
	if value < 0 {
		return "serial"
	}
	if value == 0 {
		return "0s"
	}
	return value.String()
}

func init() {
	flag.CommandLine.SetOutput(os.Stderr)
}
